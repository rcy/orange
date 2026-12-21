package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"orange/internal/agent/agenttest"
	"orange/internal/domain"
	"orange/internal/service"
)

// splitResult is a planner's split into n steps.
func splitResult(n int) string {
	steps := []map[string]any{}
	for i := 1; i <= n; i++ {
		steps = append(steps, map[string]any{"title": "Step " + string(rune('0'+i)), "request": "Add s" + string(rune('0'+i)) + ".txt."})
	}
	return agenttest.Result(map[string]any{"kind": "split", "reason": "Two separate changes.", "steps": steps}, 0.1)
}

// split has the planner split a new item into n steps, and returns it in
// plan-review.
func (w *world) split(t *testing.T, n int) service.Item {
	t.Helper()
	it := w.item(t, "Big job")
	w.fake.Respond(agenttest.Init(), splitResult(n))
	w.eng.Step(context.Background(), false)
	it = w.get(t, it.Number)
	if it.State != "plan-review" {
		t.Fatalf("after planning: %s, want plan-review; %+v", it.State, lastSection(it))
	}
	return it
}

func TestPlannerSplits(t *testing.T) {
	w := newWorld(t)
	it := w.split(t, 2)
	s := lastSection(it)
	if s.Kind != "split" || len(s.Steps) != 2 || s.Steps[1].Request != "Add s2.txt." || it.Steps != 2 ||
		!strings.Contains(s.Body, "Two separate changes.") || !strings.Contains(s.Body, "2. **Step 2**") {
		t.Errorf("split section = %+v", s)
	}
	if it.Runs[0].Outcome != "done" {
		t.Errorf("run = %+v", it.Runs[0])
	}
	args := strings.Join(w.fake.Args(), " ")
	if !strings.Contains(args, `"split"`) || !strings.Contains(args, "you may split the work") {
		t.Errorf("a top-level planner isn't offered a split: %s", args)
	}

	// Approved: it goes to split, without an agent run.
	if _, err := w.svc.Fire("app", it.Number, "approve", me, "plan-review", nil); err != nil {
		t.Fatal(err)
	}
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"status": "done", "summary": "no"}, 0))
	w.eng.code(w.get(t, it.Number), w.repo(t))
	if it = w.get(t, it.Number); it.State != "split" || len(it.Runs) != 1 {
		t.Errorf("after approving: %s, %d runs", it.State, len(it.Runs))
	}
}

func TestBadSplits(t *testing.T) {
	w := newWorld(t)
	it := w.item(t, "Big job")
	w.fake.Respond(agenttest.Init(), splitResult(1))
	w.eng.Step(context.Background(), false)
	if it = w.get(t, it.Number); it.State != "plan-blocked" || !strings.Contains(lastSection(it).Body, "at least two") {
		t.Errorf("a one-step split: %s %q", it.State, lastSection(it).Body)
	}

	// A step can't be split again; its planner isn't offered it.
	p := w.split(t, 2)
	step, err := w.svc.CreateItemAs("app", "Step 1", "Add s1.txt.", Me, service.ItemOrigin{Parent: p.ID, Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	w.svc.Fire("app", step.Number, "start", Me, "draft", nil)
	w.fake.Respond(agenttest.Init(), splitResult(2))
	w.eng.Step(context.Background(), false)
	if step = w.get(t, step.Number); step.State != "plan-blocked" || !strings.Contains(lastSection(step).Body, "can't be split again") {
		t.Errorf("a step's split: %s %q", step.State, lastSection(step).Body)
	}
	if args := strings.Join(w.fake.Args(), " "); strings.Contains(args, `"split"`) || !strings.Contains(args, "one step of a larger job") {
		t.Errorf("a step's planner: %s", args)
	}
}

func (w *world) repo(t *testing.T) service.Repo {
	t.Helper()
	r, err := w.svc.Repo("app")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestSplitSteps: an approved split's steps are made and started one at a
// time, each after the one before it is done; then the split is done.
func TestSplitSteps(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	p := w.split(t, 2)
	if _, err := w.svc.Fire("app", p.Number, "approve", me, "plan-review", nil); err != nil {
		t.Fatal(err)
	}
	plan := agenttest.Result(map[string]any{"kind": "plan", "plan": "## Summary\n\nAdd it."}, 0)
	w.fake.Respond(agenttest.Init(), plan)
	w.eng.Step(ctx, false) // code → split
	w.eng.Step(ctx, false) // step 1 made, started and planned
	p = w.get(t, p.Number)
	if p.State != "split" || len(p.Children) != 1 {
		t.Fatalf("parent: %s, children %+v", p.State, p.Children)
	}
	one := w.get(t, p.Children[0].Number)
	if one.State != "plan-review" || one.Title != "Step 1" || one.Step != 1 || one.Parent.Number != p.Number ||
		!strings.Contains(one.Body, "Add s1.txt.") || !strings.Contains(one.Body, "Step 1 of 2 of #1") || !strings.Contains(one.Body, "**Step 1** (this one)") {
		t.Errorf("step 1: %s %q %+v\n%s", one.State, one.Title, one.Parent, one.Body)
	}
	if s := lastSection(p); s.Kind != "steps" || s.Body != fmt.Sprintf("Step 1 of 2 is #%d.", one.Number) {
		t.Errorf("parent's note: %+v", s)
	}
	again, err := w.svc.NewStep(ctx, p, 1, Me)
	if err != nil || again.ID != one.ID {
		t.Errorf("NewStep again: %v, %d", err, again.Number)
	}

	// Nothing more until step 1 is done.
	w.eng.Step(ctx, false)
	if p = w.get(t, p.Number); len(p.Children) != 1 {
		t.Fatalf("step 2 made early: %+v", p.Children)
	}
	w.svc.Fire("app", one.Number, "abandon", me, "", nil)
	w.eng.Step(ctx, false)
	w.eng.Step(ctx, false)
	p = w.get(t, p.Number)
	notes := 0
	for _, s := range p.Sections {
		if s.Heading == "Step 1 abandoned" {
			notes++
		}
	}
	if p.State != "split" || len(p.Children) != 1 || notes != 1 {
		t.Errorf("after step 1 was abandoned: %s, %d children, %d notes", p.State, len(p.Children), notes)
	}
}

// TestSplitDone: when the last step is done, so is the split.
func TestSplitDone(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	p := w.split(t, 2)
	w.svc.Fire("app", p.Number, "approve", me, "plan-review", nil)
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"kind": "plan", "plan": "A plan."}, 0))
	w.eng.Step(ctx, false)
	for k := 1; k <= 2; k++ {
		w.eng.Step(ctx, false)
		p = w.get(t, p.Number)
		if len(p.Children) != k {
			t.Fatalf("step %d: children %+v", k, p.Children)
		}
		c := p.Children[k-1]
		// Merged by hand, from wherever it is.
		w.svc.Fire("app", c.Number, "approve", me, "plan-review", nil)
		w.svc.Fire("app", c.Number, "start", Me, "code", nil)
		w.svc.Fire("app", c.Number, "done", Me, "coding", &domain.Section{Kind: "implemented", Body: "did it"})
		if _, err := w.svc.Fire("app", c.Number, "merged", me, "code-review", nil); err != nil {
			t.Fatal(err)
		}
	}
	w.eng.Step(ctx, false)
	p = w.get(t, p.Number)
	if s := lastSection(p); p.State != "done" || s.Heading != "Done" || !strings.Contains(s.Body, "All 2 steps are done: #2, #3.") {
		t.Errorf("parent: %s %+v", p.State, s)
	}
}
