package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"orange/internal/agent"
	"orange/internal/gitutil"
	"orange/internal/item"
)

// Built-in tools the implementer may have. Bash is limited by permission
// rules to the item's test command, rm, mv and mkdir; everything else is
// denied by dontAsk.
var implementTools = []string{"Read", "Grep", "Glob", "Edit", "Write", "Bash"}

// --json-schema adds this tool; the init check must allow it.
const structuredOutputTool = "StructuredOutput"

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
func (q queue) implementItem(itemPath, prompt, budget string) (err error) {
	name := filepath.Base(itemPath)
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
			if sha, wipErr := gitutil.WipCommit(wt, slug); wipErr != nil {
				body += fmt.Sprintf("\n\nCould not commit the work in progress: %v", wipErr)
			} else if sha != "" {
				body += fmt.Sprintf("\n\nWork in progress was committed on the branch as `%s` (`wip: %s`).", sha, slug)
			}
			body += fmt.Sprintf("\n\nWorktree: `%s` (branch `%s`)", wt, branch)
		}
		if logPath != "" {
			body += fmt.Sprintf("\nLog: `%s`", logPath)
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
	path, err := gitutil.WorktreePath(repo, slug)
	if err != nil {
		return err
	}
	if err := gitutil.EnsureWorktree(repo, path, branch); err != nil {
		return err
	}
	wt = path

	// Leftover uncommitted work (from before tick made WIP commits, or edits
	// made by hand in the worktree) would stop the base branch merging in.
	if sha, err := gitutil.WipCommit(wt, slug); err != nil {
		return fmt.Errorf("committing leftover changes in the worktree: %w", err)
	} else if sha != "" {
		fmt.Printf("committed leftover changes in %s as %s (wip: %s)\n", wt, sha, slug)
	}

	// Bring the branch up to date with the base before the agent starts. On
	// a first run this is a fast-forward. A conflict means concurrent work
	// collided: the merge is aborted and a human looks at it.
	synced, conflict, err := gitutil.SyncWithBase(wt, base, branch, "retry")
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

	logPath = item.LogPathFor(q.logDir, name, "implement")
	fmt.Printf("implementing %s in %s (branch %s)\n", name, wt, branch)

	// Tripwires: the main checkout must not change, and the agent must not
	// commit (tick does that).
	repoBefore, err := gitutil.Run(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	headBefore, err := gitutil.Run(wt, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	// rm, mv and mkdir are for deleting, moving and renaming files and
	// creating directories. Claude Code's path checks deny them outside the
	// working directory (the worktree), which tick's tripwires also watch.
	allowed := []string{"Read", "Grep", "Glob", "Edit", "Write", fmt.Sprintf("Bash(%s:*)", testCmd), "Bash(rm:*)", "Bash(mv:*)", "Bash(mkdir:*)"}
	ev, runErr := agent.Run{
		Dir:       wt,
		Stdin:     itemPath,
		Prompt:    prompt + "\nThe test command for this repository is:\n\n    " + testCmd + "\n",
		LogPath:   logPath,
		Tools:     implementTools,
		InitExtra: []string{structuredOutputTool},
		Allowed:   allowed,
		MaxTurns:  "150",
		Extra:     []string{"--json-schema", implementSchema, "--max-budget-usd", budget},
	}.Start()

	repoAfter, err := gitutil.Run(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	if repoBefore != repoAfter {
		return fmt.Errorf("main checkout %s changed during implementation:\nbefore:\n%s\nafter:\n%s", repo, repoBefore, repoAfter)
	}
	headAfter, err := gitutil.Run(wt, "rev-parse", "HEAD")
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
	if _, err := gitutil.Run(wt, "add", "-A"); err != nil {
		return err
	}
	files, err := gitutil.Run(wt, "diff", "--cached", "--name-status")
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
	if out, err := gitutil.RunTests(wt, testCmd); err != nil {
		return fmt.Errorf("agent reported done, but `%s` failed: %v\n\n```text\n%s\n```", testCmd, err, tail(out, 60))
	}

	msg := strings.TrimSpace(res.CommitMessage)
	if msg == "" {
		msg = "orange: " + slug
	}
	var committed string
	if newWork {
		if _, err := gitutil.Run(wt, "commit", "-q", "-m", msg); err != nil {
			return err
		}
		sha, err := gitutil.Run(wt, "rev-parse", "--short", "HEAD")
		if err != nil {
			return err
		}
		committed = fmt.Sprintf("Committed `%s` on branch `%s`.\n\nChanged in this run:\n\n```text\n%s\n```", sha, branch, files)
	} else {
		sha, err := gitutil.Run(wt, "rev-parse", "--short", "HEAD")
		if err != nil {
			return err
		}
		committed = fmt.Sprintf("No new changes in this run: the work was already on branch `%s` (at `%s`), so nothing new was committed.", branch, sha)
	}
	// Everything the branch changes, listed after this run's commit.
	branchFiles, err := gitutil.Run(wt, "diff", "--name-status", base, "HEAD")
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
	diffPath := item.DiffPathFor(q.logDir, name)
	diffLink := "`" + diffPath + "`"
	if err := gitutil.WriteBranchDiff(wt, base, diffPath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write the diff for %s: %v\n", name, err)
		diffLink = fmt.Sprintf("(could not write: %v)", err)
	}

	body := fmt.Sprintf("%s\n\n%s\n\nWorktree: `%s`\nTests: `%s` passed\nCost: $%.2f\nLog: `%s`\nDiff: %s",
		strings.TrimSpace(res.Summary), committed, wt, testCmd, ev.TotalCostUSD, logPath, diffLink)
	if err := item.AppendSection(itemPath, "Implemented", body); err != nil {
		return err
	}
	if _, err := q.fire(itemPath, "done"); err != nil {
		return err
	}
	fmt.Printf("implemented %s  (branch %s)\n", name, branch)
	return nil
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
