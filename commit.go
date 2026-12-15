package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const defaultBase = "main"

// commitItem merges an accepted item's branch into the base branch (main, or
// `base:` from the frontmatter) in the repo's main checkout, then removes the
// item's worktree and deletes its branch. On success the item moves to
// A-done/; if the merge can't go ahead safely, it gets a "Blocked" note and
// moves to 9-blocked/. No agent is involved.
//
// The merge happens in your own checkout, so it must be on the base branch
// with no uncommitted changes to tracked files. Conflicts abort the merge.
func (q queue) commitItem(name string) (err error) {
	item := filepath.Join(q.accepted, name)
	defer func() {
		if err == nil {
			return
		}
		body := fmt.Sprintf("tick could not merge this item: %v\n\nFix it, then move this file back to 8-commit/.", err)
		if apErr := appendSection(item, "Blocked", body); apErr != nil {
			err = fmt.Errorf("%w (and could not append note: %v)", err, apErr)
		}
		if mvErr := os.Rename(item, filepath.Join(q.mergeBlocked, name)); mvErr != nil {
			err = fmt.Errorf("%w (and could not move to blocked: %v)", err, mvErr)
		}
		fmt.Fprintf(os.Stderr, "tick: BLOCKED %s: %v\n", name, err)
	}()

	fm, err := frontmatter(item)
	if err != nil {
		return err
	}
	repo, err := repoFor(item)
	if err != nil {
		return err
	}
	base := fm["base"]
	if base == "" {
		base = defaultBase
	}
	top, err := git(repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	slug := slugFor(name)
	branch := "orange/" + slug
	wt, err := worktreePath(repo, slug)
	if err != nil {
		return err
	}

	if _, err := git(top, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("branch %s does not exist", branch)
	}

	// Don't lose work: uncommitted changes in the worktree block the merge.
	_, statErr := os.Stat(wt)
	haveWorktree := statErr == nil
	if haveWorktree {
		dirty, err := git(wt, "status", "--porcelain")
		if err != nil {
			return err
		}
		if dirty != "" {
			return fmt.Errorf("worktree %s has uncommitted changes:\n\n```text\n%s\n```\n\nCommit or discard them there first", wt, dirty)
		}
	}

	// Your checkout must be on the base branch, with tracked files clean.
	// (Untracked files are fine; git refuses the merge if it would overwrite one.)
	current, err := git(top, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || current != base {
		return fmt.Errorf("main checkout %s is on %q, not %q; check out %s there first", top, current, base, base)
	}
	dirty, err := git(top, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if dirty != "" {
		return fmt.Errorf("main checkout %s has uncommitted changes:\n\n```text\n%s\n```", top, dirty)
	}

	fmt.Printf("tick: merging %s (%s into %s in %s)\n", name, branch, base, top)
	msg := fmt.Sprintf("Merge %s", branch)
	merge := exec.Command("git", "-C", top, "merge", "--no-ff", "--no-edit", "-m", msg, branch)
	if out, err := merge.CombinedOutput(); err != nil {
		abortErr := exec.Command("git", "-C", top, "merge", "--abort").Run()
		note := "the merge was aborted; main is unchanged"
		if abortErr != nil {
			note = fmt.Sprintf("`git merge --abort` also failed (%v); check %s by hand", abortErr, top)
		}
		return fmt.Errorf("merging %s into %s failed (%s):\n\n```text\n%s\n```", branch, base, note, tail(string(out), 40))
	}
	sha, err := git(top, "rev-parse", "--short", "HEAD")
	if err != nil {
		return err
	}

	// From here the merge is done; cleanup problems are reported, not undone.
	var notes []string
	if haveWorktree {
		if _, err := git(top, "worktree", "remove", wt); err != nil {
			notes = append(notes, fmt.Sprintf("Could not remove worktree `%s`: %v", wt, err))
		} else {
			notes = append(notes, fmt.Sprintf("Removed worktree `%s`.", wt))
		}
	}
	if _, err := git(top, "branch", "-d", branch); err != nil {
		notes = append(notes, fmt.Sprintf("Could not delete branch `%s`: %v", branch, err))
	} else {
		notes = append(notes, fmt.Sprintf("Deleted branch `%s`.", branch))
	}

	body := fmt.Sprintf("Merged `%s` into `%s` in `%s` (merge commit `%s`).\n\n%s", branch, base, top, sha, strings.Join(notes, "\n"))
	if err := appendSection(item, "Merged", body); err != nil {
		return err
	}
	if err := os.Rename(item, filepath.Join(q.done, name)); err != nil {
		return err
	}
	fmt.Printf("tick: merged %s  (%s into %s, commit %s)\n", name, branch, base, sha)
	// The merge succeeded, so the item stays done; incomplete cleanup is
	// only a warning (also recorded in the Merged note).
	for _, n := range notes {
		if strings.HasPrefix(n, "Could not") {
			fmt.Fprintf(os.Stderr, "tick: WARNING %s: %s\n", name, n)
		}
	}
	return nil
}
