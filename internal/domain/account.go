package domain

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/rcy/evoke"
)

// An Account is the identity an orange instance acts as: the bot account
// it pushes as (orange.rcy.sh on Tangled), for every repo. Over SSH the key
// is what says who pushes, so an account is a handle and the key published
// on it; orange keeps the private key in its home, and only the public key
// and the key's path go in the log. Commits are authored as the handle. An
// instance has at most one (the service enforces it).

// AccountAdded: orange acts as Handle on Forge, with the SSH key at KeyFile
// (whose public half is PublicKey, published on the account).
type AccountAdded struct {
	Handle      string `json:"handle"`
	Forge       string `json:"forge"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	KeyFile     string `json:"key_file"`
}

// AccountSignedIn: orange signed in to the account (with an app password
// kept, like the key, outside the log): DID is the account's, PDS its
// server. The DID is how orange recognizes the account on the forge (an
// issue assigned to it, its own comments).
type AccountSignedIn struct {
	DID string `json:"did"`
	PDS string `json:"pds"`
}

// SignInAccount records a sign-in.
type SignInAccount struct {
	ID       uuid.UUID
	DID, PDS string
}

func (c SignInAccount) AggregateID() uuid.UUID { return c.ID }

// AccountRemoved: orange no longer acts as the account (its key is
// deleted); it uses git's defaults until it has another.
type AccountRemoved struct{}

// RemoveAccount removes the account.
type RemoveAccount struct{ ID uuid.UUID }

func (c RemoveAccount) AggregateID() uuid.UUID { return c.ID }

// AddAccount records the account (a new random ID). The service makes its
// key first.
type AddAccount struct {
	ID                                             uuid.UUID
	Handle, Forge, PublicKey, Fingerprint, KeyFile string
}

func (c AddAccount) AggregateID() uuid.UUID { return c.ID }

// Account is the identity orange acts as.
type Account struct {
	ID      uuid.UUID
	Added   bool
	Removed bool
}

// NewAccount returns the empty Account aggregate for id.
func NewAccount(id uuid.UUID) *Account { return &Account{ID: id} }

func (a *Account) HandleCommand(cmd evoke.Command) ([]evoke.Event, error) {
	if c, ok := cmd.(SignInAccount); ok {
		if !a.Added || a.Removed {
			return nil, fmt.Errorf("account %s: %w", c.ID, ErrNotFound)
		}
		if c.DID == "" {
			return nil, fmt.Errorf("a sign-in needs the account's DID: %w", ErrInvalid)
		}
		return []evoke.Event{AccountSignedIn{DID: c.DID, PDS: c.PDS}}, nil
	}
	if c, ok := cmd.(RemoveAccount); ok {
		if !a.Added || a.Removed {
			return nil, fmt.Errorf("account %s: %w", c.ID, ErrNotFound)
		}
		return []evoke.Event{AccountRemoved{}}, nil
	}
	c, ok := cmd.(AddAccount)
	if !ok {
		return nil, fmt.Errorf("account: unknown command %T", cmd)
	}
	if a.Added {
		return nil, fmt.Errorf("account %s: %w", c.Handle, ErrExists)
	}
	if c.Handle == "" || c.Forge == "" || c.PublicKey == "" || c.KeyFile == "" {
		return nil, fmt.Errorf("an account needs a handle, forge and key: %w", ErrInvalid)
	}
	return []evoke.Event{AccountAdded{Handle: c.Handle, Forge: c.Forge, PublicKey: c.PublicKey, Fingerprint: c.Fingerprint, KeyFile: c.KeyFile}}, nil
}

func (a *Account) Apply(e evoke.Event) error {
	switch e.(type) {
	case AccountAdded:
		a.Added = true
	case AccountSignedIn:
	case AccountRemoved:
		a.Removed = true
	default:
		return fmt.Errorf("account: unknown event %T", e)
	}
	return nil
}
