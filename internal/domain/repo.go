package domain

import (
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/rcy/evoke"
)

// RepoRegistered: a remote was registered under Name.
type RepoRegistered struct {
	Name  string `json:"name"`
	Forge string `json:"forge"` // remote.Tangled or remote.Git
	URL   string `json:"url"`   // the git remote orange clones from and pushes to
	Base  string `json:"base"`  // the branch work is based on and merged into
	Test  string `json:"test"`  // the default test command for its items
	// Account is the handle of the account orange acts as on the repo's
	// forge (pushes with its key, commits as it); "" for git's defaults.
	Account string `json:"account,omitempty"`
}

// RepoFieldSet: one of RepoFields changed.
type RepoFieldSet struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// RepoPromptSet: the repo's prompt for a stage was set (empty Text: back to
// the default).
type RepoPromptSet struct {
	Stage string `json:"stage"`
	Text  string `json:"text"`
}

// PromptStages are the stages a repo can have its own prompt for.
var PromptStages = []string{"plan", "implement"}

// RepoFields are the repo settings SetRepoField may change.
var RepoFields = []string{"base", "test", "account"}

// RegisterRepo registers a remote as a new repo with ID (a new random ID).
// Base is required: the service reads it from the remote's HEAD when it
// isn't given.
type RegisterRepo struct {
	ID                                    uuid.UUID
	Name, Forge, URL, Base, Test, Account string
}

func (c RegisterRepo) AggregateID() uuid.UUID { return c.ID }

// SetRepoField sets one of RepoFields.
type SetRepoField struct {
	ID         uuid.UUID
	Key, Value string
}

func (c SetRepoField) AggregateID() uuid.UUID { return c.ID }

// SetRepoPrompt sets the repo's prompt for Stage; empty Text resets it.
type SetRepoPrompt struct {
	ID          uuid.UUID
	Stage, Text string
}

func (c SetRepoPrompt) AggregateID() uuid.UUID { return c.ID }

// Repo is a registered remote.
type Repo struct {
	ID         uuid.UUID
	Registered bool
	RepoRegistered
}

// NewRepo returns the empty Repo aggregate for id.
func NewRepo(id uuid.UUID) *Repo { return &Repo{ID: id} }

func (r *Repo) HandleCommand(cmd evoke.Command) ([]evoke.Event, error) {
	switch c := cmd.(type) {
	case RegisterRepo:
		if r.Registered {
			return nil, fmt.Errorf("repo %s: %w", c.Name, ErrExists)
		}
		if c.Name == "" || c.URL == "" || c.Forge == "" || c.Base == "" {
			return nil, fmt.Errorf("repo needs a name, forge, URL and base: %w", ErrInvalid)
		}
		return []evoke.Event{RepoRegistered{Name: c.Name, Forge: c.Forge, URL: c.URL, Base: c.Base, Test: c.Test, Account: c.Account}}, nil
	case SetRepoField:
		if !r.Registered {
			return nil, fmt.Errorf("repo %s: %w", c.ID, ErrNotFound)
		}
		if !slices.Contains(RepoFields, c.Key) {
			return nil, fmt.Errorf("repo field %q (want one of %v): %w", c.Key, RepoFields, ErrInvalid)
		}
		if c.Key == "base" && c.Value == "" {
			return nil, fmt.Errorf("base can't be empty: %w", ErrInvalid)
		}
		return []evoke.Event{RepoFieldSet{Key: c.Key, Value: c.Value}}, nil
	case SetRepoPrompt:
		if !r.Registered {
			return nil, fmt.Errorf("repo %s: %w", c.ID, ErrNotFound)
		}
		if !slices.Contains(PromptStages, c.Stage) {
			return nil, fmt.Errorf("prompt stage %q (want one of %v): %w", c.Stage, PromptStages, ErrInvalid)
		}
		return []evoke.Event{RepoPromptSet{Stage: c.Stage, Text: c.Text}}, nil
	}
	return nil, fmt.Errorf("repo: unknown command %T", cmd)
}

func (r *Repo) Apply(e evoke.Event) error {
	switch e := e.(type) {
	case RepoRegistered:
		r.Registered = true
		r.RepoRegistered = e
	case RepoPromptSet:
	case RepoFieldSet:
		switch e.Key {
		case "base":
			r.Base = e.Value
		case "test":
			r.Test = e.Value
		case "account":
			r.Account = e.Value
		}
	default:
		return fmt.Errorf("repo: unknown event %T", e)
	}
	return nil
}
