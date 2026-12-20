package service

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"orange/internal/domain"
	"orange/internal/remote"
)

var (
	me     = domain.Actor{Kind: domain.KindHuman, ID: "rcy", Source: "test"}
	engine = domain.Actor{Kind: domain.KindEngine, Source: "test"}
	tr     = remote.Remote{Name: "rcy.sh/test", Forge: remote.Tangled, URL: "git@tangled.org:rcy.sh/test"}
)

func open(t *testing.T, home string) *Service {
	t.Helper()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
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
	if _, err := s.RegisterRepo(tr, "main", "go test ./..."); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterRepo(tr, "main", ""); !errors.Is(err, domain.ErrExists) {
		t.Errorf("register twice: %v, want ErrExists", err)
	}
	if _, err := s.RegisterRepo(remote.Remote{Name: "app", Forge: remote.Git, URL: "file:///app"}, "trunk", ""); err != nil {
		t.Fatal(err)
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

func TestItems(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	if _, err := s.CreateItem("rcy.sh/test", "x", "", me); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("item in unknown repo: %v, want ErrNotFound", err)
	}
	s.RegisterRepo(tr, "main", "")
	s.RegisterRepo(remote.Remote{Name: "app", Forge: remote.Git, URL: "file:///app"}, "main", "")

	a, err := s.CreateItem("rcy.sh/test", "  Add dark mode!  ", "Use CSS vars.", me)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.CreateItem("rcy.sh/test", "Second", "", me)
	c, _ := s.CreateItem("app", "Other repo", "", me)
	if a.Number != 1 || b.Number != 2 || c.Number != 1 {
		t.Errorf("numbers %d %d %d, want 1 2 1 (per repo)", a.Number, b.Number, c.Number)
	}
	if a.Slug != "add-dark-mode" || a.Title != "Add dark mode!" || a.State != "draft" || !a.Waiting {
		t.Errorf("item = %+v", a)
	}
	if !reflect.DeepEqual(a.Events, []string{"start"}) {
		t.Errorf("events = %v", a.Events)
	}

	it, err := s.Fire("rcy.sh/test", 1, "start", me, "draft", &domain.Section{Kind: "note", Body: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if it.State != "plan" || it.Waiting || len(it.History) != 1 || len(it.Sections) != 1 {
		t.Errorf("after start: %+v", it)
	}
	if _, err := s.Fire("rcy.sh/test", 1, "start", me, "", nil); !errors.Is(err, domain.ErrNotAllowed) {
		t.Errorf("human claims: %v, want ErrNotAllowed", err)
	} else if strings.Contains(err.Error(), "HandleCommand") {
		t.Errorf("error still wrapped by evoke: %v", err)
	}
	if _, err := s.Fire("rcy.sh/test", 1, "approve", me, "", nil); err == nil || !strings.Contains(err.Error(), "(valid: start)") {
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

// TestReplay closes and reopens the home: the views rebuilt from the store
// match, numbering continues, and items are rendered again.
func TestReplay(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	s.RegisterRepo(tr, "main", "")
	s.CreateItem("rcy.sh/test", "One", "body", me)
	s.Fire("rcy.sh/test", 1, "start", me, "", nil)
	s.Fire("rcy.sh/test", 1, "start", engine, "plan", nil)
	s.AppendSection("rcy.sh/test", 1, domain.Section{Kind: "plan", Body: "do it"}, engine)
	before, _ := s.Item("rcy.sh/test", 1)
	s.Close()

	os.RemoveAll(before.Path) // a lost rendering is rebuilt
	s = open(t, home)
	defer s.Close()
	after, err := s.Item("rcy.sh/test", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("after replay:\n%+v\nwant\n%+v", after, before)
	}
	if _, err := os.Stat(after.Path); err != nil {
		t.Errorf("not rendered after replay: %v", err)
	}
	if it, _ := s.CreateItem("rcy.sh/test", "Two", "", me); it.Number != 2 {
		t.Errorf("number after replay = %d, want 2", it.Number)
	}
}

func TestRender(t *testing.T) {
	s := open(t, t.TempDir())
	defer s.Close()
	s.RegisterRepo(tr, "main", "")
	s.CreateItem("rcy.sh/test", "Dark mode", "Add a toggle.", me)
	it, err := s.Fire("rcy.sh/test", 1, "start", me, "", &domain.Section{Kind: "feedback", Body: "Keep it small."})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(it.Path, "/items/rcy.sh/test/1-dark-mode.md") {
		t.Errorf("path = %s", it.Path)
	}
	data, err := os.ReadFile(it.Path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{
		"repo: rcy.sh/test\nnumber: 1\nstate: plan\n",
		"# Dark mode\n\nAdd a toggle.\n",
		"## Feedback (", "rcy via test)\n\nKeep it small.\n",
		"draft --start--> plan (rcy via test)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered item lacks %q:\n%s", want, got)
		}
	}
	if fi, _ := os.Stat(it.Path); fi.Mode().Perm() != 0o444 {
		t.Errorf("mode %v, want read-only", fi.Mode().Perm())
	}
	if _, err := s.Fire("rcy.sh/test", 1, "start", engine, "", nil); err != nil {
		t.Fatal(err) // re-rendering over a read-only file works
	}
	data, _ = os.ReadFile(it.Path)
	if !strings.Contains(string(data), "plan --start--> planning (engine via test)") {
		t.Errorf("not re-rendered:\n%s", data)
	}
}
