package workflow

import "testing"

func TestWorkflowsValid(t *testing.T) {
	if err := Default.Validate(); err != nil {
		t.Error(err)
	}
}

func TestWorkflowNext(t *testing.T) {
	w := Default
	for _, c := range []struct{ from, signal, to string }{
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
		if got, ok := w.Next(c.from, c.signal); !ok || got != c.to {
			t.Errorf("Next(%s, %s) = %q, %v; want %q", c.from, c.signal, got, ok, c.to)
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
}

func TestAllowed(t *testing.T) {
	w := Default
	for _, c := range []struct {
		from, signal, kind string
		want               bool
	}{
		{"draft", "start", Human, true},
		{"draft", "start", Engine, true}, // the steps of a split
		{"plan", "start", Engine, true},
		{"plan", "start", Human, false},
		{"code-review", "revise", Human, true},
		{"code-review", "revise", Engine, false},
		{"code-review", "merged", Engine, true}, // the merge detector
		{"code-review", "merged", Human, true},  // you, by hand
		{"code-review", "nonsense", Human, false},
		{"done", "start", Human, false},
	} {
		if got := w.Allowed(c.from, c.signal, c.kind); got != c.want {
			t.Errorf("Allowed(%s, %s, %s) = %v, want %v", c.from, c.signal, c.kind, got, c.want)
		}
	}
	if got := w.Who("code-review", "merged"); len(got) != 2 {
		t.Errorf("Who(review, merged) = %v", got)
	}
	if got := w.Who("plan", "start"); len(got) != 1 || got[0] != Engine {
		t.Errorf("Who(plan, start) = %v", got)
	}
}

func TestValidateRejects(t *testing.T) {
	states := []State{{Name: "a"}, {Name: "b"}}
	dup := Workflow{States: states, Transitions: []Transition{edge("a", "go", "b"), edge("a", "go", "a")}}
	if err := dup.Validate(); err == nil {
		t.Error("duplicate (From, Signal): want error")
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

func TestAbandon(t *testing.T) {
	w := Default
	for _, s := range w.States {
		to, ok := w.Next(s.Name, "abandon")
		final := s.Name == Final || s.Name == Abandoned
		if final && ok {
			t.Errorf("abandon leaves the final state %s", s.Name)
		}
		if !final && (!ok || to != Abandoned) {
			t.Errorf("abandon from %s = %q, %v; want abandoned", s.Name, to, ok)
		}
		if !final && (!w.Allowed(s.Name, "abandon", Human) || w.Allowed(s.Name, "abandon", Engine)) {
			t.Errorf("abandon from %s should be a person's", s.Name)
		}
		if w.IsFinal(s.Name) != final {
			t.Errorf("IsFinal(%s) = %v", s.Name, !final)
		}
	}
}
