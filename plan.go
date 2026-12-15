package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The only tools the planner may have. The init event must match this.
var plannerTools = []string{"Read", "Grep", "Glob"}

const defaultPlanPrompt = `You are a planning agent. The work item below describes something to build
in the repository you are running in.

Explore the codebase as needed, then write an implementation plan in markdown:
- Summary: what will change and why
- Approach: the steps, in order, naming the files and functions involved
- Tests: what to add or change to verify it
- Risks and open questions: anything you're unsure about or need decided

If the item already contains an earlier plan followed by a "## Feedback"
section, write a revised plan that addresses the feedback.

Do not modify any files. Output only the plan, starting at the "Summary"
heading. Do not repeat the work item.
`

// planItem plans one claimed item. On failure it moves the item back to the
// queue, reports why, and returns the error.
func (q queue) planItem(name, prompt string) (err error) {
	item := filepath.Join(q.planning, name)
	var logPath string
	defer func() {
		if err == nil {
			return
		}
		if mvErr := os.Rename(item, filepath.Join(q.ready, name)); mvErr != nil {
			err = fmt.Errorf("%w (and could not requeue: %v)", err, mvErr)
		}
		msg := fmt.Sprintf("tick: FAILED %s: %v", name, err)
		if logPath != "" {
			msg += fmt.Sprintf("  (log: %s)", logPath)
		}
		fmt.Fprintln(os.Stderr, msg)
	}()

	repo, err := repoFor(item)
	if err != nil {
		return err
	}

	logPath = logPathFor(q.logDir, name, "plan")
	fmt.Printf("tick: planning %s in %s\n", name, repo)

	before, err := git(repo, "status", "--porcelain")
	if err != nil {
		return err
	}

	result, runErr := agentRun{
		dir:      repo,
		stdin:    item,
		prompt:   prompt,
		logPath:  logPath,
		tools:    plannerTools,
		allowed:  plannerTools,
		maxTurns: "40",
	}.run()

	// The tripwire runs whatever happened to the agent.
	after, err := git(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	if before != after {
		fmt.Fprintf(os.Stderr, "tick: git status before:\n%s\ntick: git status after:\n%s\n", before, after)
		return errors.New("repo working tree changed during planning")
	}
	if runErr != nil {
		return runErr
	}
	if strings.TrimSpace(result.Result) == "" {
		return errors.New("empty plan")
	}

	// Append the plan to the item, then hand it back.
	if err := appendSection(item, "Plan", result.Result); err != nil {
		return err
	}
	if err := os.Rename(item, filepath.Join(q.planned, name)); err != nil {
		return err
	}
	fmt.Printf("tick: planned  %s  (log: %s)\n", name, logPath)
	return nil
}
