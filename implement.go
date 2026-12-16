package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"orange/internal/agent"
)

// Built-in tools the implementer may have. Bash is limited by permission
// rules to the item's test command, rm, mv and mkdir; everything else is
// denied by dontAsk.
var implementTools = []string{"Read", "Grep", "Glob", "Edit", "Write", "Bash"}

// --json-schema adds this tool; the init check must allow it.
const structuredOutputTool = "StructuredOutput"

const testTimeout = 30 * time.Minute

const defaultImplementPrompt = `You are an implementation agent working in a git worktree of a repository.
The work item below contains a request and an approved plan. It may be
followed by feedback, earlier "Blocked" notes, and answers to them.

Implement the latest plan, taking any feedback and answers into account. The
worktree may already contain work from an earlier run: continue from its
current state rather than starting over.

- Make the code changes, and add or update tests, as the plan describes.
- Run the test command (given at the end) to check your work, and fix failures.
- The only shell commands you can run are the test command, and rm, mv and
  mkdir to delete, move or rename files and create directories inside this
  worktree. Don't use git: your changes (deletions and renames included) are
  committed for you when you report "done".
- Stay within the plan. If you reach a decision the plan doesn't cover, a
  question only a human can answer, or something that stops you (the plan
  doesn't match the code, a missing dependency, a failure you can't fix),
  stop and report status "blocked" with specific questions. Don't guess on
  decisions that matter.

When finished, report status "done" with a short summary of what changed and
a one-line commit message.
`

const implementSchema = `{
  "type": "object",
  "properties": {
    "status": {"enum": ["done", "blocked"]},
    "summary": {"type": "string", "description": "What you changed, or why you are blocked"},
    "questions": {"type": "array", "items": {"type": "string"}, "description": "Questions for the human, when blocked"},
    "commit_message": {"type": "string", "description": "One-line commit message, when done"}
  },
  "required": ["status", "summary"]
}`

type implementResult struct {
	Status        string   `json:"status"`
	Summary       string   `json:"summary"`
	Questions     []string `json:"questions"`
	CommitMessage string   `json:"commit_message"`
}

// implementItem implements one claimed item in its own worktree. On success
// it commits on the item's branch and moves the item to build-review. If the
// agent reports it is blocked, or anything fails, it appends a "Blocked"
// section and moves the item to build-blocked, returning an error.
func (q queue) implementItem(item, prompt, budget string) (err error) {
	name := filepath.Base(item)
	var (
		logPath, wt, branch, slug string
		blockedBody               string // set when the agent reports blocked, or on a merge conflict
		blockedHeading            = "Blocked"
	)
	defer func() {
		if err == nil {
			return
		}
		body := blockedBody
		if body == "" {
			body = fmt.Sprintf("tick could not finish this run: %v", err)
		}
		if wt != "" {
			// Keep worktrees clean between runs, so the next run can merge
			// the base branch in. Nothing is lost; it's all on the branch.
			if sha, wipErr := wipCommit(wt, slug); wipErr != nil {
				body += fmt.Sprintf("\n\nCould not commit the work in progress: %v", wipErr)
			} else if sha != "" {
				body += fmt.Sprintf("\n\nWork in progress was committed on the branch as `%s` (`wip: %s`).", sha, slug)
			}
			body += fmt.Sprintf("\n\nWorktree: `%s` (branch `%s`)", wt, branch)
		}
		if logPath != "" {
			body += fmt.Sprintf("\nLog: `%s`", logPath)
		}
		if apErr := appendSection(item, blockedHeading, body); apErr != nil {
			err = fmt.Errorf("%w (and could not append note: %v)", err, apErr)
		}
		if _, mvErr := q.fire(item, "blocked"); mvErr != nil {
			err = fmt.Errorf("%w (and could not move to blocked: %v)", err, mvErr)
		}
		fmt.Fprintf(os.Stderr, "BLOCKED %s: %v\n", name, err)
	}()

	fm, err := frontmatter(item)
	if err != nil {
		return err
	}
	repo, err := repoFor(item, q.defaultRepo())
	if err != nil {
		return err
	}
	testCmd := fm["test"]
	if testCmd == "" {
		return errors.New("no 'test:' in frontmatter (the command that runs the tests)")
	}

	base := fm["base"]
	if base == "" {
		base = defaultBase
	}

	slug = slugFor(name)
	branch = "orange/" + slug
	path, err := worktreePath(repo, slug)
	if err != nil {
		return err
	}
	if err := ensureWorktree(repo, path, branch); err != nil {
		return err
	}
	wt = path

	// Leftover uncommitted work (from before tick made WIP commits, or edits
	// made by hand in the worktree) would stop the base branch merging in.
	if sha, err := wipCommit(wt, slug); err != nil {
		return fmt.Errorf("committing leftover changes in the worktree: %w", err)
	} else if sha != "" {
		fmt.Printf("committed leftover changes in %s as %s (wip: %s)\n", wt, sha, slug)
	}

	// Bring the branch up to date with the base before the agent starts. On
	// a first run this is a fast-forward. A conflict means concurrent work
	// collided: the merge is aborted and a human looks at it.
	synced, conflict, err := syncWithBase(wt, base, branch, "retry")
	if err != nil {
		return err
	}
	if conflict != "" {
		blockedHeading = "Merge conflict"
		blockedBody = conflict
		return fmt.Errorf("merging %s into %s conflicts; the agent did not run", base, branch)
	}
	if synced != "" {
		fmt.Println(synced)
	}

	logPath = logPathFor(q.logDir, name, "implement")
	fmt.Printf("implementing %s in %s (branch %s)\n", name, wt, branch)

	// Tripwires: the main checkout must not change, and the agent must not
	// commit (tick does that).
	repoBefore, err := git(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	headBefore, err := git(wt, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	// rm, mv and mkdir are for deleting, moving and renaming files and
	// creating directories. Claude Code's path checks deny them outside the
	// working directory (the worktree), which tick's tripwires also watch.
	allowed := []string{"Read", "Grep", "Glob", "Edit", "Write", fmt.Sprintf("Bash(%s:*)", testCmd), "Bash(rm:*)", "Bash(mv:*)", "Bash(mkdir:*)"}
	ev, runErr := agent.Run{
		Dir:       wt,
		Stdin:     item,
		Prompt:    prompt + "\nThe test command for this repository is:\n\n    " + testCmd + "\n",
		LogPath:   logPath,
		Tools:     implementTools,
		InitExtra: []string{structuredOutputTool},
		Allowed:   allowed,
		MaxTurns:  "150",
		Extra:     []string{"--json-schema", implementSchema, "--max-budget-usd", budget},
	}.Start()

	repoAfter, err := git(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	if repoBefore != repoAfter {
		return fmt.Errorf("main checkout %s changed during implementation:\nbefore:\n%s\nafter:\n%s", repo, repoBefore, repoAfter)
	}
	headAfter, err := git(wt, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if headBefore != headAfter {
		return errors.New("the agent moved HEAD in the worktree (it must not commit)")
	}
	if runErr != nil {
		return runErr
	}

	var res implementResult
	if err := json.Unmarshal(ev.StructuredOutput, &res); err != nil {
		return fmt.Errorf("could not read the agent's structured result: %w", err)
	}

	if res.Status != "done" {
		blockedBody = res.Summary
		if len(res.Questions) > 0 {
			blockedBody += "\n\nQuestions:\n"
			for _, qn := range res.Questions {
				blockedBody += "\n- " + qn
			}
		}
		blockedBody += "\n\nAnswer below, then add `tx: retry` at the end of this file."
		return errors.New("agent reported it is blocked")
	}

	// Stage the agent's work before tick's own test run, so files the test
	// run creates (caches, build output) aren't committed with it.
	if _, err := git(wt, "add", "-A"); err != nil {
		return err
	}
	files, err := git(wt, "diff", "--cached", "--name-status")
	if err != nil {
		return err
	}
	// No new changes is fine if the work is already on the branch (a WIP
	// commit from an earlier run). It's only wrong if the branch has nothing
	// compared to the base.
	newWork := files != ""
	if !newWork {
		if exec.Command("git", "-C", wt, "diff", "--quiet", base, "HEAD").Run() == nil {
			return fmt.Errorf("agent reported done, but the branch has no changes compared to %s", base)
		}
	}
	// Tests are a hard gate, run by tick, not trusted from the agent.
	if out, err := runTests(wt, testCmd); err != nil {
		return fmt.Errorf("agent reported done, but `%s` failed: %v\n\n```text\n%s\n```", testCmd, err, tail(out, 60))
	}

	msg := strings.TrimSpace(res.CommitMessage)
	if msg == "" {
		msg = "orange: " + slug
	}
	var committed string
	if newWork {
		if _, err := git(wt, "commit", "-q", "-m", msg); err != nil {
			return err
		}
		sha, err := git(wt, "rev-parse", "--short", "HEAD")
		if err != nil {
			return err
		}
		committed = fmt.Sprintf("Committed `%s` on branch `%s`.\n\nChanged in this run:\n\n```text\n%s\n```", sha, branch, files)
	} else {
		sha, err := git(wt, "rev-parse", "--short", "HEAD")
		if err != nil {
			return err
		}
		committed = fmt.Sprintf("No new changes in this run: the work was already on branch `%s` (at `%s`), so nothing new was committed.", branch, sha)
	}
	// Everything the branch changes, listed after this run's commit.
	branchFiles, err := git(wt, "diff", "--name-status", base, "HEAD")
	if err != nil {
		return err
	}
	// Only worth showing when earlier runs left work on the branch too;
	// otherwise it repeats "Changed in this run".
	if branchFiles != files {
		committed += fmt.Sprintf("\n\nBranch compared to `%s`:\n\n```text\n%s\n```", base, branchFiles)
	}
	// The merge stage uses this line as the squash commit's subject.
	committed = "Commit message: " + msg + "\n\n" + committed

	// A reviewable patch of the whole branch. Failing to write it doesn't
	// block the item: the work is committed and tested, and the worktree is
	// still there to look at.
	diffPath := diffPathFor(q.logDir, name)
	diffLink := "`" + diffPath + "`"
	if err := writeBranchDiff(wt, base, diffPath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write the diff for %s: %v\n", name, err)
		diffLink = fmt.Sprintf("(could not write: %v)", err)
	}

	body := fmt.Sprintf("%s\n\n%s\n\nWorktree: `%s`\nTests: `%s` passed\nCost: $%.2f\nLog: `%s`\nDiff: %s",
		strings.TrimSpace(res.Summary), committed, wt, testCmd, ev.TotalCostUSD, logPath, diffLink)
	if err := appendSection(item, "Implemented", body); err != nil {
		return err
	}
	if _, err := q.fire(item, "done"); err != nil {
		return err
	}
	fmt.Printf("implemented %s  (branch %s)\n", name, branch)
	return nil
}

// writeBranchDiff saves `git diff <base> HEAD` in the worktree to path (the
// same range as the branch's file list). It runs git directly rather than
// through git(), which trims the patch's trailing newline. Binary files show
// as "Binary files differ": the diff is for reading, not applying. Nothing is
// written if git fails.
func writeBranchDiff(wt, base, path string) error {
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

// Worktrees live inside the target repo, in this directory at its top level.
// The leading dot keeps most test runners and build tools out of it.
const worktreesDirName = ".worktrees"

// worktreePath returns <repo top level>/.worktrees/<slug>, and makes sure
// the repo's local exclude file ignores .worktrees/ (that file is never
// committed), so the worktrees don't show up in the main checkout's status.
func worktreePath(repo, slug string) (string, error) {
	top, err := git(repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	exclude, err := git(repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return "", err
	}
	if err := ensureLine(exclude, "/"+worktreesDirName+"/"); err != nil {
		return "", fmt.Errorf("adding %s to %s: %w", worktreesDirName, exclude, err)
	}
	return filepath.Join(top, worktreesDirName, slug), nil
}

// ensureLine appends line to the file (creating it) unless it's already there.
func ensureLine(path, line string) error {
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

// wipCommit commits any uncommitted changes in the worktree as "wip: <slug>"
// and returns the short sha, or "" if there was nothing to commit.
func wipCommit(wt, slug string) (string, error) {
	dirty, err := git(wt, "status", "--porcelain")
	if err != nil || dirty == "" {
		return "", err
	}
	if _, err := git(wt, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := git(wt, "commit", "-q", "-m", "wip: "+slug); err != nil {
		return "", err
	}
	return git(wt, "rev-parse", "--short", "HEAD")
}

// syncWithBase merges the base branch into the worktree's branch if the
// branch is behind it. It returns a description of what it merged (or ""
// if already up to date). On a conflict it aborts the merge, leaving the
// worktree as it was, and returns a markdown note for the human instead,
// ending with the event (retry) that sends the item back.
func syncWithBase(wt, base, branch, retry string) (merged, conflict string, err error) {
	if _, err := git(wt, "rev-parse", "--verify", "--quiet", "refs/heads/"+base); err != nil {
		return "", "", fmt.Errorf("base branch %q does not exist (set `base:` in the frontmatter)", base)
	}
	if exec.Command("git", "-C", wt, "merge-base", "--is-ancestor", base, "HEAD").Run() == nil {
		return "", "", nil // already contains everything on base
	}
	commits, err := git(wt, "log", "--oneline", "-n", "20", "HEAD.."+base)
	if err != nil {
		return "", "", err
	}
	n := len(strings.Split(commits, "\n"))

	msg := fmt.Sprintf("Merge %s into %s", base, branch)
	out, mergeErr := exec.Command("git", "-C", wt, "merge", "--no-edit", "-m", msg, base).CombinedOutput()
	if mergeErr == nil {
		return fmt.Sprintf("merged %d commit(s) from %s into %s", n, base, branch), "", nil
	}

	files, _ := git(wt, "diff", "--name-only", "--diff-filter=U")
	if abortErr := exec.Command("git", "-C", wt, "merge", "--abort").Run(); abortErr != nil {
		return "", "", fmt.Errorf("merging %s failed, and `git merge --abort` also failed (%v); check %s by hand:\n\n```text\n%s\n```", base, abortErr, wt, tail(string(out), 40))
	}
	if files == "" { // failed for a reason other than conflicts
		return "", "", fmt.Errorf("merging %s into %s failed (aborted):\n\n```text\n%s\n```", base, branch, tail(string(out), 40))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "`%s` has moved on since this branch was made, and merging it into `%s` conflicts in:\n\n", base, branch)
	for _, f := range strings.Split(files, "\n") {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	fmt.Fprintf(&b, "\nCommits on `%s` not yet on the branch (newest first, up to 20):\n\n```text\n%s\n```\n\n", base, commits)
	fmt.Fprintf(&b, "tick aborted the merge, so the worktree is as it was and the agent did not run. To resolve it:\n\n")
	fmt.Fprintf(&b, "```sh\ncd %s\ngit merge %s\n# fix the conflicts, then\ngit commit\n```\n\nThen add `tx: %s` at the end of this file.", wt, base, retry)
	return "", b.String(), nil
}

// ensureWorktree reuses the item's worktree if it exists (a resumed item),
// else creates it on the item's branch, creating the branch from the repo's
// HEAD if needed.
func ensureWorktree(repo, wt, branch string) error {
	if _, err := os.Stat(wt); err == nil {
		if top, err := git(wt, "rev-parse", "--show-toplevel"); err != nil || top != resolve(wt) {
			return fmt.Errorf("%s exists but is not a git worktree", wt)
		}
		return nil
	}
	if _, err := git(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err := git(repo, "worktree", "add", "-q", wt, branch)
		return err
	}
	_, err := git(repo, "worktree", "add", "-q", "-b", branch, wt, "HEAD")
	return err
}

func runTests(dir, testCmd string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", testCmd)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var nonSlug = regexp.MustCompile(`[^a-z0-9._-]+`)

// slugFor turns an item filename into a branch- and directory-safe name.
func slugFor(name string) string {
	s := nonSlug.ReplaceAllString(strings.ToLower(strings.TrimSuffix(name, ".md")), "-")
	return strings.Trim(s, "-.")
}

// shortSlug is slugFor(text) cut to at most max characters at a word
// boundary.
func shortSlug(text string, max int) string {
	s := slugFor(text)
	if len(s) > max {
		s = s[:max]
		if i := strings.LastIndex(s, "-"); i > 0 {
			s = s[:i]
		}
		s = strings.TrimRight(s, "-.")
	}
	return s
}

func tail(s string, n int) string {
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
