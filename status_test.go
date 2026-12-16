package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func statusOf(q queue) string {
	var b bytes.Buffer
	q.writeStatus(&b)
	return b.String()
}

func TestWriteStatus(t *testing.T) {
	q := newTestQueue(t)
	touch(t, filepath.Join(q.draft, "2-b.md"))
	touch(t, filepath.Join(q.draft, "1-a.md"))
	touch(t, filepath.Join(q.ready, "3-c.md"))
	touch(t, filepath.Join(q.review, "4-d.md"))

	out := statusOf(q)
	headings := []string{"0-draft/ (2)", "1-plan/ (1)", "7-BUILD-REVIEW/ (1)", "A--done/ (0 completed)"}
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
	if strings.Contains(out, "4-build/") {
		t.Errorf("empty folder listed:\n%s", out)
	}
	if !strings.Contains(out, "1 item(s) waiting for you:") ||
		!strings.Contains(out, filepath.Join(q.review, "4-d.md")+":1: 7-BUILD-REVIEW: review the branch, then add tx: approve or tx: revise") {
		t.Errorf("review item not in waiting section:\n%s", out)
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
		p := filepath.Join(q.done, n+".md")
		touch(t, p)
		mt := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	out := statusOf(q)
	if !strings.Contains(out, "A--done/ (7 completed)\n  last 5:\n    a.md\n    b.md\n    c.md\n    d.md\n    e.md\n") {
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
	for _, want := range []string{"queue is empty; 'orange new' to write an item", "A--done/ (0 completed)", "nothing waiting for you"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestStatusQueueDir(t *testing.T) {
	empty := t.TempDir()
	if _, err := statusQueueDir("", empty); !errors.Is(err, errNoQueue) {
		t.Errorf("no queue: got %v, want errNoQueue", err)
	}
	if _, err := os.Stat(filepath.Join(empty, queueDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("status created %s", queueDirName)
	}

	root := t.TempDir()
	qdir := filepath.Join(root, queueDirName)
	sub := filepath.Join(root, "a", "b")
	for _, d := range []string{qdir, sub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := statusQueueDir("", sub); err != nil || got != qdir {
		t.Errorf("parent queue: got %q, %v; want %q", got, err, qdir)
	}

	if _, err := statusQueueDir(filepath.Join(empty, "missing"), sub); !errors.Is(err, errNoQueue) {
		t.Errorf("missing -dir: got %v, want errNoQueue", err)
	}
}
