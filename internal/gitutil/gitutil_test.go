package gitutil

import (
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
	if got, err := RemoteHead("file://"+bare, ""); err != nil || got != "trunk" {
		t.Errorf("RemoteHead = %q, %v; want trunk", got, err)
	}
	if _, err := RemoteHead("file://"+filepath.Join(dir, "empty.git"), ""); err == nil {
		t.Error("empty remote: want an error")
	}
	if _, err := RemoteHead("file://"+filepath.Join(dir, "missing.git"), ""); err == nil {
		t.Error("missing remote: want an error")
	}
}
