// Package service is the orange service's core: it owns the event store,
// applies every command through one serialized dispatcher, and keeps the
// in-memory index the API serves. It knows nothing about HTTP; internal/api
// puts it on a socket. Items are rendered as markdown (Markdown) when asked
// for, not kept on disk: the event store is the only state.
//
// Everything lives in the service's home directory:
//
//	orange.lock   held (flock) while a service has the home open
//	orange.db     the evoke event store (SQLite), the only source of truth
//	repos/<repo>  the service's own clone of each registered repo
//	keys/<handle> the SSH key of the account orange acts as (0700; the
//	              private key never goes in the log)
//
// Only one process may open a home: Open fails with ErrLocked while another
// holds it. evoke's handlers load, decide and record without a version
// check, so commands are serialized here instead; with one process and one
// mutex, nothing interleaves.
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/rcy/evoke"

	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/remote"
	"orange/internal/tangled"
	"orange/internal/workflow"
)

// ErrLocked means another process has the home open.
var ErrLocked = errors.New("another orange service has this home open")

// store is what the service needs from evoke's file store.
type store interface {
	evoke.EventStore
	evoke.EventRegisterer
	Close() error
}

// Service is an open home.
type Service struct {
	home string
	lock *os.File

	mu    sync.Mutex // serializes commands; see the package comment
	store store
	repos *evoke.AggregateHandler
	items *evoke.AggregateHandler
	runs  *evoke.AggregateHandler
	accts *evoke.AggregateHandler
	wf    workflow.Workflow

	idx *index
	hub *hub // live events, for Subscribe
	tg  tangledSession

	drainOnce sync.Once
	drain     chan struct{} // closed when a shutdown is asked for
}

// Open locks home (creating it if needed), opens its store, and rebuilds the
// views by replaying every event.
func Open(home string) (*Service, error) {
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	lock, err := lockHome(home)
	if err != nil {
		return nil, err
	}
	st, err := evoke.NewFileStore(filepath.Join(home, "orange.db"))
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("opening the store: %w", err)
	}
	domain.RegisterEvents(st)

	wf := workflow.Default
	s := &Service{
		drain: make(chan struct{}),
		home:  home,
		lock:  lock,
		store: st,
		wf:    wf,
		repos: evoke.NewAggregateHandler(st, func(id uuid.UUID) evoke.Aggregate { return domain.NewRepo(id) }),
		items: evoke.NewAggregateHandler(st, func(id uuid.UUID) evoke.Aggregate { return domain.NewItem(id, wf) }),
		runs:  evoke.NewAggregateHandler(st, func(id uuid.UUID) evoke.Aggregate { return domain.NewRun(id) }),
		accts: evoke.NewAggregateHandler(st, func(id uuid.UUID) evoke.Aggregate { return domain.NewAccount(id) }),
		idx:   newIndex(wf, filepath.Join(home, "repos")),
		hub:   &hub{subs: map[chan Record]bool{}},
		tg:    tangledSession{login: tangled.Login},
	}
	if err := st.ReplayFrom(0, s.idx.Publish); err != nil {
		s.Close()
		return nil, fmt.Errorf("replaying the store: %w", err)
	}
	st.RegisterPublisher(s.idx)
	st.RegisterPublisher(s.hub)
	// Clones whose config was edited by hand act as orange's account again.
	s.applyAllRepoGit()
	return s, nil
}

// clean drops the wrapper evoke's AggregateHandler puts around an
// aggregate's error ("*domain.Item.HandleCommand(domain.Fire): error: ..."),
// so callers see the domain's own message. errors.Is still matches.
func clean(err error) error {
	if err == nil || !strings.Contains(err.Error(), ".HandleCommand(") {
		return err
	}
	if inner := errors.Unwrap(err); inner != nil {
		return inner
	}
	return err
}

// lockHome takes the home's flock, failing at once if it's held.
func lockHome(home string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(home, "orange.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", home, ErrLocked)
		}
		return nil, err
	}
	return f, nil
}

// Close closes the store and releases the home.
func (s *Service) Close() error {
	err := s.store.Close()
	if s.lock != nil {
		s.lock.Close() // closing releases the flock
		s.lock = nil
	}
	return err
}

// Home is the service's home directory.
func (s *Service) Home() string { return s.home }

// Workflow is the state machine items follow.
func (s *Service) Workflow() workflow.Workflow { return s.wf }

// Clone describes the clone AddRepo made.
type Clone struct {
	Dir     string `json:"dir"`     // where it is on disk
	Base    string `json:"base"`    // the branch checked out
	Commit  string `json:"commit"`  // the base's commit, abbreviated
	Subject string `json:"subject"` // and its subject line
	// Account is the account orange acted as ("" for none), and PushError
	// the remote's refusal of a dry-run push as it ("" if it would accept
	// orange's pushes).
	Account   string `json:"account,omitempty"`
	PushError string `json:"push_error,omitempty"`
	// Started: the repo was empty, and orange pushed its first branch
	// (Base). DefaultBranch says whether the forge now has it as the
	// repo's default branch ("" if not tried).
	Started       bool   `json:"started,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}

// RepoDir is where the repo named name is cloned: repos/<name> in the home.
func (s *Service) RepoDir(name string) string {
	return filepath.Join(s.home, "repos", filepath.FromSlash(name))
}

// AddRepo clones r into RepoDir and registers it, with base as its base
// branch (empty: the remote's default branch) and test as its default test
// command. The clone is made in a temporary directory and moved into place
// only once it succeeds, and the repo is registered only after that, so a
// failed AddRepo leaves nothing registered and no partial clone. It logs
// each step, as it can take a while.
func (s *Service) AddRepo(r remote.Remote, base, test string) (Repo, Clone, error) {
	if _, err := s.idx.repo(r.Name); err == nil {
		return Repo{}, Clone{}, fmt.Errorf("repo %s: %w", r.Name, domain.ErrExists)
	}
	acct, hasAcct := s.idx.account()
	if !hasAcct {
		return Repo{}, Clone{}, ErrNoAccount
	}
	sshCmd := gitutil.SSHCommand(acct.KeyFile)
	log.Printf("%s: acting as %s (key %s)", r.Name, acct.Handle, acct.Fingerprint)
	empty, err := gitutil.IsEmpty(r.URL, sshCmd)
	if err != nil {
		log.Printf("%s: %v", r.Name, err)
		return Repo{}, Clone{}, domain.Mark(missingRepo(r, acct, err), domain.ErrInvalid)
	}
	if empty && base == "" {
		base = "main"
	}
	if !empty && base == "" {
		log.Printf("%s: asking %s for its default branch", r.Name, r.URL)
		b, err := gitutil.RemoteHead(r.URL, sshCmd)
		if err != nil {
			log.Printf("%s: %v", r.Name, err)
			return Repo{}, Clone{}, domain.Mark(err, domain.ErrInvalid)
		}
		base = b
	}
	dir := s.RepoDir(r.Name)
	if _, err := os.Stat(dir); err == nil {
		return Repo{}, Clone{}, fmt.Errorf("%s already exists, but %s isn't registered; move it away and try again: %w", dir, r.Name, domain.ErrExists)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return Repo{}, Clone{}, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".clone-*")
	if err != nil {
		return Repo{}, Clone{}, err
	}
	if empty {
		// A new repo: give it its first branch, as orange's account.
		log.Printf("%s: %s is empty; pushing a first commit on %s", r.Name, r.URL, base)
		if err := gitutil.Start(tmp, r.URL, base, sshCmd, acct.Handle, "Start "+r.Name); err != nil {
			os.RemoveAll(tmp)
			log.Printf("%s: starting it failed: %v", r.Name, err)
			return Repo{}, Clone{}, domain.Mark(startRefused(r, acct, err), domain.ErrInvalid)
		}
	} else {
		log.Printf("%s: cloning %s (branch %s) into %s", r.Name, r.URL, base, dir)
		if err := gitutil.Clone(r.URL, base, tmp, sshCmd); err != nil {
			os.RemoveAll(tmp)
			log.Printf("%s: clone failed: %v", r.Name, err)
			return Repo{}, Clone{}, domain.Mark(err, domain.ErrInvalid)
		}
	}
	head, err := gitutil.Run(tmp, "log", "-1", "--format=%h%x00%s")
	if err != nil {
		os.RemoveAll(tmp)
		return Repo{}, Clone{}, err
	}
	commit, subject, _ := strings.Cut(head, "\x00")
	if err := os.Rename(tmp, dir); err != nil {
		os.RemoveAll(tmp)
		return Repo{}, Clone{}, err
	}
	handle := acct.Handle
	repo, err := s.registerRepo(uuid.New(), r, base, test)
	if err != nil {
		os.RemoveAll(dir) // the clone just made; nothing else uses it yet
		return Repo{}, Clone{}, err
	}
	log.Printf("%s: cloned into %s, %s at %s %q; registered", r.Name, dir, base, commit, subject)
	clone := Clone{Dir: dir, Base: base, Commit: commit, Subject: subject, Account: handle, Started: empty}
	if empty && r.Forge == remote.Tangled {
		clone.DefaultBranch = s.setDefaultBranch(r, base)
	}
	if err := s.applyRepoGit(repo); err != nil {
		log.Printf("%s: setting up the clone's git config: %v", r.Name, err)
	}
	if err := gitutil.PushCheck(dir); err != nil {
		clone.PushError = err.Error()
		log.Printf("%s: orange can't push to %s: %v", r.Name, r.URL, err)
	} else {
		log.Printf("%s: orange can push to %s", r.Name, r.URL)
	}
	return repo, clone, nil
}

// registerRepo records r's registration as a new repo with id. AddRepo
// clones it first. Names are unique; checking under s.mu makes that
// reliable, since every command goes through it.
func (s *Service) registerRepo(id uuid.UUID, r remote.Remote, base, test string) (Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.idx.repo(r.Name); err == nil {
		return Repo{}, fmt.Errorf("repo %s: %w", r.Name, domain.ErrExists)
	}
	if err := s.repos.Handle(domain.RegisterRepo{ID: id, Name: r.Name, Forge: r.Forge, URL: r.URL, Base: base, Test: test}); err != nil {
		return Repo{}, clean(err)
	}
	return s.idx.repo(r.Name)
}

// SetRepoField sets one of domain.RepoFields.
func (s *Service) SetRepoField(repo, key, value string) (Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.idx.repo(repo)
	if err != nil {
		return Repo{}, err
	}
	if err := s.repos.Handle(domain.SetRepoField{ID: r.ID, Key: key, Value: value}); err != nil {
		return Repo{}, clean(err)
	}
	return s.idx.repo(repo)
}

// Repos returns the registered repos, by name.
func (s *Service) Repos() []Repo { return s.idx.repoList() }

// Repo returns the repo named name.
func (s *Service) Repo(name string) (Repo, error) { return s.idx.repo(name) }

// CreateItem adds a draft to repo with a new ID, numbered after the repo's
// last item (under s.mu, so numbers are unique) and named from its title.
func (s *Service) CreateItem(repo, title, body string, by domain.Actor) (Item, error) {
	return s.CreateItemAs(repo, title, body, by, ItemOrigin{})
}

// ItemOrigin is where an item comes from outside orange: Number is the
// number it must have (a Tangled issue's), Ref the at-uri it came from.
type ItemOrigin struct {
	Number int
	Ref    string
	// Parent and Step: the item is step Step of Parent's split.
	Parent uuid.UUID
	Step   int
}

// CreateItemAs is CreateItem for an item from outside orange: it takes
// o.Number (if free; otherwise ErrExists) and records o.Ref, and refuses an
// origin already taken in (ErrExists).
func (s *Service) CreateItemAs(repo, title, body string, by domain.Actor, o ItemOrigin) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.idx.repo(repo)
	if err != nil {
		return Item{}, err
	}
	if o.Ref != "" {
		if it, ok := s.idx.itemByRef(o.Ref); ok {
			return Item{}, fmt.Errorf("%s is already %s#%d: %w", o.Ref, it.Repo, it.Number, domain.ErrExists)
		}
	}
	if o.Parent != uuid.Nil {
		p, err := s.idx.itemByID(o.Parent)
		if err != nil {
			return Item{}, err
		}
		for _, c := range p.Children {
			if c.Step == o.Step {
				return Item{}, fmt.Errorf("step %d of %s#%d is already #%d: %w", o.Step, p.Repo, p.Number, c.Number, domain.ErrExists)
			}
		}
	}
	title = strings.TrimSpace(title)
	n := o.Number
	if n == 0 {
		n = s.idx.nextNumber(r.ID)
	} else if _, err := s.idx.item(repo, n); err == nil {
		return Item{}, fmt.Errorf("%s#%d already exists: %w", repo, n, domain.ErrExists)
	}
	cmd := domain.CreateItem{ID: uuid.New(), RepoID: r.ID, Number: n, Slug: slugFor(title),
		Title: title, Body: strings.TrimSpace(body), Actor: by, Ref: o.Ref, Parent: o.Parent, Step: o.Step}
	if err := s.items.Handle(cmd); err != nil {
		return Item{}, clean(err)
	}
	return s.idx.item(repo, n)
}

// Items returns the items matching f, by repo and number.
func (s *Service) Items(f Filter) []Item { return s.idx.itemList(f) }

// Item returns item n of repo.
func (s *Service) Item(repo string, n int) (Item, error) { return s.idx.item(repo, n) }

// Fire moves item n of repo by firing signal; see domain.Fire.
func (s *Service) Fire(repo string, n int, signal string, by domain.Actor, expect string, note *domain.Section) (Item, error) {
	return s.FireRef(repo, n, signal, by, expect, note, "")
}

// FireRef is Fire for a signal from outside orange (a command comment),
// taken in once: firing ref again is refused (ErrExists).
func (s *Service) FireRef(repo string, n int, signal string, by domain.Actor, expect string, note *domain.Section, ref string) (Item, error) {
	return s.itemCommand(repo, n, func(id uuid.UUID) evoke.Command {
		return domain.Fire{ID: id, Signal: signal, Actor: by, ExpectState: expect, Note: note, Ref: ref}
	})
}

// MarkHandled records that ref (a comment) was dealt with without
// changing the item, so it isn't taken in again.
func (s *Service) MarkHandled(repo string, n int, ref string, by domain.Actor) (Item, error) {
	return s.itemCommand(repo, n, func(id uuid.UUID) evoke.Command {
		return domain.MarkHandled{ID: id, Ref: ref, Actor: by}
	})
}

// LinkPull records the pull request (ref, its at-uri) the item's work is
// reviewed in.
func (s *Service) LinkPull(repo string, n int, ref string, by domain.Actor) (Item, error) {
	return s.itemCommand(repo, n, func(id uuid.UUID) evoke.Command {
		return domain.LinkPull{ID: id, Ref: ref, Actor: by}
	})
}

// ItemByRef returns the item that came from ref (a Tangled issue's
// at-uri), or whose pull request it is, if any.
func (s *Service) ItemByRef(ref string) (Item, bool) { return s.idx.itemByRef(ref) }

// HasRef reports whether item id has taken in ref already.
func (s *Service) HasRef(id uuid.UUID, ref string) bool { return s.idx.hasRef(id, ref) }

// SetItemField sets one of domain.ItemFields.
func (s *Service) SetItemField(repo string, n int, key, value string, by domain.Actor) (Item, error) {
	return s.itemCommand(repo, n, func(id uuid.UUID) evoke.Command {
		return domain.SetItemField{ID: id, Key: key, Value: value, Actor: by}
	})
}

// AppendSection adds a section to the item without moving it.
func (s *Service) AppendSection(repo string, n int, sec domain.Section, by domain.Actor) (Item, error) {
	return s.AppendSectionRef(repo, n, sec, by, "")
}

// AppendSectionRef is AppendSection for something from outside orange (a
// comment), taken in once.
func (s *Service) AppendSectionRef(repo string, n int, sec domain.Section, by domain.Actor, ref string) (Item, error) {
	return s.itemCommand(repo, n, func(id uuid.UUID) evoke.Command {
		return domain.AppendSection{ID: id, Section: sec, Actor: by, Ref: ref}
	})
}

func (s *Service) itemCommand(repo string, n int, cmd func(uuid.UUID) evoke.Command) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := s.idx.item(repo, n)
	if err != nil {
		return Item{}, err
	}
	if err := s.items.Handle(cmd(it.ID)); err != nil {
		return Item{}, clean(err)
	}
	return s.idx.item(repo, n)
}

// missingRepo explains a remote orange couldn't read: on Tangled, most
// likely it doesn't exist yet, and orange can't create it (a repo belongs
// to whoever creates it), so it says how to.
func missingRepo(r remote.Remote, a Account, err error) error {
	if r.Forge != remote.Tangled {
		return err
	}
	return fmt.Errorf("%w\n\n%s isn't on Tangled yet, or orange can't read it. A repo belongs to whoever creates it, so create it yourself: "+
		"tangled.org → New repository, named %s; then add %s as a collaborator (its Settings → Access), and run orange init again "+
		"(an empty repo is fine: orange pushes its first branch)", err, r.Name, r.Name[strings.Index(r.Name, "/")+1:], a.Handle)
}

// startRefused explains an empty repo orange couldn't push to.
func startRefused(r remote.Remote, a Account, err error) error {
	if r.Forge != remote.Tangled {
		return err
	}
	return fmt.Errorf("%w\n\n%s is empty, but orange couldn't push its first branch as %s: add %s as a collaborator "+
		"(the repo's Settings → Access), then run orange init again", err, r.Name, a.Handle, a.Handle)
}

// setDefaultBranch makes branch the default branch of a repo orange just
// started on Tangled, and says how that went (for init to show): it needs
// orange to be signed in (orange account login).
func (s *Service) setDefaultBranch(r remote.Remote, branch string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := s.Tangled(ctx)
	if err == nil {
		var tr tangled.Repo
		if tr, err = c.Repo(ctx, r.Name); err == nil {
			err = c.SetDefaultBranch(ctx, tr, branch)
		}
	}
	if err != nil {
		log.Printf("%s: setting the default branch to %s: %v", r.Name, branch, err)
		return fmt.Sprintf("not set (%v); set it in the repo's settings on Tangled", err)
	}
	log.Printf("%s: default branch is now %s", r.Name, branch)
	return "set to " + branch
}
