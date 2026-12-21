package engine

import (
	"context"
	"strings"
	"testing"

	"orange/internal/agent/agenttest"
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
