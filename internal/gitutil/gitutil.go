// Package gitutil runs git and manages the worktrees orange works in; it
// knows nothing about queue items.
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

// WriteBranchDiff saves `git diff <base> HEAD` in the worktree to path (the
// same range as the branch's file list). It runs git directly rather than
// through Run, which trims the patch's trailing newline. Binary files show
// as "Binary files differ": the diff is for reading, not applying. Nothing is
// written if git fails.
func WriteBranchDiff(wt, base, path string) error {
	out, err := exec.Command("git", "-C", wt, "diff", "--no-color", "--no-ext-diff", base, "HEAD").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("git diff %s HEAD: %w: %s", base, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return fmt.Errorf("git diff %s HEAD: %w", base, err)
	}
	return os.WriteFile(path, out, 0o644)
}

// WorktreesDirName is the directory, at the top level of the target repo,
// that worktrees live in. The leading dot keeps most test runners and build
// tools out of it.
const WorktreesDirName = ".worktrees"

// WorktreePath returns <repo top level>/.worktrees/<slug>, and makes sure
// the repo's local exclude file ignores .worktrees/ (that file is never
// committed), so the worktrees don't show up in the main checkout's status.
func WorktreePath(repo, slug string) (string, error) {
	top, err := Run(repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	exclude, err := Run(repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return "", err
	}
	if err := EnsureLine(exclude, "/"+WorktreesDirName+"/"); err != nil {
		return "", fmt.Errorf("adding %s to %s: %w", WorktreesDirName, exclude, err)
	}
	return filepath.Join(top, WorktreesDirName, slug), nil
}

// EnsureLine appends line to the file (creating it) unless it's already there.
func EnsureLine(path, line string) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	prefix := ""
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		prefix = "\n"
	}
	_, err = fmt.Fprintf(f, "%s%s\n", prefix, line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// WipCommit commits any uncommitted changes in the worktree as "wip: <slug>"
// and returns the short sha, or "" if there was nothing to commit.
func WipCommit(wt, slug string) (string, error) {
	dirty, err := Run(wt, "status", "--porcelain")
	if err != nil || dirty == "" {
		return "", err
	}
	if _, err := Run(wt, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := Run(wt, "commit", "-q", "-m", "wip: "+slug); err != nil {
		return "", err
	}
	return Run(wt, "rev-parse", "--short", "HEAD")
}

// SyncWithBase merges the local base branch into the worktree's branch, as
// SyncWithRef does, for the legacy queue: a conflict note ends with adding
// "/<retry>" to the item.
func SyncWithBase(wt, base, branch, retry string) (merged, conflict string, err error) {
	if _, err := Run(wt, "rev-parse", "--verify", "--quiet", "refs/heads/"+base); err != nil {
		return "", "", fmt.Errorf("base branch %q does not exist (set `base:` in the frontmatter)", base)
	}
	return SyncWithRef(wt, base, branch, fmt.Sprintf("Then add `/%s` at the end of this file.", retry))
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

// EnsureWorktree reuses the item's worktree if it exists (a resumed item),
// else creates it on the item's branch, creating the branch from the repo's
// HEAD if needed.
func EnsureWorktree(repo, wt, branch string) error {
	if _, err := os.Stat(wt); err == nil {
		if top, err := Run(wt, "rev-parse", "--show-toplevel"); err != nil || top != resolve(wt) {
			return fmt.Errorf("%s exists but is not a git worktree", wt)
		}
		return nil
	}
	if _, err := Run(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err := Run(repo, "worktree", "add", "-q", wt, branch)
		return err
	}
	_, err := Run(repo, "worktree", "add", "-q", "-b", branch, wt, "HEAD")
	return err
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
// remote has no HEAD branch.
func RemoteHead(url string) (string, error) {
	cmd := exec.Command("git", "ls-remote", "--symref", url, "HEAD")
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
// out branch. It never prompts for credentials; a remote that needs them
// must get them from ssh-agent or a credential helper.
func Clone(url, branch, dir string) error {
	cmd := exec.Command("git", "clone", "--quiet", "--branch", branch, url, dir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clone %s: %w: %s", url, err, strings.TrimSpace(string(out)))
	}
	return nil
}
