package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"orange/internal/agent"
	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/service"
)

// conflicted moves an item to merge-conflict, from coding or code-review,
// noting which files conflict with the base. An agent resolves it next.
func (e *Engine) conflicted(it service.Item, repo service.Repo, files []string) error {
	base := baseOf(it, repo)
	var b strings.Builder
	fmt.Fprintf(&b, "`%s` has moved on, and merging it into `%s` conflicts in:\n\n", base, branchFor(it))
	for _, f := range files {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	b.WriteString("\norange is resolving it.")
	_, err := e.svc.Fire(it.Repo, it.Number, "conflict", e.actor, it.State, &domain.Section{Kind: "conflict", Heading: "Merge conflict", Body: b.String()})
	return err
}

// resolve claims an item in merge-conflict and has an agent merge the base
// into its branch, resolving the conflicts. orange checks the result (no
// conflicts left, the base merged in, the tests pass), commits it if the
// agent didn't, and pushes it; then the item goes back to code-review, or
// to code if it was found while coding started. If the agent is blocked,
// or anything fails, the merge is aborted and the item goes to
// code-blocked with a note.
func (e *Engine) resolve(it service.Item, repo service.Repo) {
	from := "code-review"
	for i := len(it.History) - 1; i >= 0; i-- {
		if it.History[i].To == "merge-conflict" {
			from = it.History[i].From
			break
		}
	}
	it, ok := e.claim(it)
	if !ok {
		return
	}
	wt, branch := e.worktreeFor(it), branchFor(it)
	summary, rn, err := e.runResolver(it, repo, wt, branch)
	if e.abandoned(it) {
		e.log.Printf("%s#%d: abandoned while its conflict was being resolved; dropping the result", it.Repo, it.Number)
		return
	}
	if errors.Is(err, errStopped) {
		e.log.Printf("%s#%d: resolving stopped; it will be blocked for a retry when orange starts again", it.Repo, it.Number)
		return
	}
	if err == nil {
		signal := "done"
		if from != "code-review" {
			signal = "resume"
		}
		if _, err := e.svc.Fire(it.Repo, it.Number, signal, e.actor, "merge-conflict-resolving", &domain.Section{Kind: "resolved", Heading: "Merge conflict resolved", Body: summary}); err != nil {
			e.log.Printf("%s#%d: recording the resolution: %v", it.Repo, it.Number, err)
			return
		}
		e.log.Printf("%s#%d: merge conflict resolved and pushed", it.Repo, it.Number)
		return
	}
	if gitutil.Merging(wt) {
		gitutil.Run(wt, "merge", "--abort")
	}
	heading, body := "Merge conflict not resolved", fmt.Sprintf("orange could not resolve the merge conflict: %v", err)
	var b *blocked
	if errors.As(err, &b) {
		heading, body = b.heading, b.body
	}
	if rn != nil {
		body += fmt.Sprintf("\n\nRun: `orange run %s`.", short(rn.id.String()))
	}
	body += fmt.Sprintf("\n\nThe merge was aborted; the branch is as it was. Resolve it by hand (merge `origin/%s` into `%s` and push), or answer any questions, then `orange retry %d`.", baseOf(it, repo), branch, it.Number)
	if _, ferr := e.svc.Fire(it.Repo, it.Number, "blocked", e.actor, "merge-conflict-resolving", &domain.Section{Kind: "blocked", Heading: heading, Body: body}); ferr != nil {
		e.log.Printf("%s#%d: moving to code-blocked: %v", it.Repo, it.Number, ferr)
	}
	e.log.Printf("%s#%d: merge conflict not resolved: %v", it.Repo, it.Number, err)
}

// runResolver starts merging the base into the branch and has an agent
// resolve the conflicts, then checks, commits and pushes the result. It
// returns the summary for the note.
func (e *Engine) runResolver(it service.Item, repo service.Repo, wt, branch string) (string, *run, error) {
	test := testOf(it, repo)
	if test == "" {
		return "", nil, &blocked{"No test command", fmt.Sprintf("orange runs the tests on a resolved merge before pushing it, and there's no test command. Set one (`orange set -repo %s test \"...\"`), then `orange retry %d`.", repo.Name, it.Number)}
	}
	baseRef := "origin/" + baseOf(it, repo)
	if err := gitutil.EnsureWorktreeFrom(repo.Dir, wt, branch, baseRef); err != nil {
		return "", nil, err
	}
	if _, err := gitutil.WipCommit(wt, "wip: "+it.Slug+"\n\n"+trailers(it, nil)); err != nil {
		return "", nil, fmt.Errorf("committing leftover changes in the worktree: %w", err)
	}
	headBefore, err := gitutil.Run(wt, "rev-parse", "HEAD")
	if err != nil {
		return "", nil, err
	}
	files, err := gitutil.StartMerge(wt, baseRef, fmt.Sprintf("Merge %s into %s\n\n%s", baseRef, branch, trailers(it, nil)))
	if err != nil {
		return "", nil, err
	}
	var rn *run
	var ev *agent.Event
	summary := fmt.Sprintf("`%s` merged into `%s` cleanly after all; nothing to resolve.", baseRef, branch)
	if len(files) > 0 {
		var runErr error
		rn, ev, runErr = e.startAgent(it, "resolve", agent.Run{
			Dir: wt,
			Prompt: promptFor(repo, "resolve") + "\nThe base being merged in is `" + baseRef + "`. The conflicted files:\n\n- " + strings.Join(files, "\n- ") +
				"\n\nThe test command for this repository is:\n\n    " + test + "\n",
			Tools:     implementTools,
			InitExtra: []string{structuredOutputTool},
			Allowed:   []string{"Read", "Grep", "Glob", "Edit", "Write", "Bash"},
			Denied:    []string{"Bash(git push:*)", "Bash(git reset:*)", "Bash(git rebase:*)", "Bash(git checkout:*)", "Bash(git switch:*)", "Bash(git merge --abort:*)"},
			Env:       gitutil.AgentEnv(),
			MaxTurns:  "100",
			Extra:     []string{"--json-schema", implementSchema, "--max-budget-usd", e.cfg.Budget},
		})
		if rn == nil {
			return "", nil, runErr
		}
		if errors.Is(runErr, errStopped) {
			return "", rn, runErr
		}
		fail := func(err error) (string, *run, error) {
			rn.finish("failed", "", ev, err)
			return "", rn, err
		}
		if runErr != nil {
			return fail(runErr)
		}
		var res struct {
			Status    string   `json:"status"`
			Summary   string   `json:"summary"`
			Questions []string `json:"questions"`
		}
		if err := json.Unmarshal(ev.StructuredOutput, &res); err != nil {
			return fail(fmt.Errorf("could not read the agent's result: %w", err))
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
			return "", rn, &blocked{"Merge conflict: blocked", body}
		}
		if err := e.checkResolution(wt, branch, baseRef, headBefore, files, test); err != nil {
			return fail(err)
		}
		summary = strings.TrimSpace(res.Summary)
	} else if err := e.checkResolution(wt, branch, baseRef, headBefore, nil, test); err != nil {
		return "", nil, err
	}
	head, err := e.push(it, repo, wt, branch)
	if err != nil {
		err = &blocked{"Push refused", fmt.Sprintf("The merge is resolved and committed, but pushing `%s` failed:\n\n```text\n%v\n```\n\n%s", branch, err, e.pushHint())}
		if rn != nil {
			rn.finish("failed", "", ev, err)
		}
		return "", rn, err
	}
	if rn != nil {
		rn.finish("done", "merge conflict resolved", ev, nil)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n`%s` now includes `%s`, and is pushed at `%s`. Tests: `%s` passed.", summary, branch, baseRef, shortSHA(head), test)
	if rn != nil {
		fmt.Fprintf(&b, " Cost: $%.2f. Run: `orange run %s`.", ev.TotalCostUSD, short(rn.id.String()))
	}
	return b.String(), rn, nil
}

// markers are git's conflict markers, at the start of a line.
var markers = regexp.MustCompile(`(?m)^(<<<<<<<|>>>>>>>)( |$)`)

// checkResolution checks a resolved merge, and commits it if the agent
// didn't: the worktree is still on the branch, no conflicts or markers
// are left in the files that conflicted, the result contains both the
// branch as it was and the base, and the tests pass.
func (e *Engine) checkResolution(wt, branch, baseRef, headBefore string, files []string, test string) error {
	if cur, err := gitutil.Run(wt, "rev-parse", "--abbrev-ref", "HEAD"); err != nil || cur != branch {
		return fmt.Errorf("the worktree is no longer on %s (it's on %q)", branch, cur)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(wt, f))
		if err != nil {
			continue // deleted: that's a resolution too
		}
		if markers.Match(data) {
			return &blocked{"Merge conflict: markers left", fmt.Sprintf("Conflict markers are still in `%s`.", f)}
		}
	}
	if gitutil.Merging(wt) {
		// The agent may have fixed files without staging them.
		if _, err := gitutil.Run(wt, "add", "-A"); err != nil {
			return err
		}
		if left, _ := gitutil.Run(wt, "diff", "--name-only", "--diff-filter=U"); left != "" {
			return &blocked{"Merge conflict: not resolved", "Conflicts are left in:\n\n```text\n" + left + "\n```"}
		}
		if _, err := gitutil.Run(wt, "commit", "-q", "--no-edit"); err != nil {
			return fmt.Errorf("committing the merge: %w", err)
		}
	}
	for _, must := range []string{headBefore, baseRef} {
		if _, err := gitutil.Run(wt, "merge-base", "--is-ancestor", must, "HEAD"); err != nil {
			return fmt.Errorf("the result doesn't contain %s (was the merge undone?)", must)
		}
	}
	if out, err := gitutil.RunTests(wt, test); err != nil {
		return &blocked{"Merge conflict: tests failed", fmt.Sprintf("The conflicts are resolved, but `%s` fails:\n\n```text\n%s\n```", test, gitutil.Tail(out, 60))}
	}
	return nil
}
