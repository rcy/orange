package domain

import (
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/rcy/evoke"
)

// An Account is the identity an orange instance acts as: the bot account
// it pushes as (orange.rcy.sh on Tangled), for every repo. Over SSH the key
// is what says who pushes, so an account is a handle and the key published
// on it; orange keeps the private key in its home, and only the public key
// and the key's path go in the log. Name and Email are what its commits
// are authored as. An instance has at most one (the service enforces it).

// AccountAdded: orange can act as Handle on Forge, with the SSH key at
// KeyFile (whose public half is PublicKey, published on the account).
type AccountAdded struct {
	Handle      string `json:"handle"`
	Forge       string `json:"forge"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	KeyFile     string `json:"key_file"`
	Name        string `json:"name"`
	Email       string `json:"email"`
}

// AccountFieldSet: one of AccountFields changed.
type AccountFieldSet struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// AccountFields are the account settings SetAccountField may change: its
// commit identity.
var AccountFields = []string{"name", "email"}

// AddAccount records an account (a new random ID). The service makes its
// key first.
type AddAccount struct {
	ID                                                          uuid.UUID
	Handle, Forge, PublicKey, Fingerprint, KeyFile, Name, Email string
}

func (c AddAccount) AggregateID() uuid.UUID { return c.ID }

// SetAccountField sets one of AccountFields.
type SetAccountField struct {
	ID         uuid.UUID
	Key, Value string
}

func (c SetAccountField) AggregateID() uuid.UUID { return c.ID }

// Account is an identity orange acts as.
type Account struct {
	ID    uuid.UUID
	Added bool
}

// NewAccount returns the empty Account aggregate for id.
func NewAccount(id uuid.UUID) *Account { return &Account{ID: id} }

func (a *Account) HandleCommand(cmd evoke.Command) ([]evoke.Event, error) {
	switch c := cmd.(type) {
	case AddAccount:
		if a.Added {
			return nil, fmt.Errorf("account %s: %w", c.Handle, ErrExists)
		}
		if c.Handle == "" || c.Forge == "" || c.PublicKey == "" || c.KeyFile == "" || c.Name == "" || c.Email == "" {
			return nil, fmt.Errorf("an account needs a handle, forge, key, name and email: %w", ErrInvalid)
		}
		return []evoke.Event{AccountAdded{Handle: c.Handle, Forge: c.Forge, PublicKey: c.PublicKey, Fingerprint: c.Fingerprint,
			KeyFile: c.KeyFile, Name: c.Name, Email: c.Email}}, nil
	case SetAccountField:
		if !a.Added {
			return nil, fmt.Errorf("account %s: %w", c.ID, ErrNotFound)
		}
		if !slices.Contains(AccountFields, c.Key) {
			return nil, fmt.Errorf("account field %q (want one of %v): %w", c.Key, AccountFields, ErrInvalid)
		}
		if c.Value == "" {
			return nil, fmt.Errorf("%s can't be empty: %w", c.Key, ErrInvalid)
		}
		return []evoke.Event{AccountFieldSet{Key: c.Key, Value: c.Value}}, nil
	}
	return nil, fmt.Errorf("account: unknown command %T", cmd)
}

func (a *Account) Apply(e evoke.Event) error {
	switch e.(type) {
	case AccountAdded:
		a.Added = true
	case AccountFieldSet:
	default:
		return fmt.Errorf("account: unknown event %T", e)
	}
	return nil
}
