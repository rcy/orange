package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"orange/internal/gitutil"
	"orange/internal/item"
)

const defaultBase = "main"

// commitItem lands an accepted item on the base branch (main, or `base:` from
// the frontmatter) as a single squashed commit with a clean message, then
// removes the item's worktree and deletes its branch. On success the item
// becomes done and moves to completed/. If it can't go ahead safely, it gets
// a note and moves to merge-blocked. No agent is involved.
//
// Steps:
//  1. Merge the base into the branch, in the worktree (the same sync the
//     implement stage does). A conflict stops here, with a "Merge conflict"
//     note. If the base had moved, run the item's `test:` on the result.
//  2. In your checkout (on the base branch, tracked files clean), squash the
//     branch: `git merge --squash`. Because the branch now contains the base,
//     this can't conflict, and the result is exactly the branch's tree.
//  3. Commit with the implementer's commit message as the subject, its
//     summary as the body, and an Orange-Item trailer.
//  4. Remove the worktree; delete the branch once main's tree is verified
//     to match it (a squash leaves the branch "unmerged" as far as git -d
//     knows, so this uses -D only after that check).
func (q queue) commitItem(itemPath string) (err error) {
	name := filepath.Base(itemPath)
	var (
		blockedHeading = "Blocked"
		blockedBody    string
	)
	defer func() {
		if err == nil {
			return
		}
		body := blockedBody
		if body == "" {
			body = fmt.Sprintf("tick could not merge this item: %v\n\nFix it, then add `tx: retry` at the end of this file.", err)
		}
		if apErr := item.AppendSection(itemPath, blockedHeading, body); apErr != nil {
			err = fmt.Errorf("%w (and could not append note: %v)", err, apErr)
		}
		if _, mvErr := q.fire(itemPath, "blocked"); mvErr != nil {
			err = fmt.Errorf("%w (and could not move to blocked: %v)", err, mvErr)
		}
		fmt.Fprintf(os.Stderr, "BLOCKED %s: %v\n", name, err)
	}()

	fm, err := item.Frontmatter(itemPath)
	if err != nil {
		return err
	}
	repo, err := repoFor(itemPath, q.defaultRepo())
	if err != nil {
		return err
	}
	base := fm["base"]
	if base == "" {
		base = defaultBase
	}
	top, err := gitutil.Run(repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	slug := slugFor(name)
	branch := "orange/" + slug
	wt, err := gitutil.WorktreePath(repo, slug)
	if err != nil {
		return err
	}

	if _, err := gitutil.Run(top, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("branch %s does not exist", branch)
	}

	// Don't lose work: uncommitted changes in the worktree block the merge.
	_, statErr := os.Stat(wt)
	haveWorktree := statErr == nil
	if haveWorktree {
		dirty, err := gitutil.Run(wt, "status", "--porcelain")
		if err != nil {
			return err
		}
		if dirty != "" {
			return fmt.Errorf("worktree %s has uncommitted changes:\n\n```text\n%s\n```\n\nCommit or discard them there first", wt, dirty)
		}
	}

	// Your checkout must be on the base branch, with tracked files clean.
	// (Untracked files are fine; git refuses the merge if it would overwrite one.)
	current, err := gitutil.Run(top, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || current != base {
		return fmt.Errorf("main checkout %s is on %q, not %q; check out %s there first", top, current, base, base)
	}
	dirty, err := gitutil.Run(top, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if dirty != "" {
		return fmt.Errorf("main checkout %s has uncommitted changes:\n\n```text\n%s\n```", top, dirty)
	}

	// 1. Bring the branch up to date with the base, in the worktree.
	if haveWorktree {
		synced, conflict, err := gitutil.SyncWithBase(wt, base, branch, "retry")
		if err != nil {
			return err
		}
		if conflict != "" {
			blockedHeading = "Merge conflict"
			blockedBody = conflict
			return fmt.Errorf("merging %s into %s conflicts", base, branch)
		}
		if synced != "" {
			fmt.Println(synced)
			// This combination of code hasn't been tested yet.
			if testCmd := fm["test"]; testCmd != "" {
				if out, err := gitutil.RunTests(wt, testCmd); err != nil {
					return fmt.Errorf("after merging %s into %s, `%s` failed: %v\n\n```text\n%s\n```", base, branch, testCmd, err, tail(out, 60))
				}
			}
		}
	} else if exec.Command("git", "-C", top, "merge-base", "--is-ancestor", base, branch).Run() != nil {
		return fmt.Errorf("%s is behind %s and has no worktree to bring it up to date in", branch, base)
	}

	// 2. Squash into your checkout.
	fmt.Printf("squashing %s (%s into %s in %s)\n", name, branch, base, top)
	if out, err := exec.Command("git", "-C", top, "merge", "--squash", branch).CombinedOutput(); err != nil {
		undo := "main is unchanged"
		if resetErr := exec.Command("git", "-C", top, "reset", "--merge").Run(); resetErr != nil {
			undo = fmt.Sprintf("`git reset --merge` also failed (%v); check %s by hand", resetErr, top)
		}
		return fmt.Errorf("squashing %s into %s failed (%s):\n\n```text\n%s\n```", branch, base, undo, tail(string(out), 40))
	}
	if exec.Command("git", "-C", top, "diff", "--cached", "--quiet").Run() == nil {
		return fmt.Errorf("%s has no changes compared to %s; nothing to commit", branch, base)
	}

	// 3. Commit with a clean message.
	msg := squashMessage(itemPath, name, slug)
	commit := exec.Command("git", "-C", top, "commit", "-q", "-F", "-")
	commit.Stdin = strings.NewReader(msg)
	if out, err := commit.CombinedOutput(); err != nil {
		undo := "main is unchanged"
		if resetErr := exec.Command("git", "-C", top, "reset", "--merge").Run(); resetErr != nil {
			undo = fmt.Sprintf("`git reset --merge` also failed (%v); check %s by hand", resetErr, top)
		}
		return fmt.Errorf("committing the squash failed (%s):\n\n```text\n%s\n```", undo, tail(string(out), 40))
	}
	sha, err := gitutil.Run(top, "rev-parse", "--short", "HEAD")
	if err != nil {
		return err
	}
	subject, _, _ := strings.Cut(msg, "\n")

	// 4. From here the commit is on main; cleanup problems are reported, not undone.
	var notes []string
	if haveWorktree {
		if _, err := gitutil.Run(top, "worktree", "remove", wt); err != nil {
			notes = append(notes, fmt.Sprintf("Could not remove worktree `%s`: %v", wt, err))
		} else {
			notes = append(notes, fmt.Sprintf("Removed worktree `%s`.", wt))
		}
	}
	if exec.Command("git", "-C", top, "diff", "--quiet", "HEAD", branch).Run() != nil {
		notes = append(notes, fmt.Sprintf("Could not delete branch `%s`: %s's tree doesn't match it, so it was kept for you to check.", branch, base))
	} else if _, err := gitutil.Run(top, "branch", "-D", branch); err != nil {
		notes = append(notes, fmt.Sprintf("Could not delete branch `%s`: %v", branch, err))
	} else {
		notes = append(notes, fmt.Sprintf("Deleted branch `%s` (verified: %s's tree matches it).", branch, base))
	}

	body := fmt.Sprintf("Squashed `%s` into `%s` in `%s` as `%s`: %s\n\n%s", branch, base, top, sha, subject, strings.Join(notes, "\n"))
	if err := item.AppendSection(itemPath, "Merged", body); err != nil {
		return err
	}
	if _, err := q.fire(itemPath, "done"); err != nil {
		return err
	}
	fmt.Printf("merged %s  (squashed %s into %s as %s)\n", name, branch, base, sha)
	// The commit is on main, so the item stays done; incomplete cleanup is
	// only a warning (also recorded in the Merged note).
	for _, n := range notes {
		if strings.HasPrefix(n, "Could not") {
			fmt.Fprintf(os.Stderr, "WARNING %s: %s\n", name, n)
		}
	}
	return nil
}

// squashMessage builds the squash commit message from the item's last
// "## Implemented" section: its "Commit message:" line as the subject, its
// first paragraph (the agent's summary) wrapped as the body, and an
// Orange-Item trailer. It falls back to "orange: <slug>" for the subject.
func squashMessage(itemPath, name, slug string) string {
	subject, summary := "", ""
	if data, err := os.ReadFile(itemPath); err == nil {
		lines := strings.Split(string(data), "\n")
		start := -1
		for i, l := range lines {
			if strings.HasPrefix(l, "## Implemented") {
				start = i + 1
			}
		}
		if start >= 0 {
			var section []string
			for _, l := range lines[start:] {
				if strings.HasPrefix(l, "## ") {
					break
				}
				section = append(section, l)
			}
			var para []string
			ended := false
			for _, l := range section {
				if v, ok := strings.CutPrefix(l, "Commit message: "); ok {
					subject = strings.TrimSpace(v)
					continue
				}
				l = strings.TrimSpace(l)
				switch {
				case ended:
				case l != "":
					para = append(para, l)
				case len(para) > 0:
					ended = true // the summary is the first paragraph
				}
			}
			summary = strings.Join(para, " ")
		}
	}
	if subject == "" {
		subject = "orange: " + slug
	}
	msg := subject + "\n"
	if summary != "" {
		msg += "\n" + wrap(summary, 72) + "\n"
	}
	msg += "\nOrange-Item: " + strings.TrimSuffix(name, ".md") + "\n"
	if fm, err := item.Frontmatter(itemPath); err == nil && fm["parent"] != "" {
		msg += "Orange-Parent: " + fm["parent"] + "\n"
	}
	return msg
}

// wrap word-wraps text to width columns.
func wrap(text string, width int) string {
	var b strings.Builder
	col := 0
	for _, w := range strings.Fields(text) {
		if col > 0 && col+1+len(w) > width {
			b.WriteString("\n")
			col = 0
		} else if col > 0 {
			b.WriteString(" ")
			col++
		}
		b.WriteString(w)
		col += len(w)
	}
	return b.String()
}
