// Package domain is orange's event-sourced model: the events that make up a
// repo's and an item's history, the commands that produce them, and the
// aggregates that decide whether a command is allowed. It does no I/O; the
// service package stores the events (with github.com/rcy/evoke) and builds
// its views from them.
//
// A Repo is a remote orange works on, registered by name (rcy.sh/test). An
// Item is one piece of work in a repo, numbered per repo, that moves through
// workflow.Default's states only by Fire, which fires a signal (start,
// approve, done, ...) and records the move as a Transitioned event. Every
// Fire names an Actor, and an actor may only fire the signals the workflow
// allows it to: by default
// those that leave states it owns (humans the states waiting on a human,
// the engine the rest), and some shared ones (merged).
//
// Repos and items are identified by random IDs, chosen by whoever issues the
// creating command, and events refer to other aggregates by ID (an item's
// RepoID), never by name, so a name can change without changing identity.
// The aggregates refuse to be created twice, but unique repo names and
// per-repo item numbers span aggregates: the service, which applies every
// command one at a time, enforces them.
package domain

import (
	"errors"

	"github.com/rcy/evoke"

	"orange/internal/workflow"
)

// Errors commands fail with; callers match them with errors.Is.
var (
	ErrNotFound   = errors.New("not found")                         // the repo or item doesn't exist
	ErrExists     = errors.New("already exists")                    // it was already created
	ErrInvalid    = errors.New("invalid")                           // a missing or bad field
	ErrBadSignal  = errors.New("signal not valid in state")         // no such transition
	ErrNotAllowed = errors.New("actor may not fire signal")         // the state isn't the actor's
	ErrConflict   = errors.New("item is not in the expected state") // ExpectState didn't match
)

// Actor kinds: the same as the workflow's, which says who may fire each
// event (workflow.Workflow.Allowed) and who acts next in each state.
const (
	KindHuman  = workflow.Human
	KindEngine = workflow.Engine
)

// Actor is who issued a command: Kind, who exactly (ID, e.g. a user name or
// a DID), and through what (Source, e.g. "cli" or "api").
type Actor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Source string `json:"source,omitempty"`
}

// RegisterEvents makes every domain event decodable by the store. Events
// are values throughout: evoke decodes stored events as values, and
// HandleCommand returns them the same way.
func RegisterEvents(r evoke.EventRegisterer) {
	for _, e := range []evoke.Event{
		AccountAdded{}, AccountSignedIn{}, AccountRemoved{},
		RepoRegistered{}, RepoFieldSet{}, RepoPromptSet{},
		ItemCreated{}, ItemFieldSet{}, Transitioned{}, SectionAppended{}, BranchPushed{}, RefHandled{}, PullLinked{},
		RunStarted{}, RunOutput{}, RunFinished{},
	} {
		evoke.RegisterEvent(r, e)
	}
}

// Mark returns err classified as kind (one of the Err values above): its
// message is err's alone, but errors.Is(…, kind) holds. Use it for errors
// from outside the domain, such as a failed clone, that should be reported
// as kind.
func Mark(err error, kind error) error {
	if err == nil {
		return nil
	}
	return marked{err, kind}
}

type marked struct{ err, kind error }

func (m marked) Error() string   { return m.err.Error() }
func (m marked) Unwrap() []error { return []error{m.err, m.kind} }
