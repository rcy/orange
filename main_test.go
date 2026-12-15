package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
	if got, err := repoFor(writeItem(t, "---\nrepo: "+repo+"\n---\n")); err != nil || got != repo {
		t.Fatalf("repoFor = %q, %v; want %q", got, err, repo)
	}
	if _, err := repoFor(writeItem(t, "no frontmatter\n")); err == nil {
		t.Fatal("missing repo: want error")
	}
	if _, err := repoFor(writeItem(t, "---\nrepo: "+t.TempDir()+"\n---\n")); err == nil {
		t.Fatal("non-git dir: want error")
	}
}

func TestCheckInit(t *testing.T) {
	implement := append(implementTools, structuredOutputTool)
	cases := []struct {
		json    string
		allowed []string
		ok      bool
	}{
		{`{"tools":["Read","Grep","Glob"],"mcp_servers":[]}`, plannerTools, true},
		{`{"tools":["Read"]}`, plannerTools, true},
		{`{"tools":["Read","Bash"],"mcp_servers":[]}`, plannerTools, false},
		{`{"tools":["Read"],"mcp_servers":[{"name":"fastmail"}]}`, plannerTools, false},
		{`{"tools":["mcp__fastmail__read_email"]}`, plannerTools, false},
		{`{"tools":["Bash","Edit","StructuredOutput","Write"]}`, implement, true},
		{`{"tools":["Bash","Agent"]}`, implement, false},
		{`{"tools":["WebFetch"]}`, implement, false},
	}
	for _, c := range cases {
		var ev event
		if err := json.Unmarshal([]byte(c.json), &ev); err != nil {
			t.Fatal(err)
		}
		if err := checkInit(ev, c.allowed); (err == nil) != c.ok {
			t.Errorf("checkInit(%s) = %v, want ok=%v", c.json, err, c.ok)
		}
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

func TestEnsureLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "info", "exclude")
	for i := 0; i < 2; i++ { // creates the file, then is a no-op
		if err := ensureLine(p, "/.worktrees/"); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(p, []byte("*.pyc"), 0o644) // no trailing newline
	ensureLine(p, "/.worktrees/")
	ensureLine(p, "/.worktrees/")
	if got, _ := os.ReadFile(p); string(got) != "*.pyc\n/.worktrees/\n" {
		t.Fatalf("got %q", got)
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
	item := writeItem(t, "---\nrepo: /x\n---\nThe request.\n\nMore.\n\n## Split (1)\n\nr\n\n## Feedback\n\nno\n\n## Plan (2)\n\nplan\n")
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

func TestFencedAndCapLines(t *testing.T) {
	if got := fenced("diff", "+a"); got != "```diff\n+a\n```" {
		t.Errorf("fenced plain = %q", got)
	}
	if got := fenced("diff", "+```go"); got != "````diff\n+```go\n````" {
		t.Errorf("fenced with backticks = %q", got)
	}
	if got := capLines("a\nb\nc", 2, "cut"); got != "a\nb\ncut" {
		t.Errorf("capLines = %q", got)
	}
	if got := capLines("a\nb", 2, "cut"); got != "a\nb" {
		t.Errorf("capLines short = %q", got)
	}
}
