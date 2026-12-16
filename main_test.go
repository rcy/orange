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

func TestFrontmatter(t *testing.T) {
	cases := []struct {
		name, body string
		want       map[string]string
	}{
		{"keys", "---\nrepo: /src/app  \ntest: go test ./...\n---\nbody\n",
			map[string]string{"repo": "/src/app", "test": "go test ./..."}},
		{"colon in value", "---\ntest: sh -c 'a: b'\n---\n", map[string]string{"test": "sh -c 'a: b'"}},
		{"no frontmatter", "repo: /a\nbody\n", map[string]string{}},
		{"after frontmatter", "---\ntitle: x\n---\nrepo: /a\n", map[string]string{"title": "x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := frontmatter(writeItem(t, c.body))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
		})
	}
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
	if n := strings.Count(string(exclude), "/.orange/"); n != 1 {
		t.Errorf("exclude has /.orange/ %d times, want 1:\n%s", n, exclude)
	}
}

// A queue set up without initQueue (orange run -dir, $AGENTS_DIR) has no
// exclude entry, but still keeps itself out of git.
func TestQueueSetupIgnoresItself(t *testing.T) {
	repo := t.TempDir()
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Skip("git not available")
	}
	q := newQueue(filepath.Join(repo, "sub", ".orange"))
	if err := q.setup(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(q.root, "1-test.md"), []byte("---\nstate: draft\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "status", "--porcelain", "--untracked-files=all").Output(); err != nil || len(out) != 0 {
		t.Errorf("git status after setup = %q, %v; want clean", out, err)
	}

	// Re-running setup keeps an edited .gitignore.
	gi := filepath.Join(q.root, ".gitignore")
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

func TestSquashMessage(t *testing.T) {
	item := writeItem(t, `---
repo: /x
---
Request.

## Implemented (2026-12-15 00:10)

First run summary.

Commit message: old subject

## Feedback

more please

## Implemented (2026-12-15 01:00)

Removed the kinfonet handler and its colly dependency, and dropped the
readme row for !k. All tests pass.

Commit message: kinfonet: remove !k krishnamurti quote handler

Committed `+"`abc123`"+` on branch.
`)
	got := squashMessage(item, "ANN-1-remove-k.md", "ann-1-remove-k")
	want := `kinfonet: remove !k krishnamurti quote handler

Removed the kinfonet handler and its colly dependency, and dropped the
readme row for !k. All tests pass.

Orange-Item: ANN-1-remove-k
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}

	none := writeItem(t, "---\nrepo: /x\n---\nno notes\n")
	if got := squashMessage(none, "x.md", "x"); got != "orange: x\n\nOrange-Item: x\n" {
		t.Fatalf("fallback: got %q", got)
	}
}

func TestSplitRoundTrip(t *testing.T) {
	steps := []step{
		{"Extract the Store interface", "Introduce a Store interface.\n\nKeep behavior the same."},
		{"Move callers to Store", "Switch every caller to the interface."},
	}
	item := writeItem(t, "---\nrepo: /x\n---\nBig refactor.\n\n## Split (2026-12-15 10:00)\n\n"+
		formatSplit("Too big for one change.", steps)+"\n")
	if k := latestPlanKind(item); k != "split" {
		t.Fatalf("latestPlanKind = %q", k)
	}
	got, err := parseSteps(item)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != steps[0] || got[1] != steps[1] {
		t.Fatalf("got %+v", got)
	}
}

func TestParseStepsHandEdited(t *testing.T) {
	// Reordered by hand, a heading without "Step N:", and a later section.
	item := writeItem(t, `---
repo: /x
---
Job.

## Split (2026-12-15 10:00)

Reason.

### Step 2: Second, now first

Do B.

### Just a title

Do A.

tx: done

# State plan-review 2026-12-16 01:34

## Feedback

ok
`)
	got, err := parseSteps(item)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Second, now first" || got[1].Title != "Just a title" || got[1].Request != "Do A." {
		t.Fatalf("got %+v", got)
	}
}

func TestLatestPlanKindAndRequest(t *testing.T) {
	item := writeItem(t, "---\nrepo: /x\nstate: plan\n---\nThe request.\n\nMore.\n\nstate: draft\ntx: start\nstate: plan\n\ntx: start\n\n# State plan 2026-12-16 01:34\n\n## Split (1)\n\nr\n\n## Feedback\n\nno\n\n## Plan (2)\n\nplan\n")
	if k := latestPlanKind(item); k != "plan" {
		t.Fatalf("latestPlanKind = %q, want plan (latest wins)", k)
	}
	if r := itemRequest(item); r != "The request.\n\nMore." {
		t.Fatalf("itemRequest = %q", r)
	}
	if _, err := parseSteps(writeItem(t, "## Split (1)\n\nr\n\n### Only one\n\nx\n")); err == nil {
		t.Fatal("one step: want error")
	}
}
