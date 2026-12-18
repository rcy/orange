package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"orange/internal/agent"
	"orange/internal/gitutil"
	"orange/internal/item"
)

// The only tools the planner may have. The init event must match this.
// If the item has a `test:` command, Bash is added, limited by permission
// rules to that command.
var plannerTools = []string{"Read", "Grep", "Glob"}

const defaultPlanPrompt = `You are a planning agent. The work item below describes something to build
in the repository you are running in.

Explore the codebase as needed, then decide between a plan and a split.

Plan (kind "plan"), for work that fits in one reviewable change. Write an
implementation plan in markdown, starting at a "Summary" heading:
- Summary: what will change and why
- Approach: the steps, in order, naming the files and functions involved
- Tests: what to add or change to verify it
- Risks and open questions: anything you're unsure about or need decided

Split (kind "split"), for work too big for one change, such as a refactor
that should land in stages where each stage leaves the code working and
tested. Give a short reason, then the steps in order, each with a title and
a request: a self-contained description of what that step should achieve,
written as a work item for someone who hasn't read this one. Each step is
planned in detail only after the step before it is merged, so describe what
each step achieves, not how. Every change to the code must belong to a step,
including any final cleanup.

Prefer a plan. Split when one change would be too big to review well, or
when the work item asks for the work to land in stages.

A plan lands as exactly one commit (its work is squashed), so don't plan a
series of commits or PRs. If the work needs stages, split instead.

If the item already contains an earlier plan or split followed by a
"## Feedback" section, write a revised plan or split that addresses the
feedback.

Do not modify any files. Do not repeat the work item.
`

// The planner's verdict. When splitting isn't allowed (at maxSplitDepth),
// kind's enum is just "plan".
const planSchemaTemplate = `{
  "type": "object",
  "properties": {
    "kind": {"enum": %s},
    "plan": {"type": "string", "description": "When kind is plan: the implementation plan in markdown, starting at the Summary heading"},
    "reason": {"type": "string", "description": "When kind is split: why the work is split"},
    "steps": {
      "type": "array",
      "description": "When kind is split: the steps, in order",
      "items": {
        "type": "object",
        "properties": {"title": {"type": "string"}, "request": {"type": "string"}},
        "required": ["title", "request"]
      }
    }
  },
  "required": ["kind"]
}`

type planResult struct {
	Kind   string      `json:"kind"`
	Plan   string      `json:"plan"`
	Reason string      `json:"reason"`
	Steps  []item.Step `json:"steps"`
}

// planItem plans one claimed item (in state planning) at itemPath. On failure it
// sends the item back to plan, reports why, and returns the error.
// maySplit says whether the planner may split the item (it's below
// maxSplitDepth).
func (q Queue) planItem(itemPath, prompt string, maySplit bool) (err error) {
	name := filepath.Base(itemPath)
	var logPath string
	defer func() {
		if err == nil {
			return
		}
		if _, mvErr := q.fire(itemPath, "fail"); mvErr != nil {
			err = fmt.Errorf("%w (and could not requeue: %v)", err, mvErr)
		}
		msg := fmt.Sprintf("FAILED %s: %v", name, err)
		if logPath != "" {
			msg += fmt.Sprintf("  (log: %s)", logPath)
		}
		fmt.Fprintln(os.Stderr, msg)
	}()

	fm, err := item.Frontmatter(itemPath)
	if err != nil {
		return err
	}
	repo, err := repoFor(itemPath, q.defaultRepo())
	if err != nil {
		return err
	}

	tools := plannerTools
	allowed := plannerTools
	if testCmd := fm["test"]; testCmd != "" {
		tools = append(slices.Clone(plannerTools), "Bash")
		allowed = append(slices.Clone(plannerTools), fmt.Sprintf("Bash(%s:*)", testCmd))
		prompt += "\nYou can run the repository's test command, and no other shell command:\n\n    " + testCmd + "\n"
	}

	kinds := `["plan", "split"]`
	if !maySplit {
		kinds = `["plan"]`
		prompt += "\nThis item is already a step of a larger job, at the limit for splitting, so write a plan (kind \"plan\"), not a split.\n"
	}

	// The item's worktree is created here, at planning, and lives until the
	// merge stage removes it. The planner never runs in your checkout.
	slug := item.SlugFor(name)
	branch := "orange/" + slug
	wt, err := gitutil.WorktreePath(repo, slug)
	if err != nil {
		return err
	}
	if err := gitutil.EnsureWorktree(repo, wt, branch); err != nil {
		return err
	}

	logPath = item.LogPathFor(q.logDir, name, "plan")
	fmt.Printf("planning %s in %s (branch %s)\n", name, wt, branch)

	// Tripwires: your checkout must not change at all. In the worktree,
	// tracked files and HEAD must not change; untracked files (test output)
	// are allowed.
	before, err := gitutil.Run(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	wtBefore, err := gitutil.Run(wt, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	headBefore, err := gitutil.Run(wt, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	result, runErr := agent.Run{
		Dir:       wt,
		Stdin:     itemPath,
		Prompt:    prompt,
		LogPath:   logPath,
		Tools:     tools,
		InitExtra: []string{structuredOutputTool},
		Allowed:   allowed,
		MaxTurns:  "40",
		Extra:     []string{"--json-schema", fmt.Sprintf(planSchemaTemplate, kinds)},
	}.Start()

	// The tripwire runs whatever happened to the agent.
	after, err := gitutil.Run(repo, "status", "--porcelain")
	if err != nil {
		return err
	}
	if before != after {
		fmt.Fprintf(os.Stderr, "git status before:\n%s\ngit status after:\n%s\n", before, after)
		return errors.New("main checkout changed during planning")
	}
	wtAfter, err := gitutil.Run(wt, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return err
	}
	if wtBefore != wtAfter {
		fmt.Fprintf(os.Stderr, "worktree status before:\n%s\nworktree status after:\n%s\n", wtBefore, wtAfter)
		return errors.New("tracked files in the worktree changed during planning")
	}
	if headAfter, err := gitutil.Run(wt, "rev-parse", "HEAD"); err != nil || headAfter != headBefore {
		return errors.New("HEAD moved in the worktree during planning")
	}
	if runErr != nil {
		return runErr
	}
	var res planResult
	if err := json.Unmarshal(result.StructuredOutput, &res); err != nil {
		return fmt.Errorf("could not read the planner's structured result: %w", err)
	}

	// Append the plan or split to the item, then hand it back.
	switch res.Kind {
	case "plan":
		if strings.TrimSpace(res.Plan) == "" {
			return errors.New("empty plan")
		}
		if err := item.AppendSection(itemPath, "Plan", res.Plan); err != nil {
			return err
		}
	case "split":
		if !maySplit {
			return errors.New("the planner split an item that is at the split depth limit")
		}
		if len(res.Steps) < 2 {
			return fmt.Errorf("a split needs at least 2 steps, got %d", len(res.Steps))
		}
		if err := item.AppendSection(itemPath, "Split", item.FormatSplit(res.Reason, res.Steps)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown kind %q from the planner", res.Kind)
	}
	if _, err := q.fire(itemPath, "done"); err != nil {
		return err
	}
	fmt.Printf("planned  %s  (%s; log: %s)\n", name, res.Kind, logPath)
	return nil
}
