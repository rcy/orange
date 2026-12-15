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
// it commits on the item's branch and moves the item to 7-review. If the
// agent reports it is blocked, or anything fails, it appends a "Blocked"
// section and moves the item to 6-blocked, returning an error.
func (q queue) implementItem(name, prompt, budget string) (err error) {
	item := filepath.Join(q.hacking, name)
	var (
		logPath, wt, branch string
		blockedBody         string // set when the agent itself reports blocked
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
			body += fmt.Sprintf("\n\nWorktree: `%s` (branch `%s`)", wt, branch)
		}
		if logPath != "" {
			body += fmt.Sprintf("\nLog: `%s`", logPath)
		}
		if apErr := appendSection(item, "Blocked", body); apErr != nil {
			err = fmt.Errorf("%w (and could not append note: %v)", err, apErr)
		}
		if mvErr := os.Rename(item, filepath.Join(q.blocked, name)); mvErr != nil {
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
	testCmd := fm["test"]
	if testCmd == "" {
		return errors.New("no 'test:' in frontmatter (the command that runs the tests)")
	}

	slug := slugFor(name)
	branch = "orange/" + slug
	path, err := worktreePath(repo, slug)
	if err != nil {
		return err
	}
	if err := ensureWorktree(repo, path, branch); err != nil {
		return err
	}
	wt = path

	logPath = logPathFor(q.logDir, name, "implement")
	fmt.Printf("tick: implementing %s in %s (branch %s)\n", name, wt, branch)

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
	ev, runErr := agentRun{
		dir:       wt,
		stdin:     item,
		prompt:    prompt + "\nThe test command for this repository is:\n\n    " + testCmd + "\n",
		logPath:   logPath,
		tools:     implementTools,
		initExtra: []string{structuredOutputTool},
		allowed:   allowed,
		maxTurns:  "150",
		extra:     []string{"--json-schema", implementSchema, "--max-budget-usd", budget},
	}.run()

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
		blockedBody += "\n\nAnswer below, then move this file back to 4-ready/."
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
	if files == "" {
		return errors.New("agent reported done, but there are no changes to commit")
	}

	// Tests are a hard gate, run by tick, not trusted from the agent.
	if out, err := runTests(wt, testCmd); err != nil {
		return fmt.Errorf("agent reported done, but `%s` failed: %v\n\n```text\n%s\n```", testCmd, err, tail(out, 60))
	}

	msg := strings.TrimSpace(res.CommitMessage)
	if msg == "" {
		msg = "orange: " + slug
	}
	if _, err := git(wt, "commit", "-q", "-m", msg); err != nil {
		return err
	}
	sha, err := git(wt, "rev-parse", "--short", "HEAD")
	if err != nil {
		return err
	}

	body := fmt.Sprintf("%s\n\nCommitted `%s` on branch `%s`: %s\n\n```text\n%s\n```\n\nWorktree: `%s`\nTests: `%s` passed\nCost: $%.2f\nLog: `%s`",
		strings.TrimSpace(res.Summary), sha, branch, msg, files, wt, testCmd, ev.TotalCostUSD, logPath)
	if err := appendSection(item, "Implemented", body); err != nil {
		return err
	}
	if err := os.Rename(item, filepath.Join(q.review, name)); err != nil {
		return err
	}
	fmt.Printf("tick: implemented %s  (branch %s, commit %s)\n", name, branch, sha)
	return nil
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
