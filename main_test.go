package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeItem(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "item.md")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRepoFor(t *testing.T) {
	repo := t.TempDir()
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Skip("git not available")
	}
	if got, err := repoFor(writeItem(t, "---\nrepo: "+repo+"\n---\n"), ""); err != nil || got != repo {
		t.Fatalf("repoFor = %q, %v; want %q", got, err, repo)
	}
	if _, err := repoFor(writeItem(t, "no frontmatter\n"), ""); err == nil {
		t.Fatal("missing repo: want error")
	}
	if got, err := repoFor(writeItem(t, "no frontmatter\n"), repo); err != nil || got != repo {
		t.Fatalf("repoFor with fallback = %q, %v; want %q", got, err, repo)
	}
	if _, err := repoFor(writeItem(t, "---\nrepo: "+t.TempDir()+"\n---\n"), ""); err == nil {
		t.Fatal("non-git dir: want error")
	}
}

func TestDefaultRepo(t *testing.T) {
	if got := newQueue("/x/proj/.orange").defaultRepo(); got != "/x/proj" {
		t.Errorf("defaultRepo = %q, want /x/proj", got)
	}
	if got := newQueue("/x/agents").defaultRepo(); got != "" {
		t.Errorf("defaultRepo = %q, want empty for a non-.orange queue", got)
	}
}

func TestFindQueue(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := findQueue(deep); ok {
		t.Fatal("found a queue before one exists")
	}
	want := filepath.Join(root, "a", ".orange")
	if err := os.Mkdir(want, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := findQueue(deep); !ok || got != want {
		t.Fatalf("findQueue = %q, %v; want %q", got, ok, want)
	}
}

func TestInitQueueOutsideGit(t *testing.T) {
	dir := t.TempDir()
	if _, err := initQueue(dir); err == nil {
		t.Fatal("init outside a git repo: want error")
	}
	if _, err := os.Stat(filepath.Join(dir, ".orange")); !os.IsNotExist(err) {
		t.Fatalf(".orange created outside a git repo (stat err %v)", err)
	}
}

func TestInitQueue(t *testing.T) {
	repo := t.TempDir()
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Skip("git not available")
	}
	dir, err := initQueue(repo)
	if err != nil {
		t.Fatal(err)
	}
	q := newQueue(dir)
	for _, d := range []string{q.completed, q.logDir, filepath.Dir(q.planPromptFile)} {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Errorf("missing folder %s", d)
		}
	}
	if q.hasLegacyFolders() {
		t.Errorf("init created old state folders")
	}
	if out, err := exec.Command("git", "-C", repo, "status", "--porcelain").Output(); err != nil || len(out) != 0 {
		t.Errorf("git status after init = %q, %v; want clean", out, err)
	}
	gi, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || !strings.Contains("\n"+string(gi), "\n*\n") {
		t.Errorf(".orange/.gitignore = %q, %v; want a * line", gi, err)
	}
	if err := exec.Command("git", "-C", repo, "check-ignore", "-q", ".orange/1-test.md").Run(); err != nil {
		t.Errorf("git check-ignore .orange/1-test.md: %v; want ignored", err)
	}

	// Re-running keeps edited prompts.
	if err := os.WriteFile(q.planPromptFile, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := initQueue(repo); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(q.planPromptFile); string(b) != "mine" {
		t.Errorf("re-init overwrote the plan prompt: %q", b)
	}
	exclude, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if strings.Contains(string(exclude), ".orange") {
		t.Errorf("exclude mentions .orange; the queue's .gitignore should be the only ignore:\n%s", exclude)
	}
}

// A queue set up without initQueue (orange run -dir, $AGENTS_DIR) does not
// get a .gitignore, and deleting one stays deleted across setup.
func TestQueueSetupIgnoresItself(t *testing.T) {
	repo := t.TempDir()
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Skip("git not available")
	}
	q := newQueue(filepath.Join(repo, "sub", ".orange"))
	if err := q.setup(); err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(q.root, ".gitignore")
	if _, err := os.Stat(gi); !os.IsNotExist(err) {
		t.Errorf("setup wrote .gitignore (stat err %v); only init should", err)
	}
	if err := os.WriteFile(gi, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := q.setup(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(gi); string(b) != "mine\n" {
		t.Errorf("setup overwrote .gitignore: %q", b)
	}
}

func TestSlugFor(t *testing.T) {
	for in, want := range map[string]string{
		"dark-mode.md":      "dark-mode",
		"Add Dark Mode!.md": "add-dark-mode",
		"..weird//name..md": "weird-name",
		"v1.2_fix.md":       "v1.2_fix",
	} {
		if got := slugFor(in); got != want {
			t.Errorf("slugFor(%q) = %q, want %q", in, got, want)
		}
	}
}
