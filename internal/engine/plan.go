package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"orange/internal/agent"
	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/service"
)

// The planner's tools: it reads, and may run the item's test command.
var plannerTools = []string{"Read", "Grep", "Glob"}

// --json-schema adds this tool; the init check must allow it.
const structuredOutputTool = "StructuredOutput"

// plan claims an item in plan and has an agent plan it in the item's
// worktree (made from origin/<base>, so it plans against what's merged).
// The plan becomes a section, recorded with the move to plan-review; a
// failure goes to plan-blocked with a note, for you to retry.
func (e *Engine) plan(it service.Item, repo service.Repo) {
	it, ok := e.claim(it)
	if !ok {
		return
	}
	plan, rn, err := e.runPlanner(it, repo)
	if e.abandoned(it) {
		e.log.Printf("%s#%d: abandoned while it was being planned; dropping the result", it.Repo, it.Number)
		return
	}
	if errors.Is(err, errStopped) {
		e.log.Printf("%s#%d: planning stopped; it will be blocked for a retry when orange starts again", it.Repo, it.Number)
		return
	}
	if err != nil {
		body := fmt.Sprintf("Planning failed: %v", err)
		if rn != nil {
			body += fmt.Sprintf("\n\nRun `%s`: `orange run %s`.", short(rn.id.String()), short(rn.id.String()))
		}
		body += fmt.Sprintf("\n\nFix the cause (the item's text, its repo's settings), then `orange retry %d`.", it.Number)
		if _, ferr := e.svc.Fire(it.Repo, it.Number, "fail", e.actor, "planning", &domain.Section{Kind: "blocked", Heading: "Planning failed", Body: body}); ferr != nil {
			e.log.Printf("%s#%d: moving to plan-blocked: %v", it.Repo, it.Number, ferr)
		}
		e.log.Printf("%s#%d: planning failed: %v", it.Repo, it.Number, err)
		return
	}
	if _, err := e.svc.Fire(it.Repo, it.Number, "done", e.actor, "planning", &domain.Section{Kind: "plan", Heading: "Plan", Body: plan}); err != nil {
		e.log.Printf("%s#%d: recording the plan: %v", it.Repo, it.Number, err)
		return
	}
	e.log.Printf("%s#%d: planned; waiting for your review", it.Repo, it.Number)
}

// runPlanner runs the planning agent and returns its plan, and the run (nil
// if it never started).
func (e *Engine) runPlanner(it service.Item, repo service.Repo) (plan string, rn *run, err error) {
	wt := e.worktreeFor(it)
	if err := gitutil.EnsureWorktreeFrom(repo.Dir, wt, branchFor(it), "origin/"+baseOf(it, repo)); err != nil {
		return "", nil, err
	}

	prompt := promptFor(repo, "plan")
	tools, allowed := plannerTools, plannerTools
	if test := testOf(it, repo); test != "" {
		tools = append(slices.Clone(plannerTools), "Bash")
		allowed = append(slices.Clone(plannerTools), fmt.Sprintf("Bash(%s:*)", test))
		prompt += "\nYou can run the repository's test command, and no other shell command:\n\n    " + test + "\n"
	}

	// Tripwires: the clone must not change at all, and in the worktree
	// tracked files and HEAD must not change (test output is fine).
	cloneBefore, err := gitutil.Run(repo.Dir, "status", "--porcelain")
	if err != nil {
		return "", nil, err
	}
	wtBefore, err := gitutil.Run(wt, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", nil, err
	}
	headBefore, err := gitutil.Run(wt, "rev-parse", "HEAD")
	if err != nil {
		return "", nil, err
	}

	rn, ev, runErr := e.startAgent(it, "plan", agent.Run{
		Dir:       wt,
		Prompt:    prompt,
		Tools:     tools,
		InitExtra: []string{structuredOutputTool},
		Allowed:   allowed,
		MaxTurns:  "40",
		Extra:     []string{"--json-schema", planSchema, "--max-budget-usd", e.cfg.Budget},
	})
	if rn == nil {
		return "", nil, runErr // the run couldn't even be recorded
	}
	if errors.Is(runErr, errStopped) {
		return "", rn, runErr
	}
	fail := func(err error) (string, *run, error) {
		rn.finish("failed", "", ev, err)
		return "", rn, err
	}

	if after, err := gitutil.Run(repo.Dir, "status", "--porcelain"); err != nil || after != cloneBefore {
		return fail(fmt.Errorf("the service's clone %s changed during planning", repo.Dir))
	}
	if after, err := gitutil.Run(wt, "status", "--porcelain", "--untracked-files=no"); err != nil || after != wtBefore {
		return fail(errors.New("tracked files in the worktree changed during planning"))
	}
	if after, err := gitutil.Run(wt, "rev-parse", "HEAD"); err != nil || after != headBefore {
		return fail(errors.New("HEAD moved in the worktree during planning"))
	}
	if runErr != nil {
		return fail(runErr)
	}
	var res struct {
		Plan string `json:"plan"`
	}
	if err := json.Unmarshal(ev.StructuredOutput, &res); err != nil {
		return fail(fmt.Errorf("could not read the planner's result: %w", err))
	}
	if strings.TrimSpace(res.Plan) == "" {
		return fail(errors.New("the planner returned an empty plan"))
	}
	rn.finish("done", "a plan", ev, nil)
	return res.Plan, rn, nil
}
