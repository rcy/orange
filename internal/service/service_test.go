package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"

	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/remote"
	"orange/internal/tangled"
)

var (
	me     = domain.Actor{Kind: domain.KindHuman, ID: "rcy", Source: "test"}
	engine = domain.Actor{Kind: domain.KindEngine, Source: "test"}
)

// bareRemote makes a bare repo with one commit on branch and returns its
// file:// URL.
func bareRemote(t *testing.T, branch string) string {
	t.Helper()
	dir := t.TempDir()
	src, bare := filepath.Join(dir, "src"), filepath.Join(dir, "remote.git")
	for _, args := range [][]string{
		{"init", "-q", "-b", branch, src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first commit"},
		{"clone", "-q", "--bare", src, bare},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return "file://" + bare
}

// tangled is a repo named like a Tangled one, served from a local remote.
func tangledRemote(t *testing.T) remote.Remote {
	return remote.Remote{Name: "rcy.sh/test", Forge: remote.Tangled, URL: bareRemote(t, "main")}
}

func addRepo(t *testing.T, s *Service, r remote.Remote) {
	t.Helper()
	if _, _, err := s.AddRepo(r, "", ""); err != nil {
		t.Fatal(err)
	}
}

// open opens home, giving the service an account if it has none: orange
// won't touch a remote without one.
func open(t *testing.T, home string) *Service {
	t.Helper()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Account(); !ok {
		if _, err := s.AddAccount("orange.test", ""); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestLock(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	if _, err := Open(home); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open: %v, want ErrLocked", err)
	}
	s.Close()
	open(t, home).Close() // released on Close
}

func TestRepos(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	tr := tangledRemote(t)
	repo, clone, err := s.AddRepo(tr, "", "go test ./...")
	if err != nil {
		t.Fatal(err)
	}
	if clone.Dir != s.RepoDir("rcy.sh/test") || repo.Dir != clone.Dir || clone.Base != "main" || clone.Subject != "first commit" || clone.Commit == "" {
		t.Errorf("clone = %+v, repo = %+v", clone, repo)
	}
	if _, err := os.Stat(filepath.Join(clone.Dir, ".git")); err != nil {
		t.Errorf("no clone at %s: %v", clone.Dir, err)
	}
	if _, _, err := s.AddRepo(tr, "", ""); !errors.Is(err, domain.ErrExists) {
		t.Errorf("add twice: %v, want ErrExists", err)
	}
	// The name check AddRepo makes before cloning is repeated under the
	// lock when recording, where a fresh ID wouldn't stop a duplicate.
	if _, err := s.registerRepo(uuid.New(), tr, "main", ""); !errors.Is(err, domain.ErrExists) {
		t.Errorf("register a taken name with a new ID: %v, want ErrExists", err)
	}

	app := remote.Remote{Name: "app", Forge: remote.Git, URL: bareRemote(t, "trunk")}
	if r, _, err := s.AddRepo(app, "", ""); err != nil || r.Base != "trunk" {
		t.Errorf("base from the remote = %q, %v; want trunk", r.Base, err)
	}
	r, err := s.SetRepoField("app", "test", "make test")
	if err != nil || r.Test != "make test" || r.Base != "trunk" {
		t.Errorf("SetRepoField = %+v, %v", r, err)
	}
	var names []string
	for _, r := range s.Repos() {
		names = append(names, r.Name)
	}
	if !reflect.DeepEqual(names, []string{"app", "rcy.sh/test"}) {
		t.Errorf("Repos = %v", names)
	}
	if _, err := s.Repo("nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("Repo(nope): %v, want ErrNotFound", err)
	}
}

// TestAddRepoFails: a failed clone registers nothing and leaves nothing
// behind, and a clone directory left over without a registration blocks
// adding the repo rather than being reused or removed.
func TestAddRepoFails(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	url := bareRemote(t, "main")
	bad := remote.Remote{Name: "app", Forge: remote.Git, URL: url}
	if _, _, err := s.AddRepo(bad, "no-such-branch", ""); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("clone of a missing branch: %v, want ErrInvalid", err)
	}
	if _, err := s.Repo("app"); err == nil {
		t.Error("registered despite the failed clone")
	}
	if left, _ := os.ReadDir(filepath.Join(s.Home(), "repos")); len(left) != 0 {
		t.Errorf("left behind in repos/: %v", left)
	}
	if _, _, err := s.AddRepo(remote.Remote{Name: "gone", Forge: remote.Git, URL: url + "-missing"}, "", ""); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("unreachable remote: %v, want ErrInvalid", err)
	}

	os.MkdirAll(s.RepoDir("app"), 0o755)
	if _, _, err := s.AddRepo(bad, "", ""); !errors.Is(err, domain.ErrExists) {
		t.Errorf("stale clone dir: %v, want ErrExists", err)
	}
}

func TestItems(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	if _, err := s.CreateItem("rcy.sh/test", "x", "", me); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("item in unknown repo: %v, want ErrNotFound", err)
	}
	addRepo(t, s, tangledRemote(t))
	addRepo(t, s, remote.Remote{Name: "app", Forge: remote.Git, URL: bareRemote(t, "main")})

	a, err := s.CreateItem("rcy.sh/test", "  Add dark mode!  ", "Use CSS vars.", me)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.CreateItem("rcy.sh/test", "Second", "", me)
	c, _ := s.CreateItem("app", "Other repo", "", me)
	if a.Number != 1 || b.Number != 2 || c.Number != 1 {
		t.Errorf("numbers %d %d %d, want 1 2 1 (per repo)", a.Number, b.Number, c.Number)
	}
	repo, _ := s.Repo("rcy.sh/test")
	if a.RepoID != repo.ID || a.Repo != "rcy.sh/test" || a.ID == b.ID {
		t.Errorf("item %s in repo %s (%s), want repo %s", a.ID, a.RepoID, a.Repo, repo.ID)
	}
	if a.Slug != "add-dark-mode" || a.Title != "Add dark mode!" || a.State != "draft" || !a.Waiting || a.Owner != domain.KindHuman {
		t.Errorf("item = %+v", a)
	}
	if !reflect.DeepEqual(a.Signals, []string{"start", "abandon"}) {
		t.Errorf("signals = %v", a.Signals)
	}

	it, err := s.Fire("rcy.sh/test", 1, "start", me, "draft", &domain.Section{Kind: "note", Body: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if it.State != "plan" || it.Waiting || it.Owner != domain.KindEngine || len(it.History) != 1 || len(it.Sections) != 1 {
		t.Errorf("after start: %+v", it)
	}
	if _, err := s.Fire("rcy.sh/test", 1, "start", me, "", nil); !errors.Is(err, domain.ErrNotAllowed) {
		t.Errorf("human claims: %v, want ErrNotAllowed", err)
	} else if strings.Contains(err.Error(), "HandleCommand") {
		t.Errorf("error still wrapped by evoke: %v", err)
	}
	if _, err := s.Fire("rcy.sh/test", 1, "approve", me, "", nil); err == nil || !strings.Contains(err.Error(), "(valid signals: start, abandon)") {
		t.Errorf("bad event error = %v, want the valid events listed", err)
	}
	if _, err := s.Fire("rcy.sh/test", 9, "start", me, "", nil); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing item: %v, want ErrNotFound", err)
	}
	if _, err := s.SetItemField("rcy.sh/test", 2, "test", "make", me); err != nil {
		t.Error(err)
	}

	if got := s.Items(Filter{Repo: "rcy.sh/test"}); len(got) != 2 || got[0].Number != 1 {
		t.Errorf("repo filter: %d items", len(got))
	}
	if got := s.Items(Filter{State: "draft"}); len(got) != 2 {
		t.Errorf("draft filter: %d items, want 2", len(got))
	}
	if got := s.Items(Filter{Waiting: true}); len(got) != 2 {
		t.Errorf("waiting filter: %d items, want the 2 drafts", len(got))
	}
}

// TestReplay closes and reopens the home: the index rebuilt from the
// store matches, and numbering continues.
func TestReplay(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	addRepo(t, s, tangledRemote(t))
	s.CreateItem("rcy.sh/test", "One", "body", me)
	s.Fire("rcy.sh/test", 1, "start", me, "", nil)
	s.Fire("rcy.sh/test", 1, "start", engine, "plan", nil)
	s.AppendSection("rcy.sh/test", 1, domain.Section{Kind: "plan", Body: "do it"}, engine)
	before, _ := s.Item("rcy.sh/test", 1)
	s.Close()

	s = open(t, home)
	defer s.Close()
	after, err := s.Item("rcy.sh/test", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("after replay:\n%+v\nwant\n%+v", after, before)
	}
	if it, _ := s.CreateItem("rcy.sh/test", "Two", "", me); it.Number != 2 {
		t.Errorf("number after replay = %d, want 2", it.Number)
	}
	if _, err := os.Stat(filepath.Join(home, "items")); err == nil {
		t.Error("items/ exists; items are rendered on demand, not kept on disk")
	}
}

func TestMarkdown(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	addRepo(t, s, tangledRemote(t))
	s.CreateItem("rcy.sh/test", "Dark mode", "Add a toggle.", me)
	s.Fire("rcy.sh/test", 1, "start", me, "", &domain.Section{Kind: "feedback", Body: "Keep it small."})
	it, err := s.Fire("rcy.sh/test", 1, "start", engine, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := Markdown(it)
	for _, want := range []string{
		"repo: rcy.sh/test\nnumber: 1\nstate: planning\nowner: engine\n",
		"# Dark mode\n\nAdd a toggle.\n",
		"## Feedback (", "rcy via test)\n\nKeep it small.\n",
		"draft --start--> plan (rcy via test)",
		"plan --start--> planning (engine via test)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markdown lacks %q:\n%s", want, got)
		}
	}
}

func TestRuns(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	addRepo(t, s, tangledRemote(t))
	it, _ := s.CreateItem("rcy.sh/test", "Run me", "body", me)

	if _, err := s.StartRun(it.ID, "plan", "p", "in", nil, "", me); !errors.Is(err, domain.ErrNotAllowed) {
		t.Errorf("a human starts a run: %v, want ErrNotAllowed", err)
	}
	if _, err := s.StartRun(uuid.New(), "plan", "p", "in", nil, "", engine); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("run on a missing item: %v, want ErrNotFound", err)
	}
	id, err := s.StartRun(it.ID, "plan", "Plan it.", Markdown(it), []string{"Read"}, "", engine)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []string{`{"type":"system","subtype":"init"}`, `{"type":"assistant","n":1}`, `{"type":"result","total_cost_usd":0.5}`}
	for _, m := range msgs {
		if err := s.AppendRunOutput(id, json.RawMessage(m)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendRunOutput(id, json.RawMessage(`{"broken`)); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("bad JSON: %v, want ErrInvalid", err)
	}
	r, _ := s.FindRun(id.String()[:8])
	if r.ID != id || !r.Running || r.Messages != 3 {
		t.Errorf("running run = %+v", r)
	}
	if err := s.FinishRun(id, "done", "a plan", 0.5, 3*time.Second, "", engine); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendRunOutput(id, json.RawMessage(`{}`)); !errors.Is(err, domain.ErrConflict) {
		t.Errorf("output after finish: %v, want ErrConflict", err)
	}

	tr, err := s.Transcript(id)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Started.Prompt != "Plan it." || !strings.Contains(tr.Started.Input, "# Run me") || tr.Finished == nil || tr.Finished.CostUSD != 0.5 {
		t.Errorf("transcript = %+v", tr)
	}
	for i, m := range tr.Messages {
		if string(m.Message) != msgs[i] {
			t.Errorf("message %d = %s, want %s", i, m.Message, msgs[i])
		}
	}

	it, _ = s.Item("rcy.sh/test", 1)
	if len(it.Runs) != 1 || it.Runs[0].Outcome != "done" || it.Runs[0].Running {
		t.Errorf("item runs = %+v", it.Runs)
	}
	if _, err := s.RecordPush(it.ID, "orange/1-run-me", "aaaaaaaa", "bbbbbbbb", "git@x:y", engine); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRepoPrompt("rcy.sh/test", "plan", "Plan carefully."); err != nil {
		t.Fatal(err)
	}
	md := Markdown(mustItem(t, s, 1))
	for _, want := range []string{"## Branch", "`orange/1-run-me`", "## Runs", id.String()[:8] + " plan (done, $0.50, 3s)"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}

	// Replay rebuilds runs, the branch and prompts; output isn't held.
	before := mustItem(t, s, 1)
	s.Close()
	s = open(t, home)
	defer s.Close()
	after := mustItem(t, s, 1)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("after replay:\n%+v\nwant\n%+v", after, before)
	}
	if repo, _ := s.Repo("rcy.sh/test"); repo.Prompts["plan"] != "Plan carefully." {
		t.Errorf("prompts after replay = %v", repo.Prompts)
	}
	if _, err := s.SetRepoPrompt("rcy.sh/test", "plan", ""); err != nil {
		t.Fatal(err)
	}
	if repo, _ := s.Repo("rcy.sh/test"); len(repo.Prompts) != 0 {
		t.Errorf("reset prompt still there: %v", repo.Prompts)
	}
}

func mustItem(t *testing.T, s *Service, n int) Item {
	t.Helper()
	it, err := s.Item("rcy.sh/test", n)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func gitConfig(t *testing.T, dir, key string) string {
	t.Helper()
	out, _ := exec.Command("git", "-C", dir, "config", "--local", "--get", key).Output()
	return strings.TrimSpace(string(out))
}

func TestAccount(t *testing.T) {
	home := t.TempDir()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Account(); ok {
		t.Fatal("a new instance has an account")
	}
	// Without an account orange touches no remote, so it can't add repos.
	app := remote.Remote{Name: "app", Forge: remote.Git, URL: bareRemote(t, "main")}
	if _, _, err := s.AddRepo(app, "", ""); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("add a repo with no account: %v, want ErrNoAccount", err)
	}
	if _, err := s.CheckPush(""); !errors.Is(err, ErrNoAccount) {
		t.Errorf("push check with no account: %v, want ErrNoAccount", err)
	}

	a, err := s.AddAccount("@orange.rcy.sh", "")
	if err != nil {
		t.Fatal(err)
	}
	before, clone, err := s.AddRepo(app, "", "")
	if err != nil || clone.Account != "orange.rcy.sh" {
		t.Fatalf("add a repo: %+v, %v", clone, err)
	}
	if a.Handle != "orange.rcy.sh" || a.Forge != remote.Tangled ||
		!strings.HasPrefix(a.PublicKey, "ssh-ed25519 ") || !strings.HasPrefix(a.Fingerprint, "SHA256:") {
		t.Errorf("account = %+v", a)
	}
	if fi, err := os.Stat(a.KeyFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("private key: %v, %v", fi, err)
	}
	if fi, _ := os.Stat(filepath.Dir(a.KeyFile)); fi.Mode().Perm() != 0o700 {
		t.Errorf("key dir mode %v", fi.Mode().Perm())
	}
	if _, err := s.AddAccount("other.rcy.sh", ""); !errors.Is(err, domain.ErrExists) {
		t.Errorf("a second account: %v, want ErrExists", err)
	}
	// The private key is never in the log.
	priv, _ := os.ReadFile(a.KeyFile)
	db, _ := os.ReadFile(filepath.Join(home, "orange.db"))
	wal, _ := os.ReadFile(filepath.Join(home, "orange.db-wal"))
	body := strings.Join(strings.Split(string(priv), "\n")[1:3], "\n")
	if strings.Contains(string(db)+string(wal), body) {
		t.Error("the private key is in the store")
	}

	// Every repo acts as the account: only its key is offered, no
	// credential helper is asked, and commits are by it.
	r, clone, err := s.AddRepo(tangledRemote(t), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if clone.Account != "orange.rcy.sh" || clone.PushError != "" {
		t.Errorf("clone = %+v", clone)
	}
	for _, dir := range []string{before.Dir, r.Dir} {
		ssh := gitConfig(t, dir, "core.sshCommand")
		if !strings.Contains(ssh, a.KeyFile) || !strings.Contains(ssh, "IdentitiesOnly=yes") || !strings.Contains(ssh, "IdentityAgent=none") {
			t.Errorf("%s: core.sshCommand = %q", dir, ssh)
		}
		// Commits by the handle, never by whoever runs orange.
		if gitConfig(t, dir, "user.name") != "orange.rcy.sh" || gitConfig(t, dir, "user.email") != "orange.rcy.sh" {
			t.Errorf("%s: commit identity not set", dir)
		}
		if out, err := exec.Command("git", "-C", dir, "config", "--local", "--get-all", "credential.helper").Output(); err != nil || strings.TrimSpace(string(out)) != "" {
			t.Errorf("%s: credential.helper = %q, %v; want it set empty", dir, out, err)
		}
	}
	if checks, err := s.CheckPush(""); err != nil || len(checks) != 2 || !checks[0].OK || !checks[1].OK {
		t.Errorf("push checks = %+v, %v", checks, err)
	}
	if checks, err := s.CheckPush("app"); err != nil || len(checks) != 1 {
		t.Errorf("push check for app = %+v, %v", checks, err)
	}

	// Reopening re-applies config edited by hand.
	exec.Command("git", "-C", r.Dir, "config", "--unset", "core.sshCommand").Run()
	s.Close()
	s = open(t, home)
	defer s.Close()
	if gitConfig(t, r.Dir, "core.sshCommand") == "" {
		t.Error("config not re-applied on Open")
	}
	if got, ok := s.Account(); !ok || got.Handle != "orange.rcy.sh" {
		t.Errorf("account after replay = %+v, %v", got, ok)
	}

	// Removing it deletes the key, puts the clones back on git's defaults,
	// and lets another be added, under the same handle or not.
	removed, err := s.RemoveAccount()
	if err != nil || removed.Handle != "orange.rcy.sh" {
		t.Fatalf("remove = %+v, %v", removed, err)
	}
	if _, ok := s.Account(); ok {
		t.Error("still has an account")
	}
	if _, err := os.Stat(a.KeyFile); !os.IsNotExist(err) {
		t.Errorf("key still there: %v", err)
	}
	if gitConfig(t, r.Dir, "core.sshCommand") != gitutil.NoSSH || gitConfig(t, r.Dir, "user.name") != "" {
		t.Errorf("after removal the clone can still connect: core.sshCommand = %q", gitConfig(t, r.Dir, "core.sshCommand"))
	}
	// (The test remotes are file://, which don't use ssh; point the clone
	// at an ssh remote to see the refusal.)
	exec.Command("git", "-C", r.Dir, "remote", "set-url", "origin", "git@example.invalid:me/test").Run()
	if err := gitutil.Fetch(r.Dir); err == nil || !strings.Contains(err.Error(), "has no account") {
		t.Errorf("fetch with no account: %v, want a refusal", err)
	}
	if _, err := s.RemoveAccount(); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("remove twice: %v, want ErrNotFound", err)
	}
	if _, err := s.AddAccount("orange.rcy.sh", ""); err != nil {
		t.Errorf("re-add after remove: %v", err)
	}
	s.Close()
	s = open(t, home)
	if got, ok := s.Account(); !ok || got.Handle != "orange.rcy.sh" {
		t.Errorf("after replay = %+v, %v", got, ok)
	}
}

// fakeLogin signs in as any handle with password "right", as did:plc:bot.
func fakeLogin(logins *int) func(ctx context.Context, handle, password string) (*tangled.Client, error) {
	return func(ctx context.Context, handle, password string) (*tangled.Client, error) {
		*logins++
		if password != "right" {
			return nil, errors.New("AuthenticationRequired: Invalid identifier or password")
		}
		c := tangled.New("http://bobbin.invalid")
		c.DID, c.PDS = "did:plc:bot", "https://pds.example"
		return c, nil
	}
}

func TestAccountLogin(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	logins := 0
	s.tg.login = fakeLogin(&logins)
	if _, err := s.Tangled(context.Background()); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("Tangled before login: %v, want ErrNotSignedIn", err)
	}
	if a, _ := s.Account(); a.SignedIn || a.DID != "" {
		t.Errorf("signed in already: %+v", a)
	}
	if _, err := s.AccountLogin(context.Background(), "wrong"); !errors.Is(err, domain.ErrInvalid) {
		t.Errorf("wrong password: %v, want ErrInvalid", err)
	}
	a, err := s.AccountLogin(context.Background(), " right\n")
	if err != nil {
		t.Fatal(err)
	}
	if !a.SignedIn || a.DID != "did:plc:bot" || a.PDS != "https://pds.example" {
		t.Errorf("after login: %+v", a)
	}
	pw := passwordFile(a)
	if fi, err := os.Stat(pw); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("password file: %v, %v", fi, err)
	}
	db, _ := os.ReadFile(filepath.Join(home, "orange.db"))
	wal, _ := os.ReadFile(filepath.Join(home, "orange.db-wal"))
	if strings.Contains(string(db)+string(wal), "right") {
		t.Error("the app password is in the store")
	}
	// The session is reused, and made again from the kept password after
	// a restart.
	c1, _ := s.Tangled(context.Background())
	c2, _ := s.Tangled(context.Background())
	if c1 != c2 || logins != 2 {
		t.Errorf("session not reused: %d logins", logins)
	}
	s.Close()
	s = open(t, home)
	s.tg.login = fakeLogin(&logins)
	if a, _ := s.Account(); !a.SignedIn || a.DID != "did:plc:bot" {
		t.Errorf("after replay: %+v", a)
	}
	if c, err := s.Tangled(context.Background()); err != nil || c.DID != "did:plc:bot" || logins != 3 {
		t.Errorf("sign-in from the kept password: %v, %d logins", err, logins)
	}
	// Removing the account removes the password and the session.
	if _, err := s.RemoveAccount(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pw); !os.IsNotExist(err) {
		t.Errorf("password still there: %v", err)
	}
	if _, err := s.Tangled(context.Background()); !errors.Is(err, ErrNoAccount) {
		t.Errorf("Tangled after removal: %v, want ErrNoAccount", err)
	}
	s.Close()
}

// TestRefs: items and comments from Tangled are taken in once, across a
// restart too.
func TestRefs(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	addRepo(t, s, tangledRemote(t))
	issue := "at://did:plc:repo/org.tangled.track.ticket/9"
	it, err := s.CreateItemAs("rcy.sh/test", "From an issue", "body", me, ItemOrigin{Number: 9, Ref: issue})
	if err != nil {
		t.Fatal(err)
	}
	if it.Number != 9 || it.Link == nil || it.Link.Ref != issue || it.Link.URL != "https://tangled.org/rcy.sh/test/issues/9" {
		t.Errorf("item = %+v, link %+v", it, it.Link)
	}
	if _, err := s.CreateItemAs("rcy.sh/test", "Again", "", me, ItemOrigin{Number: 10, Ref: issue}); !errors.Is(err, domain.ErrExists) {
		t.Errorf("same issue twice: %v, want ErrExists", err)
	}
	if _, err := s.CreateItemAs("rcy.sh/test", "Taken", "", me, ItemOrigin{Number: 9, Ref: issue + "x"}); !errors.Is(err, domain.ErrExists) {
		t.Errorf("number taken: %v, want ErrExists", err)
	}
	if n, _ := s.CreateItem("rcy.sh/test", "Plain", "", me); n.Number != 10 {
		t.Errorf("next number after 9 = %d", n.Number)
	}
	if got, ok := s.ItemByRef(issue); !ok || got.Number != 9 {
		t.Errorf("ItemByRef = %+v, %v", got, ok)
	}

	c1, c2 := "at://did:plc:repo/org.tangled.feed.comment/1", "at://did:plc:repo/org.tangled.feed.comment/2"
	if _, err := s.AppendSectionRef("rcy.sh/test", 9, domain.Section{Kind: "comment", Body: "hi"}, me, c1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FireRef("rcy.sh/test", 9, "start", me, "", nil, c2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FireRef("rcy.sh/test", 9, "abandon", me, "", nil, c2); !errors.Is(err, domain.ErrExists) {
		t.Errorf("same /fire twice: %v, want ErrExists", err)
	}
	if !s.HasRef(it.ID, c1) || !s.HasRef(it.ID, c2) || s.HasRef(it.ID, "at://other") {
		t.Error("HasRef wrong")
	}
	s.Close()
	s = open(t, home)
	defer s.Close()
	if !s.HasRef(it.ID, c1) || !s.HasRef(it.ID, c2) {
		t.Error("refs forgotten after a restart")
	}
	if _, err := s.AppendSectionRef("rcy.sh/test", 9, domain.Section{Kind: "comment", Body: "hi"}, me, c1); !errors.Is(err, domain.ErrExists) {
		t.Errorf("a comment taken in again after a restart: %v, want ErrExists", err)
	}
	if _, err := s.MarkHandled("rcy.sh/test", 9, "at://did:plc:repo/org.tangled.feed.comment/3", me); err != nil || !s.HasRef(it.ID, "at://did:plc:repo/org.tangled.feed.comment/3") {
		t.Errorf("MarkHandled: %v", err)
	}
}

// fakeTangled is a stand-in Tangled for NewItem: it opens issues (or, if
// timeout, opens them but answers 504) and lists them.
func fakeTangled(t *testing.T, timeout bool) (*tangled.Client, *[]map[string]any) {
	var mu sync.Mutex
	issues := &[]map[string]any{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, "/xrpc/") {
		case "org.tangled.temp.repo.getRepoByName":
			json.NewEncoder(w).Encode(map[string]any{"uri": "at://did:plc:repo/sh.tangled.repo/self", "knot": srv.URL})
		case "com.atproto.server.getServiceAuth":
			json.NewEncoder(w).Encode(map[string]any{"token": "t"})
		case "com.atproto.repo.createRecord":
			if body["collection"] != tangled.NSIDTicket {
				json.NewEncoder(w).Encode(map[string]any{"uri": "at://did:plc:bot/att/1", "cid": "c"})
				return
			}
			rec := body["record"].(map[string]any)
			uri := "at://did:plc:repo/" + tangled.NSIDTicket + "/" + strconv.Itoa(12+len(*issues))
			*issues = append(*issues, map[string]any{"uri": uri, "cid": "c", "author": "did:plc:bot", "state": "open", "value": rec})
			if timeout {
				w.WriteHeader(http.StatusGatewayTimeout)
				json.NewEncoder(w).Encode(map[string]any{"error": "GatewayTimeout"})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"uri": uri, "cid": "c"})
		case "org.tangled.repo.listIssues":
			json.NewEncoder(w).Encode(map[string]any{"items": *issues})
		default:
			json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	t.Cleanup(srv.Close)
	c := tangled.New(srv.URL)
	c.Logf = t.Logf
	pds := atclient.NewAPIClient(srv.URL)
	did, _ := syntax.ParseDID("did:plc:bot")
	pds.AccountDID = &did
	c.UsePDS(pds)
	return c, issues
}

func TestNewItemOpensAnIssue(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		s := open(t, t.TempDir())
		r := remote.Remote{Name: "did:plc:owner/test", Forge: remote.Tangled, URL: bareRemote(t, "main")}
		addRepo(t, s, r)
		c, issues := fakeTangled(t, timeout)
		s.tg.client = c
		it, err := s.NewItem(context.Background(), r.Name, "Add a README", "Short.", me)
		if err != nil {
			t.Fatalf("timeout=%v: %v", timeout, err)
		}
		if len(*issues) != 1 {
			t.Fatalf("timeout=%v: %d issues opened", timeout, len(*issues))
		}
		rec := (*issues)[0]["value"].(map[string]any)
		if it.Number != 12 || it.Link == nil || it.Link.Ref != (*issues)[0]["uri"] ||
			!reflect.DeepEqual(rec["assignees"], []any{"did:plc:bot"}) || !strings.Contains(rec["body"].(map[string]any)["text"].(string), "Opened by orange for rcy") {
			t.Errorf("timeout=%v: item %+v, issue %v", timeout, it, rec)
		}
		s.Close()
	}
	// A plain git repo gets a plain item, and doesn't touch Tangled.
	s := open(t, t.TempDir())
	defer s.Close()
	addRepo(t, s, remote.Remote{Name: "app", Forge: remote.Git, URL: bareRemote(t, "main")})
	if it, err := s.NewItem(context.Background(), "app", "Plain", "", me); err != nil || it.Number != 1 || it.Link != nil {
		t.Errorf("plain item = %+v, %v", it, err)
	}
}

// TestAddEmptyRepo: an empty repo gets its first branch from orange; a
// missing one is explained (orange can't create it).
func TestAddEmptyRepo(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	dir := t.TempDir()
	bare := filepath.Join(dir, "new.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	c, _ := fakeTangled(t, false)
	s.tg.client = c
	r := remote.Remote{Name: "did:plc:owner/new", Forge: remote.Tangled, URL: "file://" + bare}
	repo, clone, err := s.AddRepo(r, "", "true")
	if err != nil {
		t.Fatal(err)
	}
	if !clone.Started || clone.Base != "main" || repo.Base != "main" || clone.Subject != "Start did:plc:owner/new" || clone.DefaultBranch != "set to main" {
		t.Errorf("clone = %+v", clone)
	}
	if got, _ := exec.Command("git", "--git-dir", bare, "log", "-1", "--format=%an %s", "main").Output(); strings.TrimSpace(string(got)) != "orange.test Start did:plc:owner/new" {
		t.Errorf("first commit on the remote = %q", got)
	}
	if clone.PushError != "" {
		t.Errorf("push check after starting it: %s", clone.PushError)
	}

	// Missing: explained, nothing registered.
	missing := remote.Remote{Name: "did:plc:owner/nope", Forge: remote.Tangled, URL: "file://" + filepath.Join(dir, "nope.git")}
	_, _, err = s.AddRepo(missing, "", "")
	if !errors.Is(err, domain.ErrInvalid) || !strings.Contains(err.Error(), "New repository, named nope") || !strings.Contains(err.Error(), "add orange.test as a collaborator") {
		t.Errorf("missing repo: %v", err)
	}
	if _, err := s.Repo("did:plc:owner/nope"); err == nil {
		t.Error("a missing repo was registered")
	}
}

// TestSplitItems: steps are items with a parent; the parent lists them in
// order, and each knows how many steps there are.
func TestSplitItems(t *testing.T) {
	s := open(t, t.TempDir())
	defer func() { s.Close() }() // the one reopened below
	addRepo(t, s, tangledRemote(t))
	p, err := s.CreateItem("rcy.sh/test", "big job", "do it all", me)
	if err != nil {
		t.Fatal(err)
	}
	steps := []domain.Step{{Title: "one", Request: "do one"}, {Title: "two", Request: "do two"}}
	if _, err := s.AppendSection("rcy.sh/test", p.Number, domain.Section{Kind: "split", Heading: "Split", Body: "in two", Steps: steps}, engine); err != nil {
		t.Fatal(err)
	}
	// Made out of order: the parent still lists them by step.
	two, err := s.CreateItemAs("rcy.sh/test", "two", "do two", engine, ItemOrigin{Parent: p.ID, Step: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateItemAs("rcy.sh/test", "one", "do one", engine, ItemOrigin{Parent: p.ID, Step: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateItemAs("rcy.sh/test", "two again", "x", engine, ItemOrigin{Parent: p.ID, Step: 2}); !errors.Is(err, domain.ErrExists) {
		t.Errorf("a second step 2: %v, want ErrExists", err)
	}
	p, _ = s.Item("rcy.sh/test", p.Number)
	if len(p.Children) != 2 || p.Children[0].Step != 1 || p.Children[1].Number != two.Number || p.Steps != 2 || p.Parent != nil {
		t.Errorf("parent = children %+v, steps %d, parent %+v", p.Children, p.Steps, p.Parent)
	}
	two, _ = s.Item("rcy.sh/test", two.Number)
	if two.Parent == nil || two.Parent.Number != p.Number || two.Step != 2 || two.Steps != 2 {
		t.Errorf("step = parent %+v, step %d of %d", two.Parent, two.Step, two.Steps)
	}
	if got := LatestSplit(p.Sections); len(got) != 2 || got[1].Request != "do two" {
		t.Errorf("LatestSplit = %+v", got)
	}

	// Replayed the same.
	home := s.Home()
	s.Close()
	s = open(t, home)
	p2, _ := s.Item("rcy.sh/test", p.Number)
	if len(p2.Children) != 2 || p2.Children[0].Step != 1 {
		t.Errorf("after replay: %+v", p2.Children)
	}
}

// TestNewStepOpensAnIssue: on Tangled a step is an issue orange opens,
// with a marker; one it opened before (a timeout, a restart) is found
// rather than opened again.
func TestNewStepOpensAnIssue(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		s := open(t, t.TempDir())
		r := remote.Remote{Name: "did:plc:owner/test", Forge: remote.Tangled, URL: bareRemote(t, "main")}
		addRepo(t, s, r)
		c, issues := fakeTangled(t, timeout)
		s.tg.client = c
		p, _ := s.CreateItem(r.Name, "Big job", "All of it.", me)
		steps := []domain.Step{{Title: "One", Request: "Do one."}, {Title: "Two", Request: "Do two."}}
		p, _ = s.AppendSection(r.Name, p.Number, domain.Section{Kind: "split", Body: "x", Steps: steps}, engine)
		one, err := s.NewStep(context.Background(), p, 1, engine)
		if err != nil {
			t.Fatalf("timeout=%v: %v", timeout, err)
		}
		text := (*issues)[0]["value"].(map[string]any)["body"].(map[string]any)["text"].(string)
		if len(*issues) != 1 || one.Number != 12 || one.Parent == nil || one.Step != 1 || one.Title != "One" ||
			!strings.Contains(text, StepMarker(p.ID, 1)) || strings.Contains(one.Body, "orange:step") || !strings.HasPrefix(one.Body, "Do one.") {
			t.Errorf("timeout=%v: %d issues; step %+v\n%s", timeout, len(*issues), one, text)
		}
		// Step 2's issue was opened, but orange stopped before recording it.
		*issues = append(*issues, map[string]any{"uri": "at://did:plc:repo/" + tangled.NSIDTicket + "/20", "cid": "c", "author": "did:plc:bot", "state": "open",
			"value": map[string]any{"title": map[string]any{"text": "Two"}, "body": map[string]any{"text": "Do two.\n\n" + StepMarker(p.ID, 2)}}})
		p, _ = s.Item(r.Name, p.Number)
		two, err := s.NewStep(context.Background(), p, 2, engine)
		if err != nil || two.Number != 20 || len(*issues) != 2 {
			t.Errorf("timeout=%v: step 2: %v, #%d, %d issues", timeout, err, two.Number, len(*issues))
		}
		s.Close()
	}
}

func TestStepMarker(t *testing.T) {
	id := uuid.New()
	p, k, rest, ok := ParseStepMarker("Do it.\n\n" + StepMarker(id, 3))
	if !ok || p != id || k != 3 || rest != "Do it." {
		t.Errorf("ParseStepMarker = %v %d %q %v", p, k, rest, ok)
	}
	if _, _, _, ok := ParseStepMarker("<!-- orange:section-1 -->"); ok {
		t.Error("a post marker read as a step marker")
	}
}
