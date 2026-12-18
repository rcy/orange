package queue

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orange/internal/item"
)

func TestMigrate(t *testing.T) {
	ts := fixClock(t)
	root := t.TempDir()
	q := New(root)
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
	old("4-build", "e.md", "Req E.\n\n/start\n")
	old("A--done", "c.md", "Req C.\n")
	clash := old("0-draft", "d.md", "old d\n")
	write(t, filepath.Join(root, "d.md"), "new d\n")
	old("7-BUILD-REVIEW", "notes.txt", "") // emptied of items but not empty: kept

	if err := q.Setup(); err != nil {
		t.Fatal(err)
	}
	a := readFile(t, filepath.Join(root, "a.md"))
	if want := "---\nstate: plan-review\n---\nReq A.\n\nstate: plan-review\n\n# State plan-review " + ts + "  (migrated from 3-PLAN-REVIEW/)\n"; a != want {
		t.Errorf("a = %q, want %q", a, want)
	}
	if b := readFile(t, filepath.Join(root, "b.md")); b != "---\nrepo: /x\nstate: build\n---\nReq B.\n\ntx: start\n" {
		t.Errorf("b = %q", b)
	}
	if e := readFile(t, filepath.Join(root, "e.md")); e != "---\nstate: build\n---\nReq E.\n\n/start\n" {
		t.Errorf("e = %q", e)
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
	for _, p := range append(q.items(), item.MdFiles(q.completed)...) {
		before[p] = readFile(t, p)
	}
	if err := q.Setup(); err != nil {
		t.Fatal(err)
	}
	after := append(q.items(), item.MdFiles(q.completed)...)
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
	if s, _ := q.itemState(filepath.Join(root, "e.md")); s != "building" {
		t.Errorf("e state = %q, want building", s)
	}
}

func TestSplitHelpers(t *testing.T) {
	q := newTestQueue(t)
	write(t, filepath.Join(q.root, "5-p.md"), "---\nstate: split\n---\nparent\n")
	write(t, filepath.Join(q.root, "6-5-a.md"), "---\nparent: 5-p\nstate: build-blocked\n---\nx\n")
	b := filepath.Join(q.root, "7-5-b.md")
	write(t, b, "---\nparent: 5-p\nafter: 6-5-a\nstate: plan\n---\nx\n")

	if child, where := q.stuckChild(filepath.Join(q.root, "5-p.md")); child != "6-5-a" || where != "build-blocked" {
		t.Errorf("stuckChild = %q, %q", child, where)
	}
	if lines := q.waitingLines(); !strings.Contains(strings.Join(lines, "\n"), "split: step 6-5-a is stuck in build-blocked") {
		t.Errorf("waiting lines = %q", lines)
	}
	if dep := q.waitingOn(b); dep != "6-5-a" {
		t.Errorf("waitingOn = %q", dep)
	}

	// Once the first step is completed, the second can go ahead.
	if err := os.Rename(filepath.Join(q.root, "6-5-a.md"), filepath.Join(q.completed, "6-5-a.md")); err != nil {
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
