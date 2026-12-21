package gitutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sh runs git with args in dir (or anywhere, if dir is ""), failing the test
// on error, and returns its trimmed output.
func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// world is a bare remote with a.txt on main, orange's clone of it, and a
// person's clone ("mine") to act on the remote as a forge would.
type world struct {
	remote, clone, mine, dir string
}

func newWorld(t *testing.T) world {
	t.Helper()
	dir := t.TempDir()
	w := world{remote: filepath.Join(dir, "remote.git"), clone: filepath.Join(dir, "clone"), mine: filepath.Join(dir, "mine"), dir: dir}
	sh(t, "", "init", "-q", "--bare", "-b", "main", w.remote)
	sh(t, "", "clone", "-q", w.remote, w.mine)
	write(t, filepath.Join(w.mine, "a.txt"), "one\n")
	sh(t, w.mine, "add", "-A")
	sh(t, w.mine, "commit", "-q", "-m", "first")
	sh(t, w.mine, "push", "-q", "origin", "main")
	if err := Clone("file://"+w.remote, "main", w.clone, ""); err != nil {
		t.Fatal(err)
	}
	return w
}

// work makes item branch orange/1-x in a worktree from origin/main, commits
// a change to b.txt, pushes it, and returns the worktree, head and base.
func (w world) work(t *testing.T) (wt, head, base string) {
	t.Helper()
	wt = filepath.Join(w.dir, "worktrees", "1-x")
	if err := EnsureWorktreeFrom(w.clone, wt, "orange/1-x", "origin/main"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(wt, "b.txt"), "the work\n")
	sh(t, wt, "add", "-A")
	sh(t, wt, "commit", "-q", "-m", "the work")
	head, err := Push(wt, "orange/1-x")
	if err != nil {
		t.Fatal(err)
	}
	base, err = MergeBase(wt, head, "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	return wt, head, base
}

// land puts a commit on main in "mine" (made by do) and pushes it, then
// fetches into orange's clone.
func (w world) land(t *testing.T, do func()) {
	t.Helper()
	sh(t, w.mine, "fetch", "-q", "origin")
	sh(t, w.mine, "checkout", "-q", "main")
	sh(t, w.mine, "reset", "-q", "--hard", "origin/main")
	do()
	sh(t, w.mine, "push", "-q", "origin", "main")
	if err := Fetch(w.clone); err != nil {
		t.Fatal(err)
	}
}

func TestPushAndWorktree(t *testing.T) {
	w := newWorld(t)
	wt, head, _ := w.work(t)
	if got := sh(t, "", "--git-dir", w.remote, "rev-parse", "refs/heads/orange/1-x"); got != head {
		t.Errorf("remote branch at %s, want %s", got, head)
	}
	// Reused as it is.
	if err := EnsureWorktreeFrom(w.clone, wt, "orange/1-x", "origin/main"); err != nil {
		t.Fatal(err)
	}
	// Lost locally (worktree and branch), recovered from origin.
	sh(t, w.clone, "worktree", "remove", "--force", wt)
	sh(t, w.clone, "branch", "-D", "orange/1-x")
	Fetch(w.clone)
	if err := EnsureWorktreeFrom(w.clone, wt, "orange/1-x", "origin/main"); err != nil {
		t.Fatal(err)
	}
	if got := sh(t, wt, "rev-parse", "HEAD"); got != head {
		t.Errorf("recreated worktree at %s, want the pushed %s", got, head)
	}
	// Someone else pushed to the branch: the lease refuses to overwrite it.
	sh(t, w.mine, "fetch", "-q", "origin")
	sh(t, w.mine, "checkout", "-q", "-b", "theirs", "origin/orange/1-x")
	write(t, filepath.Join(w.mine, "c.txt"), "theirs\n")
	sh(t, w.mine, "add", "-A")
	sh(t, w.mine, "commit", "-q", "-m", "theirs")
	sh(t, w.mine, "push", "-q", "origin", "theirs:orange/1-x")
	write(t, filepath.Join(wt, "b.txt"), "more\n")
	sh(t, wt, "commit", "-q", "-am", "more")
	if _, err := Push(wt, "orange/1-x"); err == nil {
		t.Error("push over someone else's commit: want an error")
	}
}

func TestIsMerged(t *testing.T) {
	for _, c := range []struct {
		name string
		land func(w world, head string)
		want string
	}{
		{"unrelated change", func(w world, head string) {
			write(t, filepath.Join(w.mine, "a.txt"), "two\n")
			sh(t, w.mine, "commit", "-q", "-am", "unrelated")
		}, ""},
		{"merge commit", func(w world, head string) {
			sh(t, w.mine, "fetch", "-q", "origin")
			sh(t, w.mine, "merge", "-q", "--no-ff", "-m", "merge", "origin/orange/1-x")
		}, "merged"},
		{"squash", func(w world, head string) {
			write(t, filepath.Join(w.mine, "a.txt"), "two\n") // main moved on first
			sh(t, w.mine, "commit", "-q", "-am", "unrelated")
			sh(t, w.mine, "fetch", "-q", "origin")
			sh(t, w.mine, "merge", "-q", "--squash", "origin/orange/1-x")
			sh(t, w.mine, "commit", "-q", "-m", "squashed")
		}, "applied"},
		{"patch applied", func(w world, head string) {
			sh(t, w.mine, "fetch", "-q", "origin")
			patch := sh(t, w.mine, "diff", "origin/main", "origin/orange/1-x")
			write(t, filepath.Join(w.dir, "p.diff"), patch+"\n")
			sh(t, w.mine, "apply", filepath.Join(w.dir, "p.diff"))
			sh(t, w.mine, "add", "-A")
			sh(t, w.mine, "commit", "-q", "-m", "applied by the forge")
		}, "applied"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			_, head, base := w.work(t)
			if ok, _, err := IsMerged(w.clone, head, base, "origin/main"); err != nil || ok {
				t.Fatalf("before landing: %v, %v; want not merged", ok, err)
			}
			w.land(t, func() { c.land(w, head) })
			ok, how, err := IsMerged(w.clone, head, base, "origin/main")
			if err != nil || ok != (c.want != "") || how != c.want {
				t.Errorf("IsMerged = %v %q, %v; want %q", ok, how, err, c.want)
			}
		})
	}
}

func TestSyncWithRef(t *testing.T) {
	w := newWorld(t)
	wt, _, _ := w.work(t)
	// main moves without conflict: merged in.
	w.land(t, func() {
		write(t, filepath.Join(w.mine, "a.txt"), "two\n")
		sh(t, w.mine, "commit", "-q", "-am", "main moves")
	})
	merged, conflict, err := SyncWithRef(wt, "origin/main", "orange/1-x", "Then run `orange retry 1`.")
	if err != nil || conflict != "" || !strings.Contains(merged, "merged 1 commit(s) from origin/main") {
		t.Fatalf("sync = %q, %q, %v", merged, conflict, err)
	}
	if merged, _, _ := SyncWithRef(wt, "origin/main", "orange/1-x", ""); merged != "" {
		t.Errorf("second sync merged %q, want nothing", merged)
	}
	// main changes b.txt too: a conflict, aborted, with the resume line.
	w.land(t, func() {
		write(t, filepath.Join(w.mine, "b.txt"), "theirs\n")
		sh(t, w.mine, "add", "-A")
		sh(t, w.mine, "commit", "-q", "-m", "conflicting")
	})
	_, conflict, err = SyncWithRef(wt, "origin/main", "orange/1-x", "Then run `orange retry 1`.")
	if err != nil || !strings.Contains(conflict, "- `b.txt`") || !strings.HasSuffix(conflict, "Then run `orange retry 1`.") {
		t.Errorf("conflict = %q, %v", conflict, err)
	}
	if st := sh(t, wt, "status", "--porcelain"); st != "" {
		t.Errorf("worktree not clean after the aborted merge:\n%s", st)
	}
	if _, _, err := SyncWithRef(wt, "origin/nope", "orange/1-x", ""); err == nil {
		t.Error("missing ref: want an error")
	}
}

func TestCleanup(t *testing.T) {
	w := newWorld(t)
	wt, head, _ := w.work(t)
	Fetch(w.clone)
	notes := strings.Join(Cleanup(w.clone, wt, "orange/1-x", head), "\n")
	if !strings.Contains(notes, "Removed the worktree") || !strings.Contains(notes, "Deleted `orange/1-x` on the remote") {
		t.Errorf("notes:\n%s", notes)
	}
	if _, err := os.Stat(wt); err == nil {
		t.Error("worktree still there")
	}
	if out, _ := exec.Command("git", "--git-dir", w.remote, "branch", "--list", "orange/1-x").Output(); len(out) != 0 {
		t.Error("remote branch still there")
	}

	// The remote branch moved since orange pushed: kept.
	wt, head, _ = w.work(t)
	sh(t, w.mine, "fetch", "-q", "origin")
	sh(t, w.mine, "checkout", "-q", "-B", "theirs", "origin/orange/1-x")
	write(t, filepath.Join(w.mine, "c.txt"), "theirs\n")
	sh(t, w.mine, "add", "-A")
	sh(t, w.mine, "commit", "-q", "-m", "theirs")
	sh(t, w.mine, "push", "-q", "origin", "theirs:orange/1-x")
	Fetch(w.clone)
	notes = strings.Join(Cleanup(w.clone, wt, "orange/1-x", head), "\n")
	if !strings.Contains(notes, "Kept `orange/1-x` on the remote") {
		t.Errorf("notes:\n%s", notes)
	}

	// Already deleted by the forge.
	sh(t, "", "--git-dir", w.remote, "branch", "-D", "orange/1-x")
	Fetch(w.clone)
	notes = strings.Join(Cleanup(w.clone, wt, "orange/1-x", head), "\n")
	if !strings.Contains(notes, "already gone") {
		t.Errorf("notes:\n%s", notes)
	}
}

// TestSSHCommand: git connects with exactly the account's key, through the
// command SSHCommand builds (here a stand-in ssh that records its args).
func TestSSHCommand(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "my key")
	fake := filepath.Join(dir, "ssh")
	write(t, fake, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \""+dir+"/args\"\necho 'permission denied' >&2\nexit 1\n")
	os.Chmod(fake, 0o755)
	cmd := strings.Replace(SSHCommand(key), "ssh ", fake+" ", 1)
	if _, err := RemoteHead("git@example.org:me/app", cmd); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("RemoteHead through the fake ssh: %v", err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, want := range []string{"-i\n" + key + "\n", "IdentitiesOnly=yes", "IdentityAgent=none", "git@example.org"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("ssh args lack %q:\n%s", want, args)
		}
	}
	if err := Clone("git@example.org:me/app", "main", filepath.Join(dir, "clone"), cmd); err == nil {
		t.Error("Clone through the refusing ssh: want an error")
	}
}

func TestPushCheckAndConfig(t *testing.T) {
	w := newWorld(t)
	if err := PushCheck(w.clone); err != nil {
		t.Errorf("push check on a writable remote: %v", err)
	}
	if out, _ := exec.Command("git", "--git-dir", w.remote, "branch", "--list", "orange/push-check").Output(); len(out) != 0 {
		t.Error("the push check pushed a branch")
	}
	sh(t, w.clone, "remote", "set-url", "origin", "file://"+filepath.Join(w.dir, "missing.git"))
	if err := PushCheck(w.clone); err == nil {
		t.Error("push check on a missing remote: want an error")
	}

	if err := SetConfig(w.clone, "core.sshCommand", "ssh -i k"); err != nil {
		t.Fatal(err)
	}
	if got := sh(t, w.clone, "config", "core.sshCommand"); got != "ssh -i k" {
		t.Errorf("config = %q", got)
	}
	if err := UnsetConfig(w.clone, "core.sshCommand"); err != nil {
		t.Fatal(err)
	}
	if err := UnsetConfig(w.clone, "core.sshCommand"); err != nil {
		t.Errorf("unsetting what isn't set: %v", err)
	}
}

func TestSafeEnv(t *testing.T) {
	for k, v := range map[string]string{
		"GIT_SSH_COMMAND": "ssh -i mine", "GIT_SSH": "x", "SSH_AUTH_SOCK": "/agent", "GIT_ASKPASS": "x",
		"GIT_AUTHOR_NAME": "me", "GIT_COMMITTER_EMAIL": "me@x", "GIT_CONFIG_COUNT": "1", "GIT_TERMINAL_PROMPT": "1",
		"ORANGE_KEEP": "yes",
	} {
		t.Setenv(k, v)
	}
	env := strings.Join(safeEnv(), "\n")
	for _, gone := range []string{"GIT_SSH_COMMAND=", "GIT_SSH=", "SSH_AUTH_SOCK=", "GIT_ASKPASS=", "GIT_AUTHOR_NAME=", "GIT_COMMITTER_EMAIL=", "GIT_CONFIG_COUNT=", "GIT_TERMINAL_PROMPT=1"} {
		if strings.Contains(env, gone) {
			t.Errorf("safeEnv keeps %s", gone)
		}
	}
	if !strings.Contains(env, "ORANGE_KEEP=yes") || !strings.Contains(env, "GIT_TERMINAL_PROMPT=0") {
		t.Errorf("safeEnv lost the rest:\n%s", env)
	}
}

// TestIsMergedAfterOthersChangedTheFile: the branch's changes landed (as a
// patch, so as new commits), but meanwhile another change edited the same
// file elsewhere, so the file isn't the branch's any more. It still counts
// as applied; until it lands, it doesn't.
func TestIsMergedAfterOthersChangedTheFile(t *testing.T) {
	w := newWorld(t)
	write(t, filepath.Join(w.mine, "a.txt"), "one\ntwo\nthree\nfour\nfive\n")
	sh(t, w.mine, "commit", "-q", "-am", "longer a")
	sh(t, w.mine, "push", "-q", "origin", "main")
	Fetch(w.clone)
	wt := filepath.Join(w.dir, "worktrees", "1-x")
	if err := EnsureWorktreeFrom(w.clone, wt, "orange/1-x", "origin/main"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(wt, "a.txt"), "one\ntwo\nthree\nfour\nfive\nsix (the work)\n")
	sh(t, wt, "commit", "-q", "-am", "the work")
	head, err := Push(wt, "orange/1-x")
	if err != nil {
		t.Fatal(err)
	}
	base, _ := MergeBase(wt, head, "origin/main")

	// Someone else changes the top of a.txt first.
	w.land(t, func() {
		write(t, filepath.Join(w.mine, "a.txt"), "ONE (someone else)\ntwo\nthree\nfour\nfive\n")
		sh(t, w.mine, "commit", "-q", "-am", "someone else")
	})
	if ok, _, err := IsMerged(w.clone, head, base, "origin/main"); err != nil || ok {
		t.Fatalf("before the work lands: %v, %v; want not merged", ok, err)
	}
	// Then the forge applies the branch as a patch.
	w.land(t, func() {
		sh(t, w.mine, "fetch", "-q", "origin")
		patch := sh(t, w.mine, "diff", base, "origin/orange/1-x")
		write(t, filepath.Join(w.dir, "p.diff"), patch+"\n")
		sh(t, w.mine, "apply", filepath.Join(w.dir, "p.diff"))
		sh(t, w.mine, "commit", "-q", "-am", "applied by the forge")
	})
	ok, how, err := IsMerged(w.clone, head, base, "origin/main")
	if err != nil || !ok || how != "applied" {
		t.Errorf("after it lands: %v %q, %v; want applied", ok, how, err)
	}
}

func TestStartAnEmptyRemote(t *testing.T) {
	dir := t.TempDir()
	bare := filepath.Join(dir, "new.git")
	sh(t, "", "init", "-q", "--bare", bare)
	url := "file://" + bare
	if empty, err := IsEmpty(url, ""); err != nil || !empty {
		t.Fatalf("IsEmpty(new) = %v, %v", empty, err)
	}
	if _, err := IsEmpty("file://"+filepath.Join(dir, "missing.git"), ""); err == nil {
		t.Error("IsEmpty(missing): want an error")
	}
	clone := filepath.Join(dir, "clone")
	os.Mkdir(clone, 0o755)
	if err := Start(clone, url, "main", "", "orange.test", "Start the repo"); err != nil {
		t.Fatal(err)
	}
	if empty, _ := IsEmpty(url, ""); empty {
		t.Error("still empty after Start")
	}
	got := sh(t, "", "--git-dir", bare, "log", "-1", "--format=%an <%ae> %s", "main")
	if got != "orange.test <orange.test> Start the repo" {
		t.Errorf("first commit = %q", got)
	}
	if b := sh(t, clone, "rev-parse", "--abbrev-ref", "origin/main"); b != "origin/main" {
		t.Errorf("clone doesn't track origin/main: %q", b)
	}
}

func TestAgentEnv(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("GIT_ASKPASS", "/bin/echo")
	t.Setenv("ANTHROPIC_API_KEY", "keep")
	env := strings.Join(AgentEnv(), "\n") + "\n"
	for _, gone := range []string{"SSH_AUTH_SOCK=", "GH_TOKEN=", "GIT_ASKPASS="} {
		if strings.Contains(env, "\n"+gone) || strings.HasPrefix(env, gone) {
			t.Errorf("agent env has %s", gone)
		}
	}
	for _, want := range []string{"ANTHROPIC_API_KEY=keep\n", "GIT_SSH_COMMAND=false\n", "GIT_CONFIG_GLOBAL=/dev/null\n", "HOME="} {
		if !strings.Contains(env, want) {
			t.Errorf("agent env lacks %q", want)
		}
	}
}

func TestConflictsAndStartMerge(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "r")
	sh(t, "", "init", "-q", "-b", "main", repo)
	write := func(text, msg string) {
		os.WriteFile(filepath.Join(repo, "a.txt"), []byte(text), 0o644)
		sh(t, repo, "add", "a.txt")
		sh(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", msg)
	}
	write("one\n", "first")
	sh(t, repo, "checkout", "-q", "-b", "work")
	write("work\n", "work")
	sh(t, repo, "checkout", "-q", "main")
	write("main\n", "main moved")
	sh(t, repo, "checkout", "-q", "work")

	files, err := Conflicts(repo, "main", "work")
	if err != nil || len(files) != 1 || files[0] != "a.txt" {
		t.Fatalf("Conflicts = %v, %v", files, err)
	}
	if files, err := Conflicts(repo, "main~1", "work"); err != nil || len(files) != 0 {
		t.Errorf("no conflict: %v, %v", files, err)
	}
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	sh(t, repo, "config", "user.name", "t")
	sh(t, repo, "config", "user.email", "t@t")
	files, err = StartMerge(repo, "main", "Merge main")
	if err != nil || len(files) != 1 || files[0] != "a.txt" || !Merging(repo) {
		t.Fatalf("StartMerge = %v, %v; merging %v", files, err, Merging(repo))
	}
}
