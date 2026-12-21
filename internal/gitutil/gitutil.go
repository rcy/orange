// Package gitutil runs git for the orange service: its clones of the repos
// it works on, and the per-item worktrees made from them. It knows nothing
// about items.
package gitutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const testTimeout = 30 * time.Minute

// Run runs git in dir and returns its trimmed stdout.
func Run(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// WipCommit commits any uncommitted changes in the worktree with message
// msg and returns the short sha, or "" if there was nothing to commit.
func WipCommit(wt, msg string) (string, error) {
	dirty, err := Run(wt, "status", "--porcelain")
	if err != nil || dirty == "" {
		return "", err
	}
	if _, err := Run(wt, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := Run(wt, "commit", "-q", "-m", msg); err != nil {
		return "", err
	}
	return Run(wt, "rev-parse", "--short", "HEAD")
}

// SyncWithRef merges ref (a branch, or a remote-tracking branch such as
// origin/main) into the worktree's branch if the branch is behind it. It
// returns a description of what it merged (or "" if already up to date). On
// a conflict it aborts the merge, leaving the worktree as it was, and
// returns a markdown note for the human instead, ending with resume: what to
// do once it's resolved.
func SyncWithRef(wt, ref, branch, resume string) (merged, conflict string, err error) {
	if _, err := Run(wt, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return "", "", fmt.Errorf("%s does not exist", ref)
	}
	if exec.Command("git", "-C", wt, "merge-base", "--is-ancestor", ref, "HEAD").Run() == nil {
		return "", "", nil // already contains everything on ref
	}
	commits, err := Run(wt, "log", "--oneline", "-n", "20", "HEAD.."+ref)
	if err != nil {
		return "", "", err
	}
	n := len(strings.Split(commits, "\n"))

	msg := fmt.Sprintf("Merge %s into %s", ref, branch)
	out, mergeErr := exec.Command("git", "-C", wt, "merge", "--no-edit", "-m", msg, ref).CombinedOutput()
	if mergeErr == nil {
		return fmt.Sprintf("merged %d commit(s) from %s into %s", n, ref, branch), "", nil
	}

	files, _ := Run(wt, "diff", "--name-only", "--diff-filter=U")
	if abortErr := exec.Command("git", "-C", wt, "merge", "--abort").Run(); abortErr != nil {
		return "", "", fmt.Errorf("merging %s failed, and `git merge --abort` also failed (%v); check %s by hand:\n\n```text\n%s\n```", ref, abortErr, wt, Tail(string(out), 40))
	}
	if files == "" { // failed for a reason other than conflicts
		return "", "", fmt.Errorf("merging %s into %s failed (aborted):\n\n```text\n%s\n```", ref, branch, Tail(string(out), 40))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "`%s` has moved on since this branch was made, and merging it into `%s` conflicts in:\n\n", ref, branch)
	for _, f := range strings.Split(files, "\n") {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	fmt.Fprintf(&b, "\nCommits on `%s` not yet on the branch (newest first, up to 20):\n\n```text\n%s\n```\n\n", ref, commits)
	fmt.Fprintf(&b, "The merge was aborted, so the worktree is as it was and the agent did not run. To resolve it:\n\n")
	fmt.Fprintf(&b, "```sh\ncd %s\ngit merge %s\n# fix the conflicts, then\ngit commit\n```\n\n%s", wt, ref, resume)
	return "", b.String(), nil
}

// RunTests runs testCmd with sh in dir and returns its combined output.
func RunTests(dir, testCmd string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", testCmd)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Tail returns the last n lines of s.
func Tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// resolve returns path with symlinks resolved (macOS /tmp → /private/tmp),
// so it compares equal to what git prints.
func resolve(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	return path
}

// RemoteHead returns the branch a remote's HEAD points at (its default
// branch), asking the remote with `git ls-remote --symref`. It fails if the
// remote can't be read, so it also checks that url is reachable. An empty
// remote has no HEAD branch. sshCommand, if set, is the ssh git uses (to
// offer one account's key only).
func RemoteHead(url, sshCommand string) (string, error) {
	cmd := exec.Command("git", append(sshConfig(sshCommand), "ls-remote", "--symref", url, "HEAD")...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("reading %s: %w: %s", url, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("reading %s: %w", url, err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		// ref: refs/heads/main	HEAD
		if target, ok := strings.CutPrefix(l, "ref: refs/heads/"); ok {
			if branch, _, ok := strings.Cut(target, "\t"); ok {
				return branch, nil
			}
		}
	}
	return "", fmt.Errorf("%s has no default branch (is it empty?)", url)
}

// Clone clones url into dir (which must not exist, or be empty), checking
// out branch. It never prompts for credentials: a remote that needs them
// gets them from sshCommand (an account's key), else from ssh-agent or a
// credential helper. sshCommand is used for the clone only; SetConfig puts
// it in the clone's config for what follows.
func Clone(url, branch, dir, sshCommand string) error {
	cmd := exec.Command("git", append(sshConfig(sshCommand), "clone", "--quiet", "--branch", branch, url, dir)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clone %s: %w: %s", url, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// sshConfig is the -c option that makes one git command use sshCommand.
func sshConfig(sshCommand string) []string {
	if sshCommand == "" {
		return nil
	}
	return []string{"-c", "core.sshCommand=" + sshCommand}
}

// SSHCommand is the ssh git should use to offer only the key in keyFile:
// not the agent's keys, not ~/.ssh's defaults. A forge that maps keys to
// accounts (Tangled's knot) then sees exactly that account.
func SSHCommand(keyFile string) string {
	return "ssh -i '" + strings.ReplaceAll(keyFile, "'", `'\''`) + "' -o IdentitiesOnly=yes -o IdentityAgent=none"
}

// SetConfig sets key to value in the repo at dir (its .git/config, which
// its worktrees share).
func SetConfig(dir, key, value string) error {
	_, err := Run(dir, "config", "--local", key, value)
	return err
}

// UnsetConfig removes key from the repo at dir's config, if it is set.
func UnsetConfig(dir, key string) error {
	if _, err := Run(dir, "config", "--local", "--get", key); err != nil {
		return nil // not set
	}
	_, err := Run(dir, "config", "--local", "--unset-all", key)
	return err
}
