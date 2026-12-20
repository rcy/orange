package gitutil

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTail(t *testing.T) {
	for _, tc := range []struct {
		s    string
		n    int
		want string
	}{
		{"a\nb\nc\nd", 2, "c\nd"},
		{"a\nb", 5, "a\nb"},
		{"a\nb\nc\n", 2, "b\nc"},
	} {
		if got := Tail(tc.s, tc.n); got != tc.want {
			t.Errorf("Tail(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.want)
		}
	}
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	got, err := Run(dir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		t.Fatal(err)
	}
	if got != "true" {
		t.Errorf("got %q, want %q", got, "true")
	}
	_, err = Run(dir, "no-such-command")
	if err == nil || !strings.HasPrefix(err.Error(), "git no-such-command") {
		t.Errorf("bad command: got error %v", err)
	}
}

func TestEnsureLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "info", "exclude")
	for i := 0; i < 2; i++ { // creates the file, then is a no-op
		if err := EnsureLine(p, "/.worktrees/"); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(p, []byte("*.pyc"), 0o644) // no trailing newline
	EnsureLine(p, "/.worktrees/")
	EnsureLine(p, "/.worktrees/")
	if got, _ := os.ReadFile(p); string(got) != "*.pyc\n/.worktrees/\n" {
		t.Fatalf("got %q", got)
	}
}

func TestWriteBranchDiff(t *testing.T) {
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	run("init", "-q", "-b", "main")
	write("a.txt", "one\ntwo\n")
	run("add", "-A")
	run("commit", "-q", "-m", "base")
	run("checkout", "-q", "-b", "feature")
	write("a.txt", "one\nthree\n")
	write("b.txt", "new file\n")
	run("add", "-A")
	run("commit", "-q", "-m", "change")

	out := filepath.Join(t.TempDir(), "x.diff")
	if err := WriteBranchDiff(repo, "main", out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"diff --git a/a.txt", "diff --git a/b.txt", "-two\n", "+three\n", "+new file\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("diff missing %q:\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, "\n") {
		t.Errorf("diff does not end with a newline")
	}

	bad := filepath.Join(t.TempDir(), "bad.diff")
	if err := WriteBranchDiff(repo, "nope", bad); err == nil {
		t.Error("bad base: want an error")
	}
	if _, err := os.Stat(bad); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("bad base: want no file written, stat err = %v", err)
	}
}

func TestRemoteHead(t *testing.T) {
	dir := t.TempDir()
	src, bare := filepath.Join(dir, "src"), filepath.Join(dir, "remote.git")
	for _, args := range [][]string{
		{"init", "-q", "-b", "trunk", src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first"},
		{"clone", "-q", "--bare", src, bare},
		{"init", "-q", "--bare", filepath.Join(dir, "empty.git")},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if got, err := RemoteHead("file://" + bare); err != nil || got != "trunk" {
		t.Errorf("RemoteHead = %q, %v; want trunk", got, err)
	}
	if _, err := RemoteHead("file://" + filepath.Join(dir, "empty.git")); err == nil {
		t.Error("empty remote: want an error")
	}
	if _, err := RemoteHead("file://" + filepath.Join(dir, "missing.git")); err == nil {
		t.Error("missing remote: want an error")
	}
}
