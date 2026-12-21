package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"orange/internal/agent"
	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/service"
)

// The implementer's tools. It may run any command but git (orange does the
// git), in an environment without your credentials (gitutil.AgentEnv).
// That is not a sandbox: see Later in the roadmap.
var implementTools = []string{"Read", "Grep", "Glob", "Edit", "Write", "Bash"}

// conflict is a stop for a merge conflict with the base, in files: it
// goes to merge-conflict, for an agent to resolve.
type conflict struct{ files []string }

func (c *conflict) Error() string { return "merge conflict in " + strings.Join(c.files, ", ") }

// blocked is a stop that needs a person: the note says why and what to do.
type blocked struct {
	heading, body string
}

func (b *blocked) Error() string { return b.heading }

// code claims an item in code and has an agent implement its plan in the
// item's worktree. On success orange (not the agent) runs the tests,
// commits, pushes the branch, and moves the item to code-review; the
// branch is then for you to review and merge on the forge. If the agent is
// blocked, the tests fail, the base can't be merged in, or anything else
// goes wrong, the work so far is committed (wip) and pushed where possible,
// and the item goes to code-blocked with a note.
func (e *Engine) code(it service.Item, repo service.Repo) {
	if steps := service.LatestSplit(it.Sections); len(steps) > 0 {
		// An approved split: no code here; its steps are done one at a time.
		if _, err := e.svc.Fire(it.Repo, it.Number, "split", e.actor, "code", nil); err != nil {
			e.log.Printf("%s#%d: starting the split: %v", it.Repo, it.Number, err)
			return
		}
		e.log.Printf("%s#%d: split approved; doing its %d steps one at a time", it.Repo, it.Number, len(steps))
		return
	}
	test := testOf(it, repo)
	if test == "" {
		note := fmt.Sprintf("There's no test command, and orange runs the tests before it commits anything. Set one for the repo (`orange set -repo %s test \"go test ./...\"`) or this item (`orange set %d test \"...\"`), then `orange retry %d`.", repo.Name, it.Number, it.Number)
		if _, err := e.svc.Fire(it.Repo, it.Number, "fail", e.actor, "code", &domain.Section{Kind: "blocked", Heading: "No test command", Body: note}); err != nil {
			e.log.Printf("%s#%d: %v", it.Repo, it.Number, err)
		}
		return
	}
	it, ok := e.claim(it)
	if !ok {
		return
	}
	wt, branch := e.worktreeFor(it), branchFor(it)
	summary, rn, err := e.runImplementer(it, repo, wt, branch, test)
	if e.abandoned(it) {
		e.log.Printf("%s#%d: abandoned while it was being coded; dropping the result (the branch is cleaned up)", it.Repo, it.Number)
		return
	}
	if errors.Is(err, errStopped) {
		e.log.Printf("%s#%d: coding stopped; it will be blocked for a retry when orange starts again", it.Repo, it.Number)
		return
	}
	var c *conflict
	if errors.As(err, &c) {
		if ferr := e.conflicted(it, repo, c.files); ferr != nil {
			e.log.Printf("%s#%d: moving to merge-conflict: %v", it.Repo, it.Number, ferr)
		} else {
			e.log.Printf("%s#%d: %v; resolving it first", it.Repo, it.Number, err)
		}
		return
	}
	if err == nil {
		if _, err := e.svc.Fire(it.Repo, it.Number, "done", e.actor, "coding", &domain.Section{Kind: "implemented", Heading: "Implemented", Body: summary}); err != nil {
			e.log.Printf("%s#%d: recording the work: %v", it.Repo, it.Number, err)
			return
		}
		e.log.Printf("%s#%d: coded and pushed %s; waiting for your review", it.Repo, it.Number, branch)
		return
	}

	heading, body := "Blocked", fmt.Sprintf("orange could not finish this run: %v", err)
	var b *blocked
	if errors.As(err, &b) {
		heading, body = b.heading, b.body
	}
	if _, statErr := gitutil.Run(wt, "rev-parse", "HEAD"); statErr == nil {
		// Keep the worktree clean for the next run, and the work visible.
		if sha, wipErr := gitutil.WipCommit(wt, "wip: "+it.Slug+"\n\n"+trailers(it, rn)); wipErr != nil {
			body += fmt.Sprintf("\n\nCould not commit the work in progress: %v", wipErr)
		} else if sha != "" {
			body += fmt.Sprintf("\n\nThe work in progress was committed on the branch as `%s` (`wip: %s`).", sha, it.Slug)
		}
		if pushed, pushErr := e.push(it, repo, wt, branch); pushErr != nil {
			body += fmt.Sprintf("\n\nCould not push the branch: %v\n\n%s", pushErr, e.pushHint())
		} else {
			body += fmt.Sprintf("\n\nBranch `%s` is pushed (at `%s`) for you to look at.", branch, shortSHA(pushed))
		}
	}
	if rn != nil {
		body += fmt.Sprintf("\n\nRun: `orange run %s`.", short(rn.id.String()))
	}
	body += fmt.Sprintf("\n\nWhen it's sorted out, `orange retry %d` (with -m for any answers).", it.Number)
	if _, ferr := e.svc.Fire(it.Repo, it.Number, "blocked", e.actor, "coding", &domain.Section{Kind: "blocked", Heading: heading, Body: body}); ferr != nil {
		e.log.Printf("%s#%d: moving to code-blocked: %v", it.Repo, it.Number, ferr)
	}
	e.log.Printf("%s#%d: blocked: %v", it.Repo, it.Number, err)
}

// runImplementer does a coding run and, if it succeeds, commits and pushes
// the work. It returns the summary for the Implemented note.
func (e *Engine) runImplementer(it service.Item, repo service.Repo, wt, branch, test string) (string, *run, error) {
	base := baseOf(it, repo)
	baseRef := "origin/" + base
	if err := gitutil.EnsureWorktreeFrom(repo.Dir, wt, branch, baseRef); err != nil {
		return "", nil, err
	}
	// Leftover uncommitted work (a crash, or hand edits) would stop the
	// base merging in.
	if _, err := gitutil.WipCommit(wt, "wip: "+it.Slug+"\n\n"+trailers(it, nil)); err != nil {
		return "", nil, fmt.Errorf("committing leftover changes in the worktree: %w", err)
	}
	// Bring the branch up to date with the base before the agent starts. A
	// conflict means someone else's work collided; it's resolved first.
	if files, err := gitutil.Conflicts(wt, baseRef, "HEAD"); err != nil {
		return "", nil, err
	} else if len(files) > 0 {
		return "", nil, &conflict{files}
	}
	if _, note, err := gitutil.SyncWithRef(wt, baseRef, branch, fmt.Sprintf("Then run `orange retry %d`.", it.Number)); err != nil {
		return "", nil, err
	} else if note != "" {
		return "", nil, &blocked{"Merge conflict", note}
	}

	// Tripwires: the clone must not change, and the agent must not commit.
	cloneBefore, err := gitutil.Run(repo.Dir, "status", "--porcelain")
	if err != nil {
		return "", nil, err
	}
	headBefore, err := gitutil.Run(wt, "rev-parse", "HEAD")
	if err != nil {
		return "", nil, err
	}

	allowed := []string{"Read", "Grep", "Glob", "Edit", "Write", "Bash"}
	rn, ev, runErr := e.startAgent(it, "implement", agent.Run{
		Dir:       wt,
		Prompt:    promptFor(repo, "implement") + "\nThe test command for this repository is:\n\n    " + test + "\n",
		Tools:     implementTools,
		InitExtra: []string{structuredOutputTool},
		Allowed:   allowed,
		Denied:    []string{"Bash(git:*)"},
		Env:       gitutil.AgentEnv(),
		MaxTurns:  "150",
		Extra:     []string{"--json-schema", implementSchema, "--max-budget-usd", e.cfg.Budget},
	})
	if rn == nil {
		return "", nil, runErr
	}
	if errors.Is(runErr, errStopped) {
		return "", rn, runErr
	}
	fail := func(outcome string, err error) (string, *run, error) {
		rn.finish(outcome, "", ev, err)
		return "", rn, err
	}

	if after, err := gitutil.Run(repo.Dir, "status", "--porcelain"); err != nil || after != cloneBefore {
		return fail("failed", fmt.Errorf("the service's clone %s changed during coding", repo.Dir))
	}
	if after, err := gitutil.Run(wt, "rev-parse", "HEAD"); err != nil || after != headBefore {
		return fail("failed", errors.New("the agent moved HEAD in the worktree (it must not commit)"))
	}
	if runErr != nil {
		return fail("failed", runErr)
	}
	var res struct {
		Status        string   `json:"status"`
		Summary       string   `json:"summary"`
		Questions     []string `json:"questions"`
		CommitMessage string   `json:"commit_message"`
	}
	if err := json.Unmarshal(ev.StructuredOutput, &res); err != nil {
		return fail("failed", fmt.Errorf("could not read the agent's result: %w", err))
	}
	if res.Status != "done" {
		body := strings.TrimSpace(res.Summary)
		if len(res.Questions) > 0 {
			body += "\n\nQuestions:\n"
			for _, q := range res.Questions {
				body += "\n- " + q
			}
		}
		rn.finish("blocked", res.Summary, ev, nil)
		return "", rn, &blocked{"Blocked", body}
	}

	// Stage the agent's work before orange's own test run, so files the
	// tests make (caches, build output) aren't committed with it.
	if _, err := gitutil.Run(wt, "add", "-A"); err != nil {
		return fail("failed", err)
	}
	files, err := gitutil.Run(wt, "diff", "--cached", "--name-status")
	if err != nil {
		return fail("failed", err)
	}
	if files == "" {
		if out, _ := gitutil.Run(wt, "diff", "--name-only", baseRef, "HEAD"); out == "" {
			return fail("failed", fmt.Errorf("the agent reported done, but the branch has no changes compared to %s", baseRef))
		}
	}
	// The tests are a hard gate, run by orange, not taken on the agent's word.
	if out, err := gitutil.RunTests(wt, test); err != nil {
		return fail("failed", &blocked{"Tests failed", fmt.Sprintf("The agent reported done, but `%s` failed: %v\n\n```text\n%s\n```", test, err, gitutil.Tail(out, 60))})
	}
	msg := strings.TrimSpace(res.CommitMessage)
	if msg == "" {
		msg = it.Title
	}
	if files != "" {
		if _, err := gitutil.Run(wt, "commit", "-q", "-m", msg+"\n\n"+trailers(it, rn)); err != nil {
			return fail("failed", err)
		}
	}
	head, err := e.push(it, repo, wt, branch)
	if err != nil {
		return fail("failed", &blocked{"Push refused", fmt.Sprintf("The work is done and committed, but pushing `%s` failed:\n\n```text\n%v\n```\n\n%s", branch, err, e.pushHint())})
	}
	rn.finish("done", msg, ev, nil)

	changed, _ := gitutil.Run(wt, "diff", "--name-status", baseRef, "HEAD")
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nCommit message: %s\n\n", strings.TrimSpace(res.Summary), msg)
	fmt.Fprintf(&b, "Branch `%s` is pushed to %s at `%s`. Review it there, or locally:\n\n```sh\ngit fetch origin %s && git diff %s...origin/%s\n```\n\n",
		branch, repo.URL, shortSHA(head), branch, baseRef, branch)
	fmt.Fprintf(&b, "Changed compared to `%s`:\n\n```text\n%s\n```\n\n", base, changed)
	fmt.Fprintf(&b, "Tests: `%s` passed. Cost: $%.2f. Run: `orange run %s`.\n\n", test, ev.TotalCostUSD, short(rn.id.String()))
	fmt.Fprintf(&b, "Merge it on the forge and orange will notice; or `orange revise %d` with feedback.", it.Number)
	return b.String(), rn, nil
}

// push pushes the item's branch and records it (BranchPushed), returning
// the pushed commit.
func (e *Engine) push(it service.Item, repo service.Repo, wt, branch string) (string, error) {
	head, err := gitutil.Push(wt, branch)
	if err != nil {
		return "", err
	}
	base, err := gitutil.MergeBase(wt, head, "origin/"+baseOf(it, repo))
	if err != nil {
		base = "" // still worth recording the push
	}
	if _, err := e.svc.RecordPush(it.ID, branch, base, head, repo.URL, e.actor); err != nil {
		return head, err
	}
	return head, nil
}

// trailers say what made a commit: the item, the agent run (if any), and
// who asked for the work (the person who approved the plan, or else who
// created the item). Git keeps them as the message's last paragraph.
func trailers(it service.Item, rn *run) string {
	lines := []string{fmt.Sprintf("Orange-Item: %s#%d", it.Repo, it.Number)}
	if rn != nil {
		lines = append(lines, "Orange-Run: "+short(rn.id.String()))
	}
	if who := requestedBy(it); who != "" {
		lines = append(lines, "Requested-by: "+who)
	}
	return strings.Join(lines, "\n")
}

// requestedBy is the person who last approved the item's plan, or else who
// created it.
func requestedBy(it service.Item) string {
	for i := len(it.History) - 1; i >= 0; i-- {
		c := it.History[i]
		if c.Signal == "approve" && c.To == "code" && c.Actor.Kind == domain.KindHuman && c.Actor.ID != "" {
			return c.Actor.ID
		}
	}
	if it.CreatedBy.Kind == domain.KindHuman {
		return it.CreatedBy.ID
	}
	return ""
}

// pushHint says who orange pushed as, and how to fix a refused push.
func (e *Engine) pushHint() string {
	a, ok := e.svc.Account()
	if !ok {
		return "orange has no account now, so it can't push (it never uses your own credentials). Give it one (`orange account add <handle>`), publish its key on the forge, then `orange account check`."
	}
	return fmt.Sprintf("orange pushed as %s, offering only that account's key (%s). Check that the key is published on the account (`orange account` shows it), then `orange account check`.", a.Handle, a.Fingerprint)
}
