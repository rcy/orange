// Package domain is orange's event-sourced model: the events that make up a
// repo's and an item's history, the commands that produce them, and the
// aggregates that decide whether a command is allowed. It does no I/O; the
// service package stores the events (with github.com/rcy/evoke) and builds
// its views from them.
//
// A Repo is a remote orange works on, registered by name (rcy.sh/test). An
// Item is one piece of work in a repo, numbered per repo, that moves through
// workflow.Default's states only by Fire. Every Fire names an Actor, and an
// actor may only fire events that leave states it owns: humans the states
// waiting on a human, the engine the rest.
//
// Aggregate IDs are derived from names (RepoID, ItemID), so registering a
// repo twice, or creating the same item number twice, is rejected by the
// aggregate itself.
package domain

import (
	"errors"
	"strconv"

	"github.com/google/uuid"
	"github.com/rcy/evoke"
)

// Errors commands fail with; callers match them with errors.Is.
var (
	ErrNotFound   = errors.New("not found")                         // the repo or item doesn't exist
	ErrExists     = errors.New("already exists")                    // it was already created
	ErrInvalid    = errors.New("invalid")                           // a missing or bad field
	ErrBadEvent   = errors.New("event not valid in state")          // no such transition
	ErrNotAllowed = errors.New("actor may not fire event")          // the state isn't the actor's
	ErrConflict   = errors.New("item is not in the expected state") // ExpectState didn't match
)

// Actor kinds. workflow.State.Owner says which one owns a state: "human"
// states belong to KindHuman, "tick" states to KindEngine.
const (
	KindHuman  = "human"
	KindEngine = "engine"
)

// Actor is who issued a command: Kind, who exactly (ID, e.g. a user name or
// a DID), and through what (Source, e.g. "cli" or "api").
type Actor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Source string `json:"source,omitempty"`
}

// namespace makes the name-derived IDs unique to orange.
var namespace = uuid.MustParse("6f72616e-6765-4f72-8167-650000000000")

// RepoID is the aggregate ID of the repo named name.
func RepoID(name string) uuid.UUID { return uuid.NewSHA1(namespace, []byte("repo:"+name)) }

// ItemID is the aggregate ID of item number n in the repo named repo.
func ItemID(repo string, n int) uuid.UUID {
	return uuid.NewSHA1(namespace, []byte("item:"+repo+"#"+strconv.Itoa(n)))
}

// RegisterEvents makes every domain event decodable by the store. Events
// are values throughout: evoke decodes stored events as values, and
// HandleCommand returns them the same way.
func RegisterEvents(r evoke.EventRegisterer) {
	for _, e := range []evoke.Event{
		RepoRegistered{}, RepoFieldSet{},
		ItemCreated{}, ItemFieldSet{}, Transitioned{}, SectionAppended{},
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
