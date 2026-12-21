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
	"time"

	"orange/internal/domain"
	"orange/internal/remote"
	"orange/internal/tangled"
)

// tangledSession is orange's signed-in Tangled client, made when first
// needed and reused; login is how it signs in (tests replace it).
type tangledSession struct {
	mu     sync.Mutex
	client *tangled.Client
	login  func(ctx context.Context, handle, password string) (*tangled.Client, error)
}

// passwordFile is where the account's app password is kept: next to its
// key, 0600, never in the log.
func passwordFile(a Account) string { return filepath.Join(filepath.Dir(a.KeyFile), "app-password") }

// ErrNotSignedIn means orange has no app password for its account.
var ErrNotSignedIn = domain.Mark(errors.New("orange isn't signed in to its account: orange account login"), domain.ErrInvalid)

// AccountLogin signs in to orange's account with an app password (made in
// the account's settings on its PDS). If it works, the password is kept
// (keys/<handle>/app-password, 0600) for orange to sign in with from now
// on, and the sign-in is recorded with the account's DID and PDS. The
// session is for the account's handle, so its DID is the handle's.
func (s *Service) AccountLogin(ctx context.Context, password string) (Account, error) {
	password = strings.TrimSpace(password)
	if password == "" {
		return Account{}, domain.Mark(errors.New("no app password given"), domain.ErrInvalid)
	}
	a, ok := s.idx.account()
	if !ok {
		return Account{}, ErrNoAccount
	}
	c, err := s.tg.login(ctx, a.Handle, password)
	if err != nil {
		return Account{}, domain.Mark(fmt.Errorf("signing in as %s: %w", a.Handle, err), domain.ErrInvalid)
	}
	if err := os.MkdirAll(filepath.Dir(a.KeyFile), 0o700); err != nil {
		return Account{}, err
	}
	if err := os.WriteFile(passwordFile(a), []byte(password+"\n"), 0o600); err != nil {
		return Account{}, err
	}
	s.mu.Lock()
	err = s.accts.Handle(domain.SignInAccount{ID: a.ID, DID: c.DID, PDS: c.PDS})
	s.mu.Unlock()
	if err != nil {
		return Account{}, clean(err)
	}
	s.tg.mu.Lock()
	s.tg.client = c
	s.tg.mu.Unlock()
	log.Printf("signed in to %s (%s on %s)", a.Handle, c.DID, c.PDS)
	a, _ = s.Account()
	return a, nil
}

// Tangled returns a client signed in as orange's account, signing in with
// the kept app password the first time (or after Forget).
func (s *Service) Tangled(ctx context.Context) (*tangled.Client, error) {
	s.tg.mu.Lock()
	defer s.tg.mu.Unlock()
	if s.tg.client != nil {
		return s.tg.client, nil
	}
	a, ok := s.idx.account()
	if !ok {
		return nil, ErrNoAccount
	}
	data, err := os.ReadFile(passwordFile(a))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotSignedIn
	}
	if err != nil {
		return nil, err
	}
	c, err := s.tg.login(ctx, a.Handle, strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("signing in as %s: %w", a.Handle, err)
	}
	s.tg.client = c
	return c, nil
}

// ForgetTangled drops the cached session, so the next Tangled signs in
// again (after an auth error, say).
func (s *Service) ForgetTangled() {
	s.tg.mu.Lock()
	s.tg.client = nil
	s.tg.mu.Unlock()
}

// ProbeTangled runs tangled.Probe on repo (owner/name) as orange's account:
// it writes to the repo (an issue, a comment, a label), so ask first.
func (s *Service) ProbeTangled(ctx context.Context, repo string) ([]tangled.ProbeStep, error) {
	c, err := s.Tangled(ctx)
	if err != nil {
		return nil, err
	}
	return tangled.Probe(ctx, c, repo, func(st tangled.ProbeStep) {
		log.Printf("probe %s: %s: ok=%v %s", repo, st.Name, st.OK, st.Detail)
	}), nil
}

// NewItem creates a draft in repo. On a Tangled repo the item is an issue
// there: it opens one as orange's account, assigned to itself, and the
// item takes its number. If opening it fails or times out, it looks for
// the issue before giving up (the write may have landed anyway), so a
// retry never opens two.
func (s *Service) NewItem(ctx context.Context, repo, title, body string, by domain.Actor) (Item, error) {
	r, err := s.idx.repo(repo)
	if err != nil {
		return Item{}, err
	}
	if r.Forge != remote.Tangled {
		return s.CreateItem(repo, title, body, by)
	}
	title, body = strings.TrimSpace(title), strings.TrimSpace(body)
	c, err := s.Tangled(ctx)
	if err != nil {
		return Item{}, err
	}
	tr, err := c.Repo(ctx, r.Name)
	if err != nil {
		return Item{}, err
	}
	if by.ID != "" {
		body += fmt.Sprintf("\n\n_Opened by orange for %s._", by.ID)
	}
	started := time.Now()
	ref, err := c.CreateIssue(ctx, tr, title, body, []string{c.DID})
	if err != nil {
		found, ok := findIssue(ctx, c, tr, title, started.Add(-time.Minute))
		if !ok {
			return Item{}, fmt.Errorf("opening the issue on Tangled: %w", err)
		}
		log.Printf("%s: opening the issue reported %v, but it was opened (#%d)", repo, err, tangled.Number(found))
		ref.URI = found
	}
	it, err := s.CreateItemAs(repo, title, body, by, ItemOrigin{Number: tangled.Number(ref.URI), Ref: ref.URI})
	if errors.Is(err, domain.ErrExists) {
		if it, ok := s.ItemByRef(ref.URI); ok {
			return it, nil // the poller took it in first
		}
	}
	return it, err
}

// findIssue looks for an issue orange's account opened with title since
// since, waiting a little for Tangled's index to show it.
func findIssue(ctx context.Context, c *tangled.Client, tr tangled.Repo, title string, since time.Time) (string, bool) {
	for i := 0; i < 5; i++ {
		ts, err := c.Tickets(ctx, tr, "")
		if err == nil {
			for _, t := range ts {
				created, _ := time.Parse(time.RFC3339Nano, t.Value.CreatedAt)
				if t.Author == c.DID && tangled.Text(t.Value.Title) == title && !t.Value.IsPull() && created.After(since) {
					return t.URI, true
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-time.After(3 * time.Second):
		}
	}
	return "", false
}
