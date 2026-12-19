package queue

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func statusOf(q Queue) string {
	var b bytes.Buffer
	q.WriteStatus(&b)
	return b.String()
}

// writeStateItem writes an item in state at path.
func writeStateItem(t *testing.T, path, state string) {
	t.Helper()
	write(t, path, "---\nstate: "+state+"\n---\nx\n")
}

func TestWriteStatus(t *testing.T) {
	q := newTestQueue(t)
	touch(t, filepath.Join(q.root, "2-b.md")) // no state: a draft
	writeStateItem(t, filepath.Join(q.root, "1-a.md"), "draft")
	writeStateItem(t, filepath.Join(q.root, "3-c.md"), "plan")
	writeStateItem(t, filepath.Join(q.root, "4-d.md"), "build-review")

	out := statusOf(q)
	headings := []string{"draft (2)\n", "plan (1)\n", "build-review (1) — your turn\n", "completed (0)\n"}
	last := -1
	for _, h := range headings {
		i := strings.Index(out, h)
		if i < 0 {
			t.Fatalf("missing %q in:\n%s", h, out)
		}
		if i < last {
			t.Errorf("%q out of order in:\n%s", h, out)
		}
		last = i
	}
	for _, want := range []string{"  1-a.md\n", "  2-b.md\n", "  3-c.md\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\nbuild (") {
		t.Errorf("empty state listed:\n%s", out)
	}
	if strings.Contains(out, "old queue folders") {
		t.Errorf("migrate hint on a new queue:\n%s", out)
	}
	if !strings.Contains(out, "1 item(s) waiting for you:") ||
		!strings.Contains(out, filepath.Join(q.root, "4-d.md")+":1: build-review: review the branch, then add /approve or /revise") {
		t.Errorf("review item not in waiting section:\n%s", out)
	}
	wi := strings.Index(out, "waiting for you:")
	di := strings.Index(out, "\n2 draft(s):\n")
	if di < 0 || di < wi {
		t.Errorf("drafts block missing or before waiting block:\n%s", out)
	}
	drafts := out[di:]
	for _, n := range []string{"1-a.md", "2-b.md"} {
		want := filepath.Join(q.root, n) + ":1: draft: add /start when ready\n"
		if !strings.Contains(drafts, want) {
			t.Errorf("missing %q in drafts block:\n%s", want, out)
		}
	}
	if strings.Contains(drafts, "3-c.md") {
		t.Errorf("non-draft in drafts block:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "tick:") || strings.HasPrefix(l, "orange:") {
			t.Errorf("prefixed line %q", l)
		}
	}
}

func TestWriteStatusDone(t *testing.T) {
	q := newTestQueue(t)
	// mtime order differs from name order: g is oldest, a is newest.
	names := []string{"g", "f", "e", "d", "c", "b", "a"}
	base := time.Now().Add(-time.Hour)
	for i, n := range names {
		p := filepath.Join(q.completed, n+".md")
		touch(t, p)
		mt := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	out := statusOf(q)
	if !strings.Contains(out, "completed (7)\n  last 5:\n    a.md\n    b.md\n    c.md\n    d.md\n    e.md\n") {
		t.Errorf("unexpected done section:\n%s", out)
	}
	for _, n := range []string{"f.md", "g.md"} {
		if strings.Contains(out, n) {
			t.Errorf("old item %s listed:\n%s", n, out)
		}
	}
	if strings.Contains(out, "queue is empty") {
		t.Errorf("queue with done items called empty:\n%s", out)
	}
}

func TestRecentlyDone(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	set := func(name string, mt time.Time) string {
		p := filepath.Join(dir, name)
		touch(t, p)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := set("z.md", base)
	tieB := set("b.md", base.Add(time.Minute))
	tieA := set("a.md", base.Add(time.Minute))
	newest := set("m.md", base.Add(2*time.Minute))

	got := recentlyDone([]string{old, tieB, tieA, newest}, 10)
	want := []string{newest, tieA, tieB, old}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := recentlyDone([]string{old, tieB, tieA, newest}, 2); strings.Join(got, ",") != newest+","+tieA {
		t.Errorf("n=2: got %v", got)
	}
}

func TestWriteStatusEmpty(t *testing.T) {
	out := statusOf(newTestQueue(t))
	for _, want := range []string{"queue is empty; 'orange new' to write an item", "completed (0)", "nothing waiting for you"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "draft(s):") {
		t.Errorf("drafts block on an empty queue:\n%s", out)
	}
}

func TestWriteStatusDraftHeadingLine(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.root, "1-a.md")
	write(t, p, "---\nstate: draft\n---\nx\n## Notes\ny\n")
	out := statusOf(q)
	if want := p + ":5: draft: add /start when ready\n"; !strings.Contains(out, want) {
		t.Errorf("missing %q in:\n%s", want, out)
	}
}

func TestWriteStatusLegacy(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "1-plan", "1-a.md")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	touch(t, old)
	out := statusOf(New(root))
	if !strings.Contains(out, "old queue folders found; run 'orange run' to migrate") {
		t.Errorf("no migrate hint:\n%s", out)
	}
	if got := readFile(t, old); got != "x\n" {
		t.Errorf("status changed the old item: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "completed")); !os.IsNotExist(err) {
		t.Errorf("status created completed/")
	}
}

func TestWriteStatusUnknownState(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.root, "1-a.md")
	writeStateItem(t, p, "bogus")
	out := statusOf(q)
	if !strings.Contains(out, "unknown state (1)\n  1-a.md\n") {
		t.Errorf("missing unknown state group:\n%s", out)
	}
	if !strings.Contains(out, p+`:1: unknown state "bogus"; set state: in the frontmatter`) {
		t.Errorf("missing waiting line:\n%s", out)
	}
}

func TestStatusQueueDir(t *testing.T) {
	empty := t.TempDir()
	if _, err := StatusDir("", empty); !errors.Is(err, errNoQueue) {
		t.Errorf("no queue: got %v, want errNoQueue", err)
	}
	if _, err := os.Stat(filepath.Join(empty, DirName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("status created %s", DirName)
	}

	root := t.TempDir()
	qdir := filepath.Join(root, DirName)
	sub := filepath.Join(root, "a", "b")
	for _, d := range []string{qdir, sub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := StatusDir("", sub); err != nil || got != qdir {
		t.Errorf("parent queue: got %q, %v; want %q", got, err, qdir)
	}

	if _, err := StatusDir(filepath.Join(empty, "missing"), sub); !errors.Is(err, errNoQueue) {
		t.Errorf("missing -dir: got %v, want errNoQueue", err)
	}
}
