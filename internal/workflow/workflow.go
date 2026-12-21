// Package workflow is orange's state machine: the states an item moves
// through, and the events that move it. It is plain data, applied by the
// service's Item aggregate (internal/domain), which records every move in
// the event log.
//
// Each state has an owner, who acts next on items in it: a human (you:
// approve a plan, answer questions, review a branch) or the engine (plan,
// code, notice a merge). Each transition says who may fire its event; by
// default that's the owner of the state it leaves, but some are shared:
// the engine fires merged when it sees a branch land, and you can too.
//
// The table could later be loaded from a file; for now it is Default.
package workflow

import (
	"errors"
	"fmt"
	"regexp"
)

// State is one state of the workflow.
type State struct {
	Name  string // the state's name, as events and the API use it
	Owner string // who acts next on items in it: Human or Engine; "" for a final state
	Hint  string // for states waiting on a human: what to do
}

// Who may fire a transition's event.
const (
	Human  = "human"
	Engine = "engine"
)

// Transition is one edge: the event Event moves an item in From to To. By
// lists who may fire it (Human, Engine); empty means the owner of From.
type Transition struct {
	From, Event, To string
	By              []string
}

// Workflow is a state machine: its states and the transitions between them.
type Workflow struct {
	States      []State
	Transitions []Transition
}

// Final is the state whose items are done.
const Final = "done"

func edge(from, event, to string, by ...string) Transition {
	return Transition{From: from, Event: event, To: to, By: by}
}

// Default is the orange service's workflow. Review and merge happen on the
// forge: a coded item waits in code-review until its branch has landed, which
// the engine detects (or you say, with merged).
var Default = Workflow{
	States: []State{
		{Name: "draft", Owner: Human, Hint: "write it"},
		{Name: "plan", Owner: Engine},
		{Name: "planning", Owner: Engine},
		{Name: "plan-blocked", Owner: Human, Hint: "see why planning failed"},
		{Name: "plan-review", Owner: Human, Hint: "review the plan"},
		{Name: "code", Owner: Engine},
		{Name: "split", Owner: Engine},
		{Name: "coding", Owner: Engine},
		{Name: "code-blocked", Owner: Human, Hint: "answer the questions"},
		{Name: "code-review", Owner: Human, Hint: "review and merge the branch on the forge"},
		{Name: Final},
	},
	Transitions: []Transition{
		edge("draft", "start", "plan"),
		edge("plan", "start", "planning"),
		edge("planning", "done", "plan-review"),
		edge("planning", "fail", "plan-blocked"),
		edge("plan-blocked", "retry", "plan"),
		edge("plan-review", "approve", "code"),
		edge("plan-review", "revise", "plan"),
		edge("code", "start", "coding"),
		edge("code", "split", "split"), // unused until splits return (stage 3)
		edge("code", "fail", "code-blocked"),
		edge("coding", "done", "code-review"),
		edge("coding", "blocked", "code-blocked"),
		edge("code-blocked", "retry", "code"),
		edge("code-review", "revise", "code"),
		edge("code-review", "merged", Final, Engine, Human),
		edge("split", "done", Final),
	},
}

// OwnerKind is who acts on items in a state with owner: Human or Engine,
// or "" for a final state.
func OwnerKind(owner string) string { return owner }

// Allowed reports whether an actor of kind may fire event in state from:
// the transition's By, or else the owner of from.
func (w Workflow) Allowed(from, event, kind string) bool {
	for _, tr := range w.Transitions {
		if tr.From != from || tr.Event != event {
			continue
		}
		if len(tr.By) == 0 {
			st, _ := w.State(from)
			return OwnerKind(st.Owner) == kind
		}
		for _, b := range tr.By {
			if b == kind {
				return true
			}
		}
		return false
	}
	return false
}

// Who returns who may fire event in state from, for messages.
func (w Workflow) Who(from, event string) []string {
	for _, tr := range w.Transitions {
		if tr.From == from && tr.Event == event {
			if len(tr.By) > 0 {
				return tr.By
			}
			st, _ := w.State(from)
			return []string{OwnerKind(st.Owner)}
		}
	}
	return nil
}

// State returns the named state.
func (w Workflow) State(name string) (State, bool) {
	for _, s := range w.States {
		if s.Name == name {
			return s, true
		}
	}
	return State{}, false
}

// Next returns the state event moves an item in from to.
func (w Workflow) Next(from, event string) (string, bool) {
	for _, t := range w.Transitions {
		if t.From == from && t.Event == event {
			return t.To, true
		}
	}
	return "", false
}

// Events returns the events valid in state from, in table order.
func (w Workflow) Events(from string) []string {
	var evs []string
	for _, t := range w.Transitions {
		if t.From == from {
			evs = append(evs, t.Event)
		}
	}
	return evs
}

var eventName = regexp.MustCompile(`^\S+$`)

// Validate checks the table: state names are unique, every transition joins
// known states, and no (From, Event) pair appears twice.
func (w Workflow) Validate() error {
	var errs []error
	names := map[string]bool{}
	for _, s := range w.States {
		if s.Name == "" {
			errs = append(errs, errors.New("a state has no name"))
		}
		if names[s.Name] {
			errs = append(errs, fmt.Errorf("duplicate state %q", s.Name))
		}
		names[s.Name] = true
	}
	seen := map[[2]string]bool{}
	for _, t := range w.Transitions {
		if !names[t.From] {
			errs = append(errs, fmt.Errorf("transition %s --%s--> %s: unknown state %q", t.From, t.Event, t.To, t.From))
		}
		if !names[t.To] {
			errs = append(errs, fmt.Errorf("transition %s --%s--> %s: unknown state %q", t.From, t.Event, t.To, t.To))
		}
		if !eventName.MatchString(t.Event) {
			errs = append(errs, fmt.Errorf("transition %s --%s--> %s: bad event name", t.From, t.Event, t.To))
		}
		for _, b := range t.By {
			if b != Human && b != Engine {
				errs = append(errs, fmt.Errorf("transition %s --%s--> %s: By %q is not %q or %q", t.From, t.Event, t.To, b, Human, Engine))
			}
		}
		k := [2]string{t.From, t.Event}
		if seen[k] {
			errs = append(errs, fmt.Errorf("event %q appears twice from %q", t.Event, t.From))
		}
		seen[k] = true
	}
	return errors.Join(errs...)
}
