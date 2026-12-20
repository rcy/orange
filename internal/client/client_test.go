package client

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"orange/internal/api"
	"orange/internal/domain"
	"orange/internal/service"
)

var me = domain.Actor{Kind: domain.KindHuman, ID: "rcy", Source: "test"}

// home is a short temp dir: unix socket paths are limited to ~100 bytes,
// which t.TempDir() can exceed.
func home(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "orange")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// serve runs a service on dir until the test ends.
func serve(t *testing.T, dir string) {
	t.Helper()
	svc, err := service.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- api.Serve(ctx, svc) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
		svc.Close()
	})
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(dir, api.SocketName)); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("socket never appeared")
}

// bareRemote makes a bare repo with one commit on main and returns its
// file:// URL; the repo it registers is named "remote".
func bareRemote(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src, bare := filepath.Join(dir, "src"), filepath.Join(dir, "remote.git")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first"},
		{"clone", "-q", "--bare", src, bare},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return "file://" + bare
}

func status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func TestNotRunning(t *testing.T) {
	if _, err := New(home(t)).Repos(); !errors.Is(err, ErrNotRunning) {
		t.Errorf("no service: %v, want ErrNotRunning", err)
	}
}

func TestAPI(t *testing.T) {
	dir := home(t)
	serve(t, dir)
	c := New(dir)

	url := bareRemote(t)
	res, err := c.RegisterRepo(api.RegisterRepoRequest{Remote: url, Test: "go test ./..."})
	if err != nil {
		t.Fatal(err)
	}
	if res.Repo.Name != "remote" || res.Repo.URL != url || res.Clone.Base != "main" || res.Clone.Dir != res.Repo.Dir {
		t.Errorf("registered %+v", res)
	}
	if _, err := c.RegisterRepo(api.RegisterRepoRequest{Remote: url}); status(err) != http.StatusConflict {
		t.Errorf("register twice: %v, want 409", err)
	}
	if _, err := c.RegisterRepo(api.RegisterRepoRequest{Remote: "nope"}); status(err) != http.StatusBadRequest {
		t.Errorf("bad remote: %v, want 400", err)
	}
	missing := "file://" + filepath.Join(dir, "missing.git")
	if _, err := c.RegisterRepo(api.RegisterRepoRequest{Remote: missing}); status(err) != http.StatusBadRequest {
		t.Errorf("unreachable remote: %v, want 400", err)
	}

	it, err := c.CreateItem("remote", "Dark mode", "Add a toggle.", me)
	if err != nil {
		t.Fatal(err)
	}
	if it.Number != 1 || it.State != "draft" {
		t.Errorf("item = %+v", it)
	}
	if _, err := c.CreateItem("nope/x", "T", "", me); status(err) != http.StatusNotFound {
		t.Errorf("item in unknown repo: %v, want 404", err)
	}

	it, err = c.Fire(api.FireRequest{Repo: "remote", Number: 1, Event: "start", Actor: &me,
		Note: &domain.Section{Kind: "note", Body: "go"}})
	if err != nil || it.State != "plan" || len(it.Sections) != 1 {
		t.Fatalf("start: %+v, %v", it, err)
	}
	for _, tc := range []struct {
		req  api.FireRequest
		want int
	}{
		{api.FireRequest{Repo: "remote", Number: 1, Event: "approve", Actor: &me}, http.StatusUnprocessableEntity},
		{api.FireRequest{Repo: "remote", Number: 1, Event: "start", Actor: &me}, http.StatusForbidden},
		{api.FireRequest{Repo: "remote", Number: 1, Event: "start", ExpectState: "draft",
			Actor: &domain.Actor{Kind: domain.KindEngine}}, http.StatusConflict},
		{api.FireRequest{Repo: "remote", Number: 7, Event: "start", Actor: &me}, http.StatusNotFound},
	} {
		if _, err := c.Fire(tc.req); status(err) != tc.want {
			t.Errorf("%+v: %v, want %d", tc.req, err, tc.want)
		}
	}

	got, err := c.Item("remote", 1)
	if err != nil || got.State != "plan" || got.Path == "" {
		t.Errorf("Item = %+v, %v", got, err)
	}
	if items, err := c.Items(service.Filter{Repo: "remote", State: "plan"}); err != nil || len(items) != 1 {
		t.Errorf("Items = %d, %v", len(items), err)
	}
	if items, err := c.Items(service.Filter{Waiting: true}); err != nil || len(items) != 0 {
		t.Errorf("waiting = %d, %v; want none", len(items), err)
	}
}

func TestParseRef(t *testing.T) {
	for in, want := range map[string]struct {
		repo string
		n    int
	}{
		"rcy.sh/test/12": {"rcy.sh/test", 12},
		"rcy.sh/test#3":  {"rcy.sh/test", 3},
		"app/1":          {"app", 1},
	} {
		repo, n, err := api.ParseRef(in)
		if err != nil || repo != want.repo || n != want.n {
			t.Errorf("ParseRef(%q) = %q, %d, %v", in, repo, n, err)
		}
	}
	for _, in := range []string{"12", "app/x", "app/0", "/3"} {
		if _, _, err := api.ParseRef(in); err == nil {
			t.Errorf("ParseRef(%q): want an error", in)
		}
	}
}
