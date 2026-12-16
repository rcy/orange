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

func TestShortSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix Login!": "fix-login",
		"Add a dark mode toggle to the settings page and remember it": "add-a-dark-mode-toggle-to-the-settings",
		"abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz":          "abcdefghijklmnopqrstuvwxyzabcdefghijklmn",
		"!!!": "",
	} {
		got := shortSlug(in, 40)
		if got != want {
			t.Errorf("shortSlug(%q) = %q, want %q", in, got, want)
		}
		if len(got) > 40 {
			t.Errorf("shortSlug(%q) is %d chars", in, len(got))
		}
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

func TestCleanDescription(t *testing.T) {
	for raw, want := range map[string]string{
		newItemComment + "\n\nAdd a thing\n":                 "Add a thing",
		newItemComment + "\n# Heading\n\nbody\n":             "# Heading\n\nbody",
		"  " + newItemComment + "  \n\n\n":                   "",
		newItemComment + "\n":                                "",
		"first\n" + newItemComment + "\nsecond\n":            "first\nsecond",
	} {
		if got := cleanDescription(raw); got != want {
			t.Errorf("cleanDescription(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestFallbackSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix Login Page\nmore detail here": "fix-login-page",
		"\n\n  Add Dark Mode  \n":          "add-dark-mode",
		"Add a dark mode toggle to the settings page and remember it": "add-a-dark-mode-toggle-to-the-settings",
		"!!! ???": "item",
		"":        "item",
	} {
		if got := fallbackSlug(in); got != want {
			t.Errorf("fallbackSlug(%q) = %q, want %q", in, got, want)
		}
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

	if _, err := q.newItem("  \n", fake); err == nil {
		t.Fatal("empty description: want error")
	}
	if n := len(q.itemsIn("draft")); n != 3 {
		t.Fatalf("got %d files in draft, want 3", n)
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
	if got != "Add a dark mode toggle" {
		t.Fatalf("got %q", got)
	}

	t.Setenv("EDITOR", "false")
	if _, err := editDescription(); err == nil {
		t.Fatal("EDITOR=false: want error")
	}
}
