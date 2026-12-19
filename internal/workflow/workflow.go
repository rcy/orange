// Package workflow is the queue's state machine. An item's state is the
// `state:` key in its frontmatter; items in progress live directly in
// .orange/, and finished ones (state done) in .orange/completed/. An item
// moves from one state to the next only through a named event, and every
// move is recorded at the end of the item as a pair:
//
//	/approve
//
//	# State build 2026-12-16 01:34
//
// You fire an event by adding "/<event>" as the item's last non-blank line
// (a legacy "tx: <event>" line works too); `orange run` applies it: it sets
// state: in the frontmatter and appends the "# State" line, so the event
// line is no longer last and never fires twice. orange run fires its own
// events (claiming, finishing, failing) the same way. The pairs of /event
// and # State lines are the item's history.
//
// The table is plain data so it could later be loaded from a file (YAML or
// the like); for now it is Default.
package workflow

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// State is one state of the workflow.
type State struct {
	Name  string // what state:, # State lines and the transition table use
	Owner string // who fires the events that leave it: "human" or "tick" ("" for a final state)
	Hint  string // for states waiting on a human: what to do (they're listed as waiting for you)
}

// Transition is one edge: the event Event moves an item in From to To.
type Transition struct {
	From, Event, To string
}

// Workflow is a state machine: its states and the transitions between them.
type Workflow struct {
	States      []State
	Transitions []Transition
}

// Final is the state whose items move to completed/.
const Final = "done"

// Default is the queue's workflow.
var Default = Workflow{
	States: []State{
		{Name: "draft", Owner: "human"},
		{Name: "plan", Owner: "tick"},
		{Name: "planning", Owner: "tick"},
		{Name: "plan-review", Owner: "human", Hint: "review the plan"},
		{Name: "build", Owner: "tick"},
		{Name: "split", Owner: "tick"},
		{Name: "building", Owner: "tick"},
		{Name: "build-blocked", Owner: "human", Hint: "answer the questions"},
		{Name: "build-review", Owner: "human", Hint: "review the branch"},
		{Name: "merge", Owner: "tick"},
		{Name: "merge-blocked", Owner: "human", Hint: "fix the merge"},
		{Name: Final},
	},
	Transitions: []Transition{
		{"draft", "start", "plan"},
		{"plan", "start", "planning"},
		{"planning", "done", "plan-review"},
		{"planning", "fail", "plan"},
		{"plan-review", "approve", "build"},
		{"plan-review", "revise", "plan"},
		{"build", "start", "building"},
		{"build", "split", "split"},
		{"build", "fail", "build-blocked"},
		{"building", "done", "build-review"},
		{"building", "blocked", "build-blocked"},
		{"build-blocked", "retry", "build"},
		{"build-review", "approve", "merge"},
		{"build-review", "revise", "build"},
		{"merge", "done", "done"},
		{"merge", "blocked", "merge-blocked"},
		{"merge-blocked", "retry", "merge"},
		{"split", "done", "done"},
	},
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

// Hint renders the events valid in a state as "/a or /b".
func (w Workflow) Hint(from string) string {
	evs := w.Events(from)
	if len(evs) == 0 {
		return "no events leave " + from
	}
	for i, e := range evs {
		evs[i] = "/" + e
	}
	if len(evs) == 1 {
		return evs[0]
	}
	return strings.Join(evs[:len(evs)-1], ", ") + " or " + evs[len(evs)-1]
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
		k := [2]string{t.From, t.Event}
		if seen[k] {
			errs = append(errs, fmt.Errorf("event %q appears twice from %q", t.Event, t.From))
		}
		seen[k] = true
	}
	return errors.Join(errs...)
}
