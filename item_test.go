package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiffPathFor(t *testing.T) {
	p := diffPathFor("/q/logs", "12-thing.md")
	if filepath.Dir(p) != "/q/logs" {
		t.Errorf("dir = %q, want /q/logs", filepath.Dir(p))
	}
	base := filepath.Base(p)
	if !strings.HasPrefix(base, "12-thing-review-") || !strings.HasSuffix(base, ".diff") || strings.Contains(base, ".md") {
		t.Errorf("name = %q, want 12-thing-review-<stamp>.diff", base)
	}
	stamp := strings.TrimSuffix(strings.TrimPrefix(base, "12-thing-review-"), ".diff")
	if len(stamp) != len("20060102-150405") {
		t.Errorf("stamp = %q, want YYYYMMDD-HHMMSS", stamp)
	}
}

func TestSetFrontmatter(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"body\n", "---\nstate: plan\n---\nbody\n"},
		{"", "---\nstate: plan\n---\n"},
		{"---\nrepo: /x\n---\nbody\n", "---\nrepo: /x\nstate: plan\n---\nbody\n"},
		{"---\nrepo: /x\nstate: draft\ntest: go test\n---\nbody\nstate: build\n",
			"---\nrepo: /x\nstate: plan\ntest: go test\n---\nbody\nstate: build\n"},
		{"---\nnot closed\n", "---\nstate: plan\n---\n---\nnot closed\n"},
	} {
		if got := string(setFrontmatter([]byte(c.in), "state", "plan")); got != c.want {
			t.Errorf("setFrontmatter(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	write(t, p, "old")
	if err := writeAtomic(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != "new" {
		t.Fatalf("content = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left files behind: %v", entries)
	}
}

func TestMigrate(t *testing.T) {
	ts := fixClock(t)
	root := t.TempDir()
	q := newQueue(root)
	old := func(dir, name, body string) string {
		p := filepath.Join(root, dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, p, body)
		return p
	}
	old("3-PLAN-REVIEW", "a.md", "Req A.\n\nstate: plan-review\n")
	old("4-build", "b.md", "---\nrepo: /x\n---\nReq B.\n\ntx: start\n")
	old("A--done", "c.md", "Req C.\n")
	clash := old("0-draft", "d.md", "old d\n")
	write(t, filepath.Join(root, "d.md"), "new d\n")
	old("7-BUILD-REVIEW", "notes.txt", "") // emptied of items but not empty: kept

	if err := q.setup(); err != nil {
		t.Fatal(err)
	}
	a := readFile(t, filepath.Join(root, "a.md"))
	if want := "---\nstate: plan-review\n---\nReq A.\n\nstate: plan-review\n\n# State plan-review " + ts + "  (migrated from 3-PLAN-REVIEW/)\n"; a != want {
		t.Errorf("a = %q, want %q", a, want)
	}
	if b := readFile(t, filepath.Join(root, "b.md")); b != "---\nrepo: /x\nstate: build\n---\nReq B.\n\ntx: start\n" {
		t.Errorf("b = %q", b)
	}
	if s, err := q.itemState(filepath.Join(q.completed, "c.md")); err != nil || s != "done" {
		t.Errorf("c: state %q, %v", s, err)
	}
	if got := readFile(t, clash); got != "old d\n" {
		t.Errorf("clashing item changed: %q", got)
	}
	if got := readFile(t, filepath.Join(root, "d.md")); got != "new d\n" {
		t.Errorf("existing item overwritten: %q", got)
	}
	for _, l := range legacyFolders {
		_, err := os.Stat(filepath.Join(root, l.dir))
		keep := l.dir == "0-draft" || l.dir == "7-BUILD-REVIEW"
		if keep != (err == nil) {
			t.Errorf("%s: exists = %v, want %v", l.dir, err == nil, keep)
		}
	}

	// A second run is a no-op.
	before := map[string]string{}
	for _, p := range append(q.items(), mdFiles(q.completed)...) {
		before[p] = readFile(t, p)
	}
	if err := q.setup(); err != nil {
		t.Fatal(err)
	}
	after := append(q.items(), mdFiles(q.completed)...)
	if len(after) != len(before) {
		t.Fatalf("second run: %d items, want %d", len(after), len(before))
	}
	for _, p := range after {
		if readFile(t, p) != before[p] {
			t.Errorf("second run changed %s", p)
		}
	}

	// b's pending event is applied by the next advance.
	if f := q.advance(); f != 0 {
		t.Fatalf("failures = %d", f)
	}
	if s, _ := q.itemState(filepath.Join(root, "b.md")); s != "building" {
		t.Errorf("b state = %q, want building", s)
	}
}

func TestSplitHelpers(t *testing.T) {
	q := newTestQueue(t)
	write(t, filepath.Join(q.root, "5-p.md"), "---\nstate: split\n---\nparent\n")
	write(t, filepath.Join(q.root, "5-p-1-a.md"), "---\nparent: 5-p\nstate: build-blocked\n---\nx\n")
	b := filepath.Join(q.root, "5-p-2-b.md")
	write(t, b, "---\nparent: 5-p\nafter: 5-p-1-a\nstate: plan\n---\nx\n")

	if child, where := q.stuckChild(filepath.Join(q.root, "5-p.md")); child != "5-p-1-a" || where != "build-blocked" {
		t.Errorf("stuckChild = %q, %q", child, where)
	}
	if lines := q.waitingLines(); !strings.Contains(strings.Join(lines, "\n"), "split: step 5-p-1-a is stuck in build-blocked") {
		t.Errorf("waiting lines = %q", lines)
	}
	if dep := q.waitingOn(b); dep != "5-p-1-a" {
		t.Errorf("waitingOn = %q", dep)
	}

	// Once the first step is completed, the second can go ahead.
	if err := os.Rename(filepath.Join(q.root, "5-p-1-a.md"), filepath.Join(q.completed, "5-p-1-a.md")); err != nil {
		t.Fatal(err)
	}
	if dep := q.waitingOn(b); dep != "" {
		t.Errorf("waitingOn after done = %q", dep)
	}
	if child, _ := q.stuckChild(filepath.Join(q.root, "5-p.md")); child != "" {
		t.Errorf("completed child counted as stuck: %q", child)
	}
	if n := len(q.childrenOf("5-p")); n != 2 {
		t.Errorf("childrenOf = %d, want 2", n)
	}
}
