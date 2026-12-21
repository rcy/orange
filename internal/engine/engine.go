// Package engine is the part of the orange service that does the work: it
// plans and codes items with agents, in worktrees of the service's own
// clones, pushes their branches, and notices when a branch has landed on
// the forge. It acts only through the service, as the engine actor, so
// everything it does is an event like anything a person does.
//
// It runs one agent at a time. It wakes when anything is recorded (an item
// you approve is picked up at once), and on a timer, which is when it
// checks the remote for merged branches. On start it recovers items left
// mid-run by a crash or restart.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/service"
)

// Config configures an engine.
type Config struct {
	Claude   string        // the claude binary ("" for "claude")
	Budget   string        // USD an agent run may spend (--max-budget-usd); "" for 5
	Interval time.Duration // how often to check for merged branches; 0 for a minute
	Log      *log.Logger   // nil for the standard logger
}

// Engine does the service's work.
type Engine struct {
	ctx   context.Context // while running: done when orange is stopping
	svc   *service.Service
	cfg   Config
	actor domain.Actor
	log   *log.Logger

	noAccount bool                 // logged that there's no account, so there's no work
	splitErr  map[uuid.UUID]string // the last failure logged per split item
}

// Me is the actor the engine acts as.
var Me = domain.Actor{Kind: domain.KindEngine, ID: "orange", Source: "engine"}

// New returns an engine working through svc.
func New(svc *service.Service, cfg Config) *Engine {
	if cfg.Budget == "" {
		cfg.Budget = "5"
	}
	if cfg.Interval == 0 {
		cfg.Interval = time.Minute
	}
	l := cfg.Log
	if l == nil {
		l = log.Default()
	}
	return &Engine{svc: svc, cfg: cfg, actor: Me, log: l, splitErr: map[uuid.UUID]string{}}
}

// Run recovers interrupted items, then works until ctx is done: a pass on
// start, after anything is recorded, and on every interval (which also
// checks for merged branches). Once a shutdown is asked for, it starts no
// new work, and returns when the run in progress (if any) is done.
func (e *Engine) Run(ctx context.Context) error {
	e.Recover()
	wake := make(chan struct{}, 1)
	go e.listen(ctx, wake)
	tick := time.NewTicker(e.cfg.Interval)
	defer tick.Stop()
	e.Step(ctx, true)
	for {
		if e.svc.IsDraining() {
			return nil // Step returns only between runs
		}
		select {
		case <-ctx.Done():
			return nil
		case <-e.svc.Draining():
			return nil
		case <-wake:
			e.Step(ctx, false)
		case <-tick.C:
			e.Step(ctx, true)
		}
	}
}

// listen signals wake (without blocking: one pending wake is enough) for
// every event that could give the engine work: anything but agent output.
func (e *Engine) listen(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		events, stop := e.svc.Subscribe()
		for done := false; !done; {
			select {
			case <-ctx.Done():
				stop()
				return
			case rec, ok := <-events:
				if !ok {
					done = true // dropped for falling behind; subscribe again
					break
				}
				if rec.Type == "RunOutput" {
					continue
				}
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
		stop()
	}
}

// Step does all the work there is now, one item at a time: it starts the
// next step of every split that's ready for one, plans every item in plan
// and codes every item in code, and if checkMerges, checks
// items in code-review for merged branches. It returns when there is
// nothing left to do (or ctx is done).
func (e *Engine) Step(ctx context.Context, checkMerges bool) {
	e.ctx = ctx
	// Without an account orange can't fetch or push (it never uses your
	// credentials), so it does nothing; items wait.
	if _, ok := e.svc.Account(); !ok {
		if !e.noAccount {
			e.log.Print("orange has no account, so it does no work (it never uses your own credentials); items wait until: orange account add <handle>")
			e.noAccount = true
		}
		return
	}
	if e.noAccount {
		e.log.Print("orange has an account again; working")
		e.noAccount = false
	}
	fetched := map[string]bool{} // repos fetched this step
	if e.svc.IsDraining() {
		return // shutting down: no new work
	}
	e.splits()
	for ctx.Err() == nil && !e.svc.IsDraining() {
		it, ok := e.next()
		if !ok {
			break
		}
		repo, err := e.svc.Repo(it.Repo)
		if err != nil {
			e.log.Printf("%s#%d: %v", it.Repo, it.Number, err)
			return
		}
		if !fetched[repo.Name] {
			if err := gitutil.Fetch(repo.Dir); err != nil {
				e.log.Printf("%s: fetching: %v", repo.Name, err) // work from what we have
			}
			fetched[repo.Name] = true
		}
		switch it.State {
		case "plan":
			e.plan(it, repo)
		case "code":
			e.code(it, repo)
		case "merge-conflict":
			e.resolve(it, repo)
		}
	}
	if ctx.Err() == nil {
		e.cleanupAbandoned(fetched)
	}
	if checkMerges && ctx.Err() == nil && !e.svc.IsDraining() {
		e.checkMerges(fetched)
	}
}

// next returns the oldest item waiting for the engine to plan or code it.
func (e *Engine) next() (service.Item, bool) {
	var found *service.Item
	for _, it := range e.svc.Items(service.Filter{}) {
		if it.State != "plan" && it.State != "code" && it.State != "merge-conflict" {
			continue
		}
		if found == nil || it.Updated.Before(found.Updated) {
			it := it
			found = &it
		}
	}
	if found == nil {
		return service.Item{}, false
	}
	return *found, true
}

// Recover finishes what a crash or restart interrupted: any run still
// marked running is finished as failed, and items left in planning or
// coding go to plan-blocked or code-blocked with a note, for you to retry.
func (e *Engine) Recover() {
	for _, it := range e.svc.Items(service.Filter{}) {
		for _, r := range it.Runs {
			if r.Running {
				if err := e.svc.FinishRun(r.ID, "failed", "", 0, time.Since(r.Started), "orange stopped during the run", e.actor); err != nil {
					e.log.Printf("%s#%d: finishing run %s: %v", it.Repo, it.Number, short(r.ID.String()), err)
				}
			}
		}
		signal := map[string]string{"planning": "fail", "coding": "blocked", "merge-conflict-resolving": "blocked"}[it.State]
		if signal == "" {
			continue
		}
		note := &domain.Section{Kind: "blocked", Heading: "Interrupted", Body: fmt.Sprintf(
			"orange stopped while %s this item, so the run didn't finish. Nothing is lost: any work is on the item's branch.\n\nRun `orange retry %d` to try again.", it.State, it.Number)}
		if _, err := e.svc.Fire(it.Repo, it.Number, signal, e.actor, it.State, note); err != nil {
			e.log.Printf("%s#%d: recovering from %s: %v", it.Repo, it.Number, it.State, err)
			continue
		}
		e.log.Printf("%s#%d: was %s when orange stopped; blocked for you to retry", it.Repo, it.Number, it.State)
	}
}

// claim moves an item from state (plan or code) into its in-progress state.
// It returns false, quietly, if someone moved it first.
func (e *Engine) claim(it service.Item) (service.Item, bool) {
	claimed, err := e.svc.Fire(it.Repo, it.Number, "start", e.actor, it.State, nil)
	if errors.Is(err, domain.ErrConflict) {
		return it, false
	}
	if err != nil {
		e.log.Printf("%s#%d: claiming: %v", it.Repo, it.Number, err)
		return it, false
	}
	return claimed, true
}

// branchFor is an item's branch: orange/<N>-<slug>.
func branchFor(it service.Item) string { return fmt.Sprintf("orange/%d-%s", it.Number, it.Slug) }

// worktreeFor is where an item's worktree lives: worktrees/<repo>/<N>-<slug>
// in the service's home.
func (e *Engine) worktreeFor(it service.Item) string {
	return filepath.Join(e.svc.Home(), "worktrees", filepath.FromSlash(it.Repo), fmt.Sprintf("%d-%s", it.Number, it.Slug))
}

// baseOf is the branch an item's work is based on and lands in.
func baseOf(it service.Item, repo service.Repo) string {
	if it.Base != "" {
		return it.Base
	}
	return repo.Base
}

// testOf is the command that runs an item's tests.
func testOf(it service.Item, repo service.Repo) string {
	if it.Test != "" {
		return it.Test
	}
	return repo.Test
}

// DefaultPrompt is the prompt stage ("plan" or "implement") uses unless a
// repo sets its own.
func DefaultPrompt(stage string) string { return defaultPrompts[stage] }

// promptFor is the repo's prompt for stage, or the default.
func promptFor(repo service.Repo, stage string) string {
	if p := repo.Prompts[stage]; p != "" {
		return p
	}
	return defaultPrompts[stage]
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
