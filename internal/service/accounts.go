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
// half, and applies it to every repo's clone. Publish the public key on the
// account (on Tangled: its Settings → Keys) so the forge accepts orange's
// pushes as that account. An instance has one account; the private key
// stays on disk, never in the log.
func (s *Service) AddAccount(handle, forge string) (Account, error) {
	handle = strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if handle == "" || strings.ContainsAny(handle, "/ \t") {
		return Account{}, fmt.Errorf("%q is not an account handle: %w", handle, domain.ErrInvalid)
	}
	if forge == "" {
		forge = remote.Tangled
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
		Fingerprint: fingerprint[1], KeyFile: key}
	if err := s.accts.Handle(cmd); err != nil {
		os.RemoveAll(dir) // the key just made; nothing uses it yet
		return Account{}, clean(err)
	}
	log.Printf("orange acts as %s on %s: key %s at %s", handle, forge, fingerprint[1], key)
	s.applyAllRepoGit()
	a, _ := s.idx.account()
	return a, nil
}

// ErrNoAccount means orange has no account to connect to remotes as; it
// never uses your own credentials instead.
var ErrNoAccount = domain.Mark(errors.New("orange has no account, and never connects to remotes with your own credentials; give it one: orange account add <handle>"), domain.ErrInvalid)

// RemoveAccount stops orange acting as its account: it records the
// removal, deletes the key orange made for it (unpublish it from the
// forge account too), and leaves every clone unable to connect until
// another account is added. It returns the account that was removed.
func (s *Service) RemoveAccount() (Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.idx.account()
	if !ok {
		return Account{}, fmt.Errorf("orange has no account: %w", domain.ErrNotFound)
	}
	if err := s.accts.Handle(domain.RemoveAccount{ID: a.ID}); err != nil {
		return Account{}, clean(err)
	}
	s.ForgetTangled()
	for _, f := range []string{a.KeyFile, a.KeyFile + ".pub", passwordFile(a)} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("removing %s: %v", f, err)
		}
	}
	os.Remove(filepath.Dir(a.KeyFile)) // only if empty
	log.Printf("orange no longer acts as %s; deleted its key %s", a.Handle, a.Fingerprint)
	s.applyAllRepoGit()
	return a, nil
}

// Account returns the account orange acts as, if it has one.
func (s *Service) Account() (Account, bool) {
	a, ok := s.idx.account()
	if ok {
		_, err := os.Stat(passwordFile(a))
		a.SignedIn = err == nil
	}
	return a, ok
}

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
// and no credential helper is asked. Git needs an author for every commit
// and would otherwise take yours (your global user.name and user.email),
// so commits are authored as the handle; who pushed is what the key says.
// With no account the clone can't connect at all (gitutil.NoSSH): orange
// never falls back to your credentials.
func (s *Service) applyRepoGit(r Repo) error {
	if _, err := os.Stat(r.Dir); err != nil {
		return err
	}
	if err := gitutil.SetConfig(r.Dir, "credential.helper", ""); err != nil {
		return err
	}
	a, ok := s.idx.account()
	if !ok {
		for _, key := range []string{"user.name", "user.email"} {
			if err := gitutil.UnsetConfig(r.Dir, key); err != nil {
				return err
			}
		}
		return gitutil.SetConfig(r.Dir, "core.sshCommand", gitutil.NoSSH)
	}
	for key, value := range map[string]string{
		"core.sshCommand": gitutil.SSHCommand(a.KeyFile),
		"user.name":       a.Handle,
		"user.email":      a.Handle,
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
	if _, ok := s.idx.account(); !ok {
		return nil, ErrNoAccount
	}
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
