package service

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/remote"
)

// AddAccount makes an SSH key for orange to act as handle on forge, in
// keys/<handle>/ in the home, and records the account with the key's
// public half; name and email are what its commits are authored as
// (defaults: "orange", orange@<handle>). Publish the public key on the
// account (on Tangled: its Settings → Keys) so the forge accepts orange's
// pushes as that account. The private key stays on disk, never in the log.
func (s *Service) AddAccount(handle, forge, name, email string) (Account, error) {
	handle = strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if handle == "" || strings.ContainsAny(handle, "/ \t") {
		return Account{}, fmt.Errorf("%q is not an account handle: %w", handle, domain.ErrInvalid)
	}
	if forge == "" {
		forge = remote.Tangled
	}
	if name == "" {
		name = "orange"
	}
	if email == "" {
		email = "orange@" + handle
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.idx.account(handle); err == nil {
		return Account{}, fmt.Errorf("account %s: %w", handle, domain.ErrExists)
	}
	if a, ok := s.idx.accountForForge(forge); ok {
		return Account{}, fmt.Errorf("orange already acts as %s on %s (one account per forge for now): %w", a.Handle, forge, domain.ErrExists)
	}
	dir := filepath.Join(s.home, "keys", handle)
	key := filepath.Join(dir, "id_ed25519")
	if _, err := os.Stat(key); err == nil {
		return Account{}, fmt.Errorf("%s already exists, but %s isn't an account; move it away and try again: %w", key, handle, domain.ErrExists)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Account{}, err
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "orange "+handle, "-f", key).CombinedOutput(); err != nil {
		return Account{}, fmt.Errorf("ssh-keygen: %v: %s", err, strings.TrimSpace(string(out)))
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		return Account{}, err
	}
	fp, err := exec.Command("ssh-keygen", "-l", "-f", key+".pub").Output()
	if err != nil {
		return Account{}, fmt.Errorf("ssh-keygen -l: %w", err)
	}
	fingerprint := strings.Fields(string(fp))
	if len(fingerprint) < 2 {
		return Account{}, errors.New("ssh-keygen -l: no fingerprint")
	}
	cmd := domain.AddAccount{ID: uuid.New(), Handle: handle, Forge: forge, PublicKey: strings.TrimSpace(string(pub)),
		Fingerprint: fingerprint[1], KeyFile: key, Name: name, Email: email}
	if err := s.accts.Handle(cmd); err != nil {
		os.RemoveAll(dir) // the key just made; nothing uses it yet
		return Account{}, clean(err)
	}
	log.Printf("account %s on %s: key %s at %s", handle, forge, fingerprint[1], key)
	return s.idx.account(handle)
}

// SetAccountField sets one of domain.AccountFields (its commit identity),
// and updates the clones of the repos that use it.
func (s *Service) SetAccountField(handle, key, value string) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.idx.account(handle)
	if err != nil {
		return Account{}, err
	}
	if err := s.accts.Handle(domain.SetAccountField{ID: a.ID, Key: key, Value: value}); err != nil {
		return Account{}, clean(err)
	}
	if a, err = s.idx.account(handle); err != nil {
		return Account{}, err
	}
	for _, name := range a.Repos {
		if r, err := s.idx.repo(name); err == nil {
			if err := s.applyRepoGit(r); err != nil {
				log.Printf("%s: setting up the clone's git config: %v", r.Name, err)
			}
		}
	}
	return a, nil
}

// Accounts returns the accounts orange can act as, by handle.
func (s *Service) Accounts() []Account { return s.idx.accountList() }

// Account returns the account with handle.
func (s *Service) Account(handle string) (Account, error) { return s.idx.account(handle) }

// applyRepoGit makes the repo's clone (and so all its worktrees) act as the
// repo's account: every fetch and push offers only the account's key, and
// commits are authored as it. A repo with no account uses git's defaults.
func (s *Service) applyRepoGit(r Repo) error {
	if _, err := os.Stat(r.Dir); err != nil {
		return err
	}
	if r.Account == "" {
		for _, key := range []string{"core.sshCommand", "user.name", "user.email"} {
			if err := gitutil.UnsetConfig(r.Dir, key); err != nil {
				return err
			}
		}
		return nil
	}
	a, err := s.idx.account(r.Account)
	if err != nil {
		return err
	}
	for key, value := range map[string]string{
		"core.sshCommand": gitutil.SSHCommand(a.KeyFile),
		"user.name":       a.Name,
		"user.email":      a.Email,
	} {
		if err := gitutil.SetConfig(r.Dir, key, value); err != nil {
			return err
		}
	}
	return nil
}

// PushCheck is whether orange may push to a repo's remote.
type PushCheck struct {
	Repo    string `json:"repo"`
	Account string `json:"account,omitempty"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"` // the remote's refusal
}

// CheckPush checks, with a dry-run push from the clone (so as the repo's
// account), whether the remote would accept orange's pushes, for the
// named repo, or else for every repo that uses account handle. Nothing is
// pushed.
func (s *Service) CheckPush(handle, repo string) ([]PushCheck, error) {
	var names []string
	if repo != "" {
		names = []string{repo}
	} else {
		a, err := s.idx.account(handle)
		if err != nil {
			return nil, err
		}
		names = a.Repos
	}
	out := []PushCheck{}
	for _, name := range names {
		r, err := s.idx.repo(name)
		if err != nil {
			return nil, err
		}
		c := PushCheck{Repo: r.Name, Account: r.Account, OK: true}
		if err := gitutil.PushCheck(r.Dir); err != nil {
			c.OK, c.Error = false, err.Error()
		}
		out = append(out, c)
	}
	return out, nil
}
