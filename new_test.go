package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newTestQueue(t *testing.T) queue {
	t.Helper()
	q := newQueue(t.TempDir())
	if err := q.setup(); err != nil {
		t.Fatal(err)
	}
	return q
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNextItemNumber(t *testing.T) {
	q := newTestQueue(t)
	if n := q.nextItemNumber(); n != 1 {
		t.Fatalf("empty queue: got %d, want 1", n)
	}
	touch(t, filepath.Join(q.root, "1-a.md"))
	touch(t, filepath.Join(q.completed, "7-b.md"))
	touch(t, filepath.Join(q.root, "3-2-c.md"))
	touch(t, filepath.Join(q.root, "foo.md"))
	if n := q.nextItemNumber(); n != 8 {
		t.Fatalf("got %d, want 8", n)
	}
}

func TestNewItem(t *testing.T) {
	ts := fixClock(t)
	q := newTestQueue(t)
	fake := func(string) (string, error) { return "Fix Login!", nil }

	p1, err := q.newItem("Fix the login page\n\nIt is broken.", fake)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(q.root, "1-fix-login.md"); p1 != want {
		t.Fatalf("got %s, want %s", p1, want)
	}
	data, err := os.ReadFile(p1)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "---\nstate: draft\n---\nFix the login page\n\nIt is broken.\n\n# State draft "+ts+"\n" {
		t.Fatalf("content = %q", data)
	}

	// The description's own frontmatter gets state: merged in.
	p2, err := q.newItem("---\nrepo: ~/app\n---\nAnother thing", fake)
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p2); got != "---\nrepo: ~/app\nstate: draft\n---\nAnother thing\n\n# State draft "+ts+"\n" {
		t.Fatalf("content = %q", got)
	}
	if want := filepath.Join(q.root, "2-fix-login.md"); p2 != want {
		t.Fatalf("got %s, want %s", p2, want)
	}

	failing := func(string) (string, error) { return "", errors.New("no claude") }
	p3, err := q.newItem("Add Dark Mode\nsoon", failing)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(q.root, "3-add-dark-mode.md"); p3 != want {
		t.Fatalf("got %s, want %s", p3, want)
	}

	// Template-shaped input: the heading stays, and the fallback slug comes
	// from the body, not from --- or the heading.
	p4, err := q.newItem("---\ntest: make test\n---\n\n# brief description of the work\n\nFix the login page", failing)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(q.root, "4-fix-the-login-page.md"); p4 != want {
		t.Fatalf("got %s, want %s", p4, want)
	}
	if got := readFile(t, p4); got != "---\ntest: make test\nstate: draft\n---\n\n# brief description of the work\n\nFix the login page\n\n# State draft "+ts+"\n" {
		t.Fatalf("content = %q", got)
	}

	if _, err := q.newItem("  \n", fake); err == nil {
		t.Fatal("empty description: want error")
	}
	if _, err := q.newItem("---\ntest: make test\n---\n\n# brief description of the work\n", fake); err == nil {
		t.Fatal("template-only description: want error")
	}
	if n := len(q.itemsIn("draft")); n != 4 {
		t.Fatalf("got %d files in draft, want 4", n)
	}
}

func TestEditDescription(t *testing.T) {
	script := filepath.Join(t.TempDir(), "ed.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'Add a dark mode toggle' >> \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", script)
	got, err := editDescription()
	if err != nil {
		t.Fatal(err)
	}
	if got != "---\ntest: make test\n---\n\n# brief description of the work\n\nAdd a dark mode toggle" {
		t.Fatalf("got %q", got)
	}

	// Saving the template unchanged counts as empty.
	t.Setenv("EDITOR", "true")
	got, err = editDescription()
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("untouched template: got %q, want empty", got)
	}

	t.Setenv("EDITOR", "false")
	if _, err := editDescription(); err == nil {
		t.Fatal("EDITOR=false: want error")
	}
}
