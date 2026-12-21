package workflow

import "testing"

func TestWorkflowsValid(t *testing.T) {
	for name, w := range map[string]Workflow{"Default": Default, "Legacy": Legacy} {
		if err := w.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestWorkflowNext(t *testing.T) {
	w := Default
	for _, c := range []struct{ from, event, to string }{
		{"draft", "start", "plan"},
		{"plan", "start", "planning"},
		{"planning", "done", "plan-review"},
		{"planning", "fail", "plan-blocked"},
		{"plan-blocked", "retry", "plan"},
		{"plan-review", "approve", "code"},
		{"coding", "done", "code-review"},
		{"code-review", "revise", "code"},
		{"code-review", "merged", "done"},
		{"split", "done", "done"},
	} {
		if got, ok := w.Next(c.from, c.event); !ok || got != c.to {
			t.Errorf("Next(%s, %s) = %q, %v; want %q", c.from, c.event, got, ok, c.to)
		}
	}
	for _, gone := range []string{"build", "building", "build-blocked", "review", "build-review", "merge", "merge-blocked"} {
		if _, ok := w.State(gone); ok {
			t.Errorf("state %s is still in Default", gone)
		}
	}
	if _, ok := w.Next("draft", "approve"); ok {
		t.Error("approve from draft: want not ok")
	}
	if got := w.Hint("plan-review"); got != "/approve or /revise" {
		t.Errorf("Hint = %q", got)
	}
}

func TestAllowed(t *testing.T) {
	w := Default
	for _, c := range []struct {
		from, event, kind string
		want              bool
	}{
		{"draft", "start", Human, true},
		{"draft", "start", Engine, false},
		{"plan", "start", Engine, true},
		{"plan", "start", Human, false},
		{"code-review", "revise", Human, true},
		{"code-review", "revise", Engine, false},
		{"code-review", "merged", Engine, true}, // the merge detector
		{"code-review", "merged", Human, true},  // you, by hand
		{"code-review", "nonsense", Human, false},
		{"done", "start", Human, false},
	} {
		if got := w.Allowed(c.from, c.event, c.kind); got != c.want {
			t.Errorf("Allowed(%s, %s, %s) = %v, want %v", c.from, c.event, c.kind, got, c.want)
		}
	}
	if got := w.Who("code-review", "merged"); len(got) != 2 {
		t.Errorf("Who(review, merged) = %v", got)
	}
	if got := w.Who("plan", "start"); len(got) != 1 || got[0] != Engine {
		t.Errorf("Who(plan, start) = %v", got)
	}
	// Legacy's "tick" owner counts as the engine.
	if !Legacy.Allowed("plan", "start", Engine) {
		t.Error("Legacy: the engine can't claim a plan")
	}
}

func TestValidateRejects(t *testing.T) {
	states := []State{{Name: "a"}, {Name: "b"}}
	dup := Workflow{States: states, Transitions: []Transition{edge("a", "go", "b"), edge("a", "go", "a")}}
	if err := dup.Validate(); err == nil {
		t.Error("duplicate (From, Event): want error")
	}
	unknown := Workflow{States: states, Transitions: []Transition{edge("a", "go", "c")}}
	if err := unknown.Validate(); err == nil {
		t.Error("unknown To: want error")
	}
	badBy := Workflow{States: states, Transitions: []Transition{edge("a", "go", "b", "robot")}}
	if err := badBy.Validate(); err == nil {
		t.Error("unknown By: want error")
	}
	dupState := Workflow{States: []State{{Name: "a"}, {Name: "a"}}}
	if err := dupState.Validate(); err == nil {
		t.Error("duplicate state: want error")
	}
}
