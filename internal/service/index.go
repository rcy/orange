package service

import (
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rcy/evoke"

	"orange/internal/domain"
	"orange/internal/workflow"
)

// Repo is a registered repo as the API shows it.
type Repo struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Forge string    `json:"forge"`
	URL   string    `json:"url"`
	Base  string    `json:"base"`
	Test  string    `json:"test"`
	Dir   string    `json:"dir"` // the service's clone
	// Account is the handle of the account orange acts as on the repo's
	// remote ("" for none: git's own credentials).
	Account string `json:"account,omitempty"`
	// Prompts are the repo's own prompts by stage; a stage not here uses
	// the default.
	Prompts map[string]string `json:"prompts,omitempty"`
}

// Item is an item as the API shows it.
type Item struct {
	ID        uuid.UUID    `json:"id"`
	RepoID    uuid.UUID    `json:"repo_id"`
	Repo      string       `json:"repo"` // the repo's current name
	Number    int          `json:"number"`
	Slug      string       `json:"slug"`
	Title     string       `json:"title"`
	Body      string       `json:"body"`
	State     string       `json:"state"`
	Owner     string       `json:"owner"`          // who acts next: human, engine, or "" when done
	Waiting   bool         `json:"waiting"`        // a human acts next
	Hint      string       `json:"hint,omitempty"` // when waiting: what to do
	Signals   []string     `json:"signals"`        // the signals valid in State
	Test      string       `json:"test,omitempty"`
	Base      string       `json:"base,omitempty"`
	Sections  []Section    `json:"sections"`
	History   []Change     `json:"history"`
	Created   time.Time    `json:"created"`
	CreatedBy domain.Actor `json:"created_by"`
	Updated   time.Time    `json:"updated"`
	Branch    *Branch      `json:"branch,omitempty"` // as last pushed
	Runs      []RunInfo    `json:"runs"`             // agent runs, oldest first

	runIDs []uuid.UUID
}

// Branch is an item's branch as last pushed to the repo's remote.
type Branch struct {
	Name    string    `json:"name"`
	BaseSHA string    `json:"base_sha"`
	HeadSHA string    `json:"head_sha"`
	Remote  string    `json:"remote"`
	At      time.Time `json:"at"`
}

// RunInfo summarizes an agent run; Transcript has what it said.
type RunInfo struct {
	ID         uuid.UUID `json:"id"`
	ItemID     uuid.UUID `json:"item_id"`
	Stage      string    `json:"stage"`
	Started    time.Time `json:"started"`
	Running    bool      `json:"running"`
	Finished   time.Time `json:"finished"`
	Outcome    string    `json:"outcome,omitempty"`
	CostUSD    float64   `json:"cost_usd"`
	DurationMS int64     `json:"duration_ms,omitempty"`
	Error      string    `json:"error,omitempty"`
	Messages   int       `json:"messages"`
	LastSeq    int64     `json:"last_seq"` // the run's latest event in the log
}

// Section is a section of an item's text, with who added it and when.
type Section struct {
	domain.Section
	Actor domain.Actor `json:"actor"`
	At    time.Time    `json:"at"`
}

// Change is one transition in an item's history.
type Change struct {
	Seq    int64        `json:"seq"`
	At     time.Time    `json:"at"`
	Signal string       `json:"signal"`
	From   string       `json:"from"`
	To     string       `json:"to"`
	Actor  domain.Actor `json:"actor"`
}

// Filter selects items: by repo and state when set; Waiting keeps only
// items a human acts on next.
type Filter struct {
	Repo    string
	State   string
	Waiting bool
}

// index is the projection the service reads from: every repo and item,
// rebuilt by replay and kept current by the store's publisher. It renders
// each item it changes.
type index struct {
	mu      sync.RWMutex
	wf      workflow.Workflow
	repoDir string // where repos are cloned

	repos    map[uuid.UUID]*Repo
	byName   map[string]uuid.UUID
	items    map[uuid.UUID]*Item
	runs     map[uuid.UUID]*RunInfo
	accts    map[uuid.UUID]*Account
	byHandle map[string]uuid.UUID
	byRef    map[itemKey]uuid.UUID
	lastNum  map[uuid.UUID]int // by repo ID
	seq      int64             // the last event applied
}

func newIndex(wf workflow.Workflow, repoDir string) *index {
	return &index{
		wf: wf, repoDir: repoDir,
		repos: map[uuid.UUID]*Repo{}, byName: map[string]uuid.UUID{},
		items: map[uuid.UUID]*Item{}, byRef: map[itemKey]uuid.UUID{}, runs: map[uuid.UUID]*RunInfo{},
		accts: map[uuid.UUID]*Account{}, byHandle: map[string]uuid.UUID{},
		lastNum: map[uuid.UUID]int{},
	}
}

// itemKey finds an item by its repo's ID and its number.
type itemKey struct {
	repo uuid.UUID
	n    int
}

// ref is how messages name an item: rcy.sh/test#3.
func ref(repo string, n int) string { return fmt.Sprintf("%s#%d", repo, n) }

// Publish applies one recorded event, live or during replay. A projection
// error is logged, not returned: the event is already stored, and failing
// here would only stop the index from seeing the events after it.
func (x *index) Publish(rec evoke.RecordedEvent, replay bool) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if err := x.apply(rec); err != nil {
		log.Printf("index: event %d (%s): %v", rec.Sequence, rec.EventType, err)
	}
	return nil
}

// apply updates the index for rec.
func (x *index) apply(rec evoke.RecordedEvent) error {
	x.seq = rec.Sequence
	at := time.Unix(rec.RecordedAt, 0)
	switch e := rec.Event.(type) {
	case domain.RepoRegistered:
		x.repos[rec.AggregateID] = &Repo{ID: rec.AggregateID, Name: e.Name, Forge: e.Forge, URL: e.URL, Base: e.Base, Test: e.Test, Account: e.Account,
			Dir: filepath.Join(x.repoDir, filepath.FromSlash(e.Name))}
		x.byName[e.Name] = rec.AggregateID
		return nil
	case domain.RepoFieldSet:
		r, ok := x.repos[rec.AggregateID]
		if !ok {
			return fmt.Errorf("unknown repo %s", rec.AggregateID)
		}
		switch e.Key {
		case "base":
			r.Base = e.Value
		case "test":
			r.Test = e.Value
		case "account":
			r.Account = e.Value
		}
		return nil
	case domain.AccountAdded:
		x.accts[rec.AggregateID] = &Account{ID: rec.AggregateID, Handle: e.Handle, Forge: e.Forge, PublicKey: e.PublicKey,
			Fingerprint: e.Fingerprint, KeyFile: e.KeyFile, Name: e.Name, Email: e.Email}
		x.byHandle[e.Handle] = rec.AggregateID
		return nil
	case domain.AccountFieldSet:
		a, ok := x.accts[rec.AggregateID]
		if !ok {
			return fmt.Errorf("unknown account %s", rec.AggregateID)
		}
		switch e.Key {
		case "name":
			a.Name = e.Value
		case "email":
			a.Email = e.Value
		}
		return nil
	case domain.RepoPromptSet:
		r, ok := x.repos[rec.AggregateID]
		if !ok {
			return fmt.Errorf("unknown repo %s", rec.AggregateID)
		}
		if e.Text == "" {
			delete(r.Prompts, e.Stage)
		} else {
			if r.Prompts == nil {
				r.Prompts = map[string]string{}
			}
			r.Prompts[e.Stage] = e.Text
		}
		return nil
	case domain.RunStarted:
		it, ok := x.items[e.ItemID]
		if !ok {
			return fmt.Errorf("run %s: unknown item %s", rec.AggregateID, e.ItemID)
		}
		x.runs[rec.AggregateID] = &RunInfo{ID: rec.AggregateID, ItemID: e.ItemID, Stage: e.Stage, Started: at, Running: true, LastSeq: rec.Sequence}
		it.runIDs = append(it.runIDs, rec.AggregateID)
		return nil
	case domain.RunOutput:
		r, ok := x.runs[rec.AggregateID]
		if !ok {
			return fmt.Errorf("output for unknown run %s", rec.AggregateID)
		}
		r.Messages++
		r.LastSeq = rec.Sequence
		return nil
	case domain.RunFinished:
		r, ok := x.runs[rec.AggregateID]
		if !ok {
			return fmt.Errorf("unknown run %s", rec.AggregateID)
		}
		r.Running, r.Finished, r.LastSeq = false, at, rec.Sequence
		r.Outcome, r.CostUSD, r.DurationMS, r.Error = e.Outcome, e.CostUSD, e.DurationMS, e.Error
		return nil
	case domain.ItemCreated:
		r, ok := x.repos[e.RepoID]
		if !ok {
			return fmt.Errorf("item %s: unknown repo %s", rec.AggregateID, e.RepoID)
		}
		it := &Item{
			ID: rec.AggregateID, RepoID: e.RepoID, Repo: r.Name, Number: e.Number, Slug: e.Slug,
			Title: e.Title, Body: e.Body, State: e.State,
			Sections: []Section{}, History: []Change{}, Created: at, CreatedBy: e.Actor, Updated: at,
		}
		x.items[it.ID] = it
		x.byRef[itemKey{e.RepoID, e.Number}] = it.ID
		if e.Number > x.lastNum[e.RepoID] {
			x.lastNum[e.RepoID] = e.Number
		}
		return nil
	}

	it, ok := x.items[rec.AggregateID]
	if !ok {
		return fmt.Errorf("unknown item %s", rec.AggregateID)
	}
	it.Updated = at
	switch e := rec.Event.(type) {
	case domain.ItemFieldSet:
		switch e.Key {
		case "title":
			it.Title = e.Value
		case "test":
			it.Test = e.Value
		case "base":
			it.Base = e.Value
		}
	case domain.Transitioned:
		it.State = e.To
		it.History = append(it.History, Change{Seq: rec.Sequence, At: at, Signal: e.Signal, From: e.From, To: e.To, Actor: e.Actor})
	case domain.SectionAppended:
		it.Sections = append(it.Sections, Section{Section: e.Section, Actor: e.Actor, At: at})
	case domain.BranchPushed:
		it.Branch = &Branch{Name: e.Branch, BaseSHA: e.BaseSHA, HeadSHA: e.HeadSHA, Remote: e.Remote, At: at}
	default:
		return fmt.Errorf("unhandled event %T", rec.Event)
	}
	return nil
}

// view returns a copy of it, safe to hand out, with its derived fields set.
func (x *index) view(it *Item) Item {
	v := *it
	if r, ok := x.repos[it.RepoID]; ok {
		v.Repo = r.Name // current, should the repo be renamed
	}
	v.Sections = append([]Section{}, it.Sections...)
	v.History = append([]Change{}, it.History...)
	if it.Branch != nil {
		b := *it.Branch
		v.Branch = &b
	}
	v.runIDs = nil
	v.Runs = make([]RunInfo, 0, len(it.runIDs))
	for _, id := range it.runIDs {
		v.Runs = append(v.Runs, *x.runs[id])
	}
	st, _ := x.wf.State(it.State)
	v.Owner = workflow.OwnerKind(st.Owner)
	v.Waiting = v.Owner == domain.KindHuman
	v.Hint = st.Hint
	v.Signals = x.wf.Signals(it.State)
	if v.Signals == nil {
		v.Signals = []string{}
	}
	return v
}

func (x *index) repo(name string) (Repo, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	id, ok := x.byName[name]
	if !ok {
		return Repo{}, fmt.Errorf("repo %s: %w", name, domain.ErrNotFound)
	}
	return x.repoView(x.repos[id]), nil
}

func (x *index) repoList() []Repo {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make([]Repo, 0, len(x.repos))
	for _, r := range x.repos {
		out = append(out, x.repoView(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (x *index) nextNumber(repo uuid.UUID) int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.lastNum[repo] + 1
}

func (x *index) item(repo string, n int) (Item, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	id, ok := x.byRef[itemKey{x.byName[repo], n}]
	if !ok {
		return Item{}, fmt.Errorf("item %s: %w", ref(repo, n), domain.ErrNotFound)
	}
	return x.view(x.items[id]), nil
}

func (x *index) itemList(f Filter) []Item {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := []Item{}
	for _, it := range x.items {
		if f.Repo != "" && it.RepoID != x.byName[f.Repo] || f.State != "" && it.State != f.State {
			continue
		}
		v := x.view(it)
		if f.Waiting && !v.Waiting {
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Number < out[j].Number
	})
	return out
}

// repoView returns a copy of r, safe to hand out.
func (x *index) repoView(r *Repo) Repo {
	v := *r
	if r.Prompts != nil {
		v.Prompts = map[string]string{}
		for k, p := range r.Prompts {
			v.Prompts[k] = p
		}
	}
	return v
}

func (x *index) itemByID(id uuid.UUID) (Item, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	it, ok := x.items[id]
	if !ok {
		return Item{}, fmt.Errorf("item %s: %w", id, domain.ErrNotFound)
	}
	return x.view(it), nil
}

func (x *index) run(id uuid.UUID) (RunInfo, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	r, ok := x.runs[id]
	if !ok {
		return RunInfo{}, fmt.Errorf("run %s: %w", id, domain.ErrNotFound)
	}
	return *r, nil
}

// findRun returns the run whose ID is, or starts with, ref (such as the
// 8-character form orange prints; at least 4 characters).
func (x *index) findRun(ref string) (RunInfo, error) {
	if id, err := uuid.Parse(ref); err == nil {
		return x.run(id)
	}
	if len(ref) < 4 {
		return RunInfo{}, fmt.Errorf("run %q: give at least 4 characters of its ID: %w", ref, domain.ErrInvalid)
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	var found *RunInfo
	for id, r := range x.runs {
		if strings.HasPrefix(id.String(), ref) {
			if found != nil {
				return RunInfo{}, fmt.Errorf("run %s is ambiguous; give more of its ID: %w", ref, domain.ErrInvalid)
			}
			found = r
		}
	}
	if found == nil {
		return RunInfo{}, fmt.Errorf("run %s: %w", ref, domain.ErrNotFound)
	}
	return *found, nil
}

// Account is an identity orange acts as on a forge, as the API shows it.
type Account struct {
	ID          uuid.UUID `json:"id"`
	Handle      string    `json:"handle"`
	Forge       string    `json:"forge"`
	PublicKey   string    `json:"public_key"`
	Fingerprint string    `json:"fingerprint"`
	KeyFile     string    `json:"key_file"`
	Name        string    `json:"name"` // commits are authored as Name <Email>
	Email       string    `json:"email"`
	Repos       []string  `json:"repos"` // the repos that use it
}

func (x *index) accountView(a *Account) Account {
	v := *a
	v.Repos = []string{}
	for _, r := range x.repos {
		if r.Account == a.Handle {
			v.Repos = append(v.Repos, r.Name)
		}
	}
	sort.Strings(v.Repos)
	return v
}

func (x *index) account(handle string) (Account, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	id, ok := x.byHandle[handle]
	if !ok {
		return Account{}, fmt.Errorf("account %s: %w", handle, domain.ErrNotFound)
	}
	return x.accountView(x.accts[id]), nil
}

// accountForForge returns the account orange acts as on forge, if it has
// one (one per forge for now).
func (x *index) accountForForge(forge string) (Account, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, a := range x.accts {
		if a.Forge == forge {
			return x.accountView(a), true
		}
	}
	return Account{}, false
}

func (x *index) accountList() []Account {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make([]Account, 0, len(x.accts))
	for _, a := range x.accts {
		out = append(out, x.accountView(a))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
	return out
}
