package workflow

import "testing"

func TestDefaultWorkflowValid(t *testing.T) {
	if err := Default.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowNext(t *testing.T) {
	w := Default
	for _, c := range []struct{ from, event, to string }{
		{"draft", "start", "plan"},
		{"plan", "start", "planning"},
		{"planning", "done", "plan-review"},
		{"planning", "fail", "plan"},
		{"plan-review", "approve", "build"},
		{"build-review", "approve", "merge"},
		{"merge-blocked", "retry", "merge"},
		{"split", "done", "done"},
	} {
		if got, ok := w.Next(c.from, c.event); !ok || got != c.to {
			t.Errorf("Next(%s, %s) = %q, %v; want %q", c.from, c.event, got, ok, c.to)
		}
	}
	if _, ok := w.Next("draft", "approve"); ok {
		t.Error("approve from draft: want not ok")
	}
	if _, ok := w.Next("plan-review", "nonsense"); ok {
		t.Error("unknown event: want not ok")
	}
	if got := w.Hint("plan-review"); got != "tx: approve or tx: revise" {
		t.Errorf("Hint = %q", got)
	}
}

func TestValidateRejects(t *testing.T) {
	states := []State{{Name: "a"}, {Name: "b"}}
	dup := Workflow{States: states, Transitions: []Transition{{"a", "go", "b"}, {"a", "go", "a"}}}
	if err := dup.Validate(); err == nil {
		t.Error("duplicate (From, Event): want error")
	}
	unknown := Workflow{States: states, Transitions: []Transition{{"a", "go", "c"}}}
	if err := unknown.Validate(); err == nil {
		t.Error("unknown To: want error")
	}
	dupState := Workflow{States: []State{{Name: "a"}, {Name: "a"}}}
	if err := dupState.Validate(); err == nil {
		t.Error("duplicate state: want error")
	}
}
