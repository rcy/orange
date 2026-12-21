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

// AddAccount gives this orange instance its identity: it makes an SSH key
// in keys/<handle>/ in the home, records the account with the key's public
// half, and applies it to every repo's clone. name and email are what its
// commits are authored as (defaults: "orange", orange@<handle>). Publish
// the public key on the account (on Tangled: its Settings → Keys) so the
// forge accepts orange's pushes as that account. An instance has one
// account; the private key stays on disk, never in the log.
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
	if a, ok := s.idx.account(); ok {
		return Account{}, fmt.Errorf("orange already acts as %s: %w", a.Handle, domain.ErrExists)
	}
	dir := filepath.Join(s.home, "keys", handle)
	key := filepath.Join(dir, "id_ed25519")
	if _, err := os.Stat(key); err == nil {
		return Account{}, fmt.Errorf("%s already exists, but isn't orange's key; move it away and try again: %w", key, domain.ErrExists)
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
	log.Printf("orange acts as %s on %s: key %s at %s", handle, forge, fingerprint[1], key)
	s.applyAllRepoGit()
	a, _ := s.idx.account()
	return a, nil
}

// SetAccountField sets one of domain.AccountFields (the commit identity),
// and updates every repo's clone.
func (s *Service) SetAccountField(key, value string) (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.idx.account()
	if !ok {
		return Account{}, fmt.Errorf("orange has no account (orange account add <handle>): %w", domain.ErrNotFound)
	}
	if err := s.accts.Handle(domain.SetAccountField{ID: a.ID, Key: key, Value: value}); err != nil {
		return Account{}, clean(err)
	}
	s.applyAllRepoGit()
	a, _ = s.idx.account()
	return a, nil
}

// Account returns the account orange acts as, if it has one.
func (s *Service) Account() (Account, bool) { return s.idx.account() }

// applyAllRepoGit applies the account to every repo's clone.
func (s *Service) applyAllRepoGit() {
	for _, r := range s.idx.repoList() {
		if err := s.applyRepoGit(r); err != nil {
			log.Printf("%s: setting up the clone's git config: %v", r.Name, err)
		}
	}
}

// applyRepoGit makes the repo's clone (and so all its worktrees) act as
// orange's account: every fetch and push offers only the account's key,
// and commits are authored as it. With no account, git uses its defaults.
func (s *Service) applyRepoGit(r Repo) error {
	if _, err := os.Stat(r.Dir); err != nil {
		return err
	}
	a, ok := s.idx.account()
	if !ok {
		for _, key := range []string{"core.sshCommand", "user.name", "user.email"} {
			if err := gitutil.UnsetConfig(r.Dir, key); err != nil {
				return err
			}
		}
		return nil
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
	Repo  string `json:"repo"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"` // the remote's refusal
}

// CheckPush checks, with a dry-run push from each repo's clone (so as
// orange's account), whether the remote would accept orange's pushes: for
// repo, or every repo if it's "". Nothing is pushed.
func (s *Service) CheckPush(repo string) ([]PushCheck, error) {
	repos := s.idx.repoList()
	if repo != "" {
		r, err := s.idx.repo(repo)
		if err != nil {
			return nil, err
		}
		repos = []Repo{r}
	}
	out := []PushCheck{}
	for _, r := range repos {
		c := PushCheck{Repo: r.Name, OK: true}
		if err := gitutil.PushCheck(r.Dir); err != nil {
			c.OK, c.Error = false, err.Error()
		}
		out = append(out, c)
	}
	return out, nil
}
