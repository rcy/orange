// Package workflow is orange's state machine: the states an item moves
// through, and the signals that move it. It is plain data, applied by the
// service's Item aggregate (internal/domain), which records every move in
// the event log.
//
// Each state has an owner, who acts next on items in it: a human (you:
// approve a plan, answer questions, review a branch) or the engine (plan,
// code, notice a merge). Each transition says who may fire its signal; by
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

// Who may fire a transition's signal.
const (
	Human  = "human"
	Engine = "engine"
)

// Transition is one edge: the signal Signal moves an item in From to To. By
// lists who may fire it (Human, Engine); empty means the owner of From.
type Transition struct {
	From, Signal, To string
	By               []string
}

// Workflow is a state machine: its states and the transitions between them.
type Workflow struct {
	States      []State
	Transitions []Transition
}

// Final is the state whose items are done: their work landed.
const Final = "done"

// Abandoned is the state of items given up on (the abandon signal, which a
// person may fire from any state but the final ones).
const Abandoned = "abandoned"

func edge(from, signal, to string, by ...string) Transition {
	return Transition{From: from, Signal: signal, To: to, By: by}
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
		{Name: "merge-conflict", Owner: Engine},
		{Name: "merge-conflict-resolving", Owner: Engine},
		{Name: Final},
		{Name: Abandoned},
	},
	Transitions: []Transition{
		edge("draft", "start", "plan", Human, Engine), // the engine starts the steps of a split
		edge("plan", "start", "planning"),
		edge("planning", "done", "plan-review"),
		edge("planning", "fail", "plan-blocked"),
		edge("plan-blocked", "retry", "plan"),
		edge("plan-review", "approve", "code"),
		edge("plan-review", "revise", "plan"),
		edge("code", "start", "coding"),
		edge("code", "split", "split"), // an approved split: its steps are done one at a time
		edge("code", "fail", "code-blocked"),
		edge("coding", "done", "code-review"),
		edge("coding", "blocked", "code-blocked"),
		edge("code-blocked", "retry", "code"),
		edge("code-review", "revise", "code"),
		edge("code-review", "merged", Final, Engine, Human),
		// The base moved and the branch no longer merges cleanly: found
		// when coding starts, or while the branch is in review. An agent
		// merges the base in, resolving the conflicts, then the item goes
		// back where it was (review, or coding).
		edge("coding", "conflict", "merge-conflict"),
		edge("code-review", "conflict", "merge-conflict", Engine),
		edge("merge-conflict", "start", "merge-conflict-resolving"),
		edge("merge-conflict-resolving", "done", "code-review"),
		edge("merge-conflict-resolving", "resume", "code"),
		edge("merge-conflict-resolving", "blocked", "code-blocked"),
		edge("split", "done", Final),
	},
}

func init() { Default.Transitions = append(Default.Transitions, abandonEdges(Default)...) }

// abandonEdges are the abandon signal from every state that has a way out
// (so not done, and not abandoned itself) to Abandoned, fired by a person.
func abandonEdges(w Workflow) []Transition {
	var out []Transition
	for _, s := range w.States {
		if len(w.Signals(s.Name)) > 0 {
			out = append(out, edge(s.Name, "abandon", Abandoned, Human))
		}
	}
	return out
}

// IsSignal reports whether name is a signal of some transition.
func (w Workflow) IsSignal(name string) bool {
	for _, t := range w.Transitions {
		if t.Signal == name {
			return true
		}
	}
	return false
}

// IsFinal reports whether no signal leaves state: an item in it is
// finished (done or abandoned).
func (w Workflow) IsFinal(state string) bool { return len(w.Signals(state)) == 0 }

// OwnerKind is who acts on items in a state with owner: Human or Engine,
// or "" for a final state.
func OwnerKind(owner string) string { return owner }

// Allowed reports whether an actor of kind may fire signal in state from:
// the transition's By, or else the owner of from.
func (w Workflow) Allowed(from, signal, kind string) bool {
	for _, tr := range w.Transitions {
		if tr.From != from || tr.Signal != signal {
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

// Who returns who may fire signal in state from, for messages.
func (w Workflow) Who(from, signal string) []string {
	for _, tr := range w.Transitions {
		if tr.From == from && tr.Signal == signal {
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

// Next returns the state signal moves an item in from to.
func (w Workflow) Next(from, signal string) (string, bool) {
	for _, t := range w.Transitions {
		if t.From == from && t.Signal == signal {
			return t.To, true
		}
	}
	return "", false
}

// Signals returns the signals valid in state from, in table order.
func (w Workflow) Signals(from string) []string {
	var evs []string
	for _, t := range w.Transitions {
		if t.From == from {
			evs = append(evs, t.Signal)
		}
	}
	return evs
}

var signalName = regexp.MustCompile(`^\S+$`)

// Validate checks the table: state names are unique, every transition joins
// known states, and no (From, Signal) pair appears twice.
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
			errs = append(errs, fmt.Errorf("transition %s --%s--> %s: unknown state %q", t.From, t.Signal, t.To, t.From))
		}
		if !names[t.To] {
			errs = append(errs, fmt.Errorf("transition %s --%s--> %s: unknown state %q", t.From, t.Signal, t.To, t.To))
		}
		if !signalName.MatchString(t.Signal) {
			errs = append(errs, fmt.Errorf("transition %s --%s--> %s: bad signal name", t.From, t.Signal, t.To))
		}
		for _, b := range t.By {
			if b != Human && b != Engine {
				errs = append(errs, fmt.Errorf("transition %s --%s--> %s: By %q is not %q or %q", t.From, t.Signal, t.To, b, Human, Engine))
			}
		}
		k := [2]string{t.From, t.Signal}
		if seen[k] {
			errs = append(errs, fmt.Errorf("signal %q appears twice from %q", t.Signal, t.From))
		}
		seen[k] = true
	}
	return errors.Join(errs...)
}
