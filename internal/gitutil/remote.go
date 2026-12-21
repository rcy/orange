package gitutil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// These work on the orange service's own clone of a repo (whose origin is
// the repo's remote) and the per-item worktrees made from it. Git never
// prompts: a remote that needs credentials must get them from ssh-agent or
// a credential helper.

// git runs git in dir without prompting, returning trimmed stdout, or an
// error with git's stderr.
func git(dir string, args ...string) (string, error) {
	cmd := gitCommand(append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// Fetch updates the clone's remote-tracking branches from origin, pruning
// branches deleted there.
func Fetch(clone string) error {
	_, err := git(clone, "fetch", "--quiet", "--prune", "origin")
	return err
}

// EnsureWorktreeFrom makes sure worktree wt exists on branch: it reuses wt
// if it's already a worktree; else it adds one on the local branch if that
// exists, else on a new branch from origin's copy of it (the clone lost its
// branch but the remote kept it), else on a new branch from start (such as
// origin/main).
func EnsureWorktreeFrom(clone, wt, branch, start string) error {
	if _, err := os.Stat(wt); err == nil {
		if top, err := Run(wt, "rev-parse", "--show-toplevel"); err != nil || top != resolve(wt) {
			return fmt.Errorf("%s exists but is not a git worktree", wt)
		}
		return nil
	}
	if _, err := Run(clone, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err := git(clone, "worktree", "add", "-q", wt, branch)
		return err
	}
	from := start
	if _, err := Run(clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		from = "origin/" + branch
	}
	_, err := git(clone, "worktree", "add", "-q", "--no-track", "-b", branch, wt, from)
	return err
}

// Push pushes the worktree's branch to origin and returns the pushed
// commit. The branch is orange's alone, so it is forced, but only over what
// orange last saw there (--force-with-lease), never over someone else's
// push.
func Push(wt, branch string) (string, error) {
	head, err := Run(wt, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if _, err := git(wt, "push", "--quiet", "--force-with-lease", "origin", "HEAD:refs/heads/"+branch); err != nil {
		return "", err
	}
	return head, nil
}

// MergeBase returns the best common ancestor of a and b.
func MergeBase(dir, a, b string) (string, error) {
	return Run(dir, "merge-base", a, b)
}

// IsMerged reports whether the work on a pushed branch (head, made from
// base) has landed on baseRef (such as origin/main), and how:
//
//   - "merged": head is an ancestor of baseRef (a merge commit or a
//     fast-forward);
//   - "applied": the branch's changes are in baseRef though its commits
//     aren't (a squash merge, a rebase, or a forge applying the branch as a
//     patch, which all make new commits): either every file the branch
//     changed has the same content on baseRef as at head, or, when others
//     have since changed those files too, the branch's diff (base..head)
//     applies to baseRef in reverse, which means it is there.
//
// "applied" is a judgement, not proof: it can also be true if the same
// change was made separately. A branch that changed nothing is never
// merged.
func IsMerged(clone, head, base, baseRef string) (bool, string, error) {
	if gitCommand("-C", clone, "merge-base", "--is-ancestor", head, baseRef).Run() == nil {
		return true, "merged", nil
	}
	files, err := Run(clone, "diff", "--name-only", "--no-renames", base, head)
	if err != nil {
		return false, "", err
	}
	if files == "" {
		return false, "", nil
	}
	args := append([]string{"-C", clone, "diff", "--quiet", "--no-renames", head, baseRef, "--"}, strings.Split(files, "\n")...)
	switch err := gitCommand(args...).Run(); {
	case err == nil:
		return true, "applied", nil
	case !isExit(err, 1):
		return false, "", fmt.Errorf("git diff %s %s: %w", head, baseRef, err)
	}
	// The files differ: maybe others changed them too since. Is the branch's
	// diff in baseRef anyway?
	in, err := patchIn(clone, base, head, baseRef)
	if err != nil {
		return false, "", err
	}
	if in {
		return true, "applied", nil
	}
	return false, "", nil
}

// patchIn reports whether the diff base..head is in ref: whether it
// applies in reverse to ref's tree. It works in a throwaway index, so no
// files are touched.
func patchIn(clone, base, head, ref string) (bool, error) {
	dir, err := os.MkdirTemp("", "orange-index-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	env := append(safeEnv(), "GIT_INDEX_FILE="+filepath.Join(dir, "index"))
	read := gitCommand("-C", clone, "read-tree", ref)
	read.Env = env
	if out, err := read.CombinedOutput(); err != nil {
		return false, fmt.Errorf("git read-tree %s: %w: %s", ref, err, strings.TrimSpace(string(out)))
	}
	diff, err := gitCommand("-C", clone, "diff", "--binary", "--no-renames", base, head).Output()
	if err != nil {
		return false, fmt.Errorf("git diff %s %s: %w", base, head, err)
	}
	apply := gitCommand("-C", clone, "apply", "--cached", "--reverse", "--check")
	apply.Env = env
	apply.Stdin = bytes.NewReader(diff)
	switch err := apply.Run(); {
	case err == nil:
		return true, nil
	case isExit(err, 1):
		return false, nil // doesn't apply: not (all) there
	default:
		return false, fmt.Errorf("git apply --reverse --check: %w", err)
	}
}

func isExit(err error, code int) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == code
}

// Cleanup removes a merged item's worktree and local branch, and deletes
// the branch on origin if it still points at head (so a push made since
// isn't lost). Fetch first, so the clone knows whether the remote still has
// the branch (forges often delete it on merge). It does what it can and returns a note per step: problems
// are reported, not returned, since the work has already landed.
func Cleanup(clone, wt, branch, head string) []string {
	var notes []string
	if _, err := os.Stat(wt); err == nil {
		if _, err := git(clone, "worktree", "remove", "--force", wt); err != nil {
			notes = append(notes, fmt.Sprintf("Could not remove the worktree `%s`: %v", wt, err))
		} else {
			notes = append(notes, fmt.Sprintf("Removed the worktree `%s`.", wt))
		}
	}
	if _, err := Run(clone, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if _, err := git(clone, "branch", "-D", branch); err != nil {
			notes = append(notes, fmt.Sprintf("Could not delete the local branch `%s`: %v", branch, err))
		}
	}
	if _, err := Run(clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err != nil {
		notes = append(notes, fmt.Sprintf("`%s` was already gone from the remote.", branch))
	} else if _, err := git(clone, "push", "--quiet", "--force-with-lease=refs/heads/"+branch+":"+head, "origin", ":refs/heads/"+branch); err != nil {
		notes = append(notes, fmt.Sprintf("Kept `%s` on the remote: %v", branch, err))
	} else {
		notes = append(notes, fmt.Sprintf("Deleted `%s` on the remote.", branch))
	}
	return notes
}

// PushCheck checks that the clone may push to origin, without pushing
// anything: a dry-run push of HEAD to a throwaway branch, which still
// connects to the remote's receive side, where a forge checks who is
// pushing. It returns the remote's refusal, if any.
func PushCheck(clone string) error {
	_, err := git(clone, "push", "--dry-run", "--quiet", "origin", "HEAD:refs/heads/orange/push-check")
	return err
}

// IsEmpty reports whether the remote at url exists but has no refs (a
// repo just created, before anything was pushed). An error means it
// couldn't be read at all (missing, or not allowed).
func IsEmpty(url, sshCommand string) (bool, error) {
	cmd := gitCommand(append(sshConfig(sshCommand), "ls-remote", url)...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return false, fmt.Errorf("reading %s: %w: %s", url, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return false, fmt.Errorf("reading %s: %w", url, err)
	}
	return strings.TrimSpace(string(out)) == "", nil
}

// Start gives an empty remote its first branch: in dir (a new, empty
// directory) it makes a repo whose origin is url, commits an empty first
// commit on branch as name (also the email: an account handle), and
// pushes it. dir is then a clone of the remote like any other.
func Start(dir, url, branch, sshCommand, name, message string) error {
	steps := [][]string{
		{"init", "-q", "-b", branch},
		{"remote", "add", "origin", url},
		{"-c", "user.name=" + name, "-c", "user.email=" + name, "commit", "-q", "--allow-empty", "-m", message},
		append(append(sshConfig(sshCommand), "push", "-q", "-u", "origin"), branch),
		{"fetch", "-q", "origin"},
	}
	for i, args := range steps {
		if i == len(steps)-1 {
			args = append(sshConfig(sshCommand), args...)
		}
		out, err := gitCommand(append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// Conflicts reports the files that would conflict if ref were merged into
// head, without touching any worktree (git merge-tree): none if it would
// merge cleanly.
func Conflicts(dir, ref, head string) ([]string, error) {
	out, err := gitCommand("-C", dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", ref, head).Output()
	if err == nil {
		return nil, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		return nil, fmt.Errorf("git merge-tree %s %s: %w: %s", ref, head, err, exitStderr(err))
	}
	// Exit 1: conflicts. The first line is the tree, then the files.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	var files []string
	for _, l := range lines[1:] {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(files, l) {
			files = append(files, l)
		}
	}
	return files, nil
}

// StartMerge merges ref into the worktree's branch, leaving any conflicts
// in place for someone to resolve. It returns the conflicted files; none
// means the merge is done (committed) or there was nothing to merge.
func StartMerge(wt, ref, message string) ([]string, error) {
	if gitCommand("-C", wt, "merge-base", "--is-ancestor", ref, "HEAD").Run() == nil {
		return nil, nil
	}
	out, err := gitCommand("-C", wt, "merge", "--no-edit", "-m", message, ref).CombinedOutput()
	if err == nil {
		return nil, nil
	}
	files, _ := Run(wt, "diff", "--name-only", "--diff-filter=U")
	if files == "" {
		gitCommand("-C", wt, "merge", "--abort").Run()
		return nil, fmt.Errorf("merging %s failed (aborted):\n\n```text\n%s\n```", ref, Tail(string(out), 40))
	}
	return strings.Split(files, "\n"), nil
}

// Merging reports whether a merge is in progress in the worktree.
func Merging(wt string) bool {
	return gitCommand("-C", wt, "rev-parse", "--verify", "--quiet", "MERGE_HEAD").Run() == nil
}

func exitStderr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}
