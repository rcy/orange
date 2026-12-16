package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The queue's workflow is a state machine. An item's state is the `state:`
// key in its frontmatter; items in progress live directly in .orange/, and
// finished ones (state done) in .orange/completed/. An item moves from one
// state to the next only through a named event, and every move is recorded
// at the end of the item as a pair:
//
//	tx: approve
//
//	# State build 2026-12-16 01:34
//
// You fire an event by adding "tx: <event>" as the item's last non-blank
// line; `orange run` applies it: it sets state: in the frontmatter and
// appends the "# State" line, so the tx: line is no longer last and never
// fires twice. tick fires its own events (claiming, finishing, failing) the
// same way. The tx:/# State pairs are the item's history.
//
// The table is plain data so it could later be loaded from a file (YAML or
// the like); for now it is defaultWorkflow.

// stateDef is one state of the workflow.
type stateDef struct {
	Name  string // what state:, # State lines and the transition table use
	Owner string // who fires the events that leave it: "human" or "tick" ("" for a final state)
	Hint  string // for states waiting on a human: what to do (they're listed as waiting for you)
}

// transition is one edge: the event Event moves an item in From to To.
type transition struct {
	From, Event, To string
}

type workflow struct {
	States      []stateDef
	Transitions []transition
}

// finalState is the state whose items move to completed/.
const finalState = "done"

var defaultWorkflow = workflow{
	States: []stateDef{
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
		{Name: finalState},
	},
	Transitions: []transition{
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

// now is the clock for # State lines; tests replace it.
var now = time.Now

// stamp is the time format of # State lines and ## sections.
const stamp = "2006-01-02 15:04"

// state returns the named state.
func (w workflow) state(name string) (stateDef, bool) {
	for _, s := range w.States {
		if s.Name == name {
			return s, true
		}
	}
	return stateDef{}, false
}

// next returns the state event moves an item in from to.
func (w workflow) next(from, event string) (string, bool) {
	for _, t := range w.Transitions {
		if t.From == from && t.Event == event {
			return t.To, true
		}
	}
	return "", false
}

// events returns the events valid in state from, in table order.
func (w workflow) events(from string) []string {
	var evs []string
	for _, t := range w.Transitions {
		if t.From == from {
			evs = append(evs, t.Event)
		}
	}
	return evs
}

// eventsHint renders the events valid in a state as "tx: a or tx: b".
func (w workflow) eventsHint(from string) string {
	evs := w.events(from)
	if len(evs) == 0 {
		return "no events leave " + from
	}
	for i, e := range evs {
		evs[i] = "tx: " + e
	}
	if len(evs) == 1 {
		return evs[0]
	}
	return strings.Join(evs[:len(evs)-1], ", ") + " or " + evs[len(evs)-1]
}

var eventName = regexp.MustCompile(`^\S+$`)

// validate checks the table: state names are unique, every transition joins
// known states, and no (From, Event) pair appears twice.
func (w workflow) validate() error {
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

// itemState returns the item's state: its frontmatter `state:`, or "draft"
// when there is none (a hand-written file). An unknown value is an error.
func (q queue) itemState(path string) (string, error) {
	fm, err := frontmatter(path)
	if err != nil {
		return "", err
	}
	s := fm["state"]
	if s == "" {
		return "draft", nil
	}
	if _, ok := q.wf.state(s); !ok {
		return "", fmt.Errorf("unknown state %q", s)
	}
	return s, nil
}

// items returns the items in progress: every *.md directly in the queue.
func (q queue) items() []string { return mdFiles(q.root) }

// itemsIn returns the items in state; for the final state, those in
// completed/.
func (q queue) itemsIn(state string) []string {
	if state == finalState {
		return mdFiles(q.completed)
	}
	var out []string
	for _, p := range q.items() {
		if s, err := q.itemState(p); err == nil && s == state {
			out = append(out, p)
		}
	}
	return out
}

var (
	recordLine = regexp.MustCompile(`^(tx|state):\s*(\S+)\s*$`)
	stateMark  = regexp.MustCompile(`^# State (\S+)(?:\s|$)`)
)

// isRecord reports whether line is a "tx:" record, a "# State" line, or a
// legacy "state:" record (written before states moved to the frontmatter).
func isRecord(line string) bool {
	l := strings.TrimSpace(line)
	return recordLine.MatchString(l) || stateMark.MatchString(l)
}

// lastRecordIn returns the last non-blank line of data as a record: kind is
// "tx" or "state" (a "# State" line or a legacy "state:" one), line its
// 1-based line number. kind is "" if that line isn't a record.
func lastRecordIn(data string) (kind, value string, line int) {
	lines := strings.Split(data, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if m := recordLine.FindStringSubmatch(l); m != nil {
			return m[1], m[2], i + 1
		}
		if m := stateMark.FindStringSubmatch(l); m != nil {
			return "state", m[1], i + 1
		}
		return "", "", 0
	}
	return "", "", 0
}

// lastRecord is lastRecordIn for the item at path.
func lastRecord(path string) (kind, value string, line int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", 0
	}
	return lastRecordIn(string(data))
}

// pendingTx returns the event of an item's trailing "tx:" line, or "".
func pendingTx(path string) (string, int) {
	if kind, value, line := lastRecord(path); kind == "tx" {
		return value, line
	}
	return "", 0
}

// stateLine is the "# State" line recording a move to state.
func stateLine(state string) string {
	return "# State " + state + " " + now().Format(stamp)
}

// transitionBody returns data after event moves it to state to: state: set
// in the frontmatter, then "tx: event" (unless data already ends with it)
// and a "# State" line appended, each after a blank line.
func transitionBody(data []byte, to, event string) []byte {
	data = setFrontmatter(data, "state", to)
	kind, value, _ := lastRecordIn(string(data))
	s := strings.TrimRight(string(data), " \t\r\n")
	if kind != "tx" || value != event {
		s += "\n\ntx: " + event
	}
	return []byte(s + "\n\n" + stateLine(to) + "\n")
}

// fire applies event to the item at path, in its current (frontmatter)
// state: one atomic rewrite sets the new state and records the move. An
// item reaching the final state then moves to completed/; fire returns the
// item's path afterwards. Because the rewrite is atomic, the file either
// still ends in the tx: line with the old state, or has the new state and
// its "# State" line, so an event can't fire twice. A failed move to
// completed/ leaves a done item in the queue; advance sweeps it later.
func (q queue) fire(path, event string) (string, error) {
	from, err := q.itemState(path)
	if err != nil {
		return path, err
	}
	to, ok := q.wf.next(from, event)
	if !ok {
		return path, fmt.Errorf("unknown event %q in %s; use %s", event, from, q.wf.eventsHint(from))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return path, err
	}
	if err := writeAtomic(path, transitionBody(data, to, event)); err != nil {
		return path, err
	}
	if to == finalState {
		return q.complete(path)
	}
	return path, nil
}

// complete moves a done item into completed/, refusing to overwrite.
func (q queue) complete(path string) (string, error) {
	dest := filepath.Join(q.completed, filepath.Base(path))
	if filepath.Clean(path) == dest {
		return path, nil
	}
	if _, err := os.Stat(dest); err == nil {
		return path, fmt.Errorf("can't move to %s: it already exists", dest)
	}
	if err := os.Rename(path, dest); err != nil {
		return path, err
	}
	return dest, nil
}

// advance applies every pending "tx:" line in the queue, moves any done
// item still in the queue to completed/, and returns how many could not be
// handled.
func (q queue) advance() (failures int) {
	type pending struct{ path, event string }
	var all []pending
	for _, p := range q.items() {
		if ev, _ := pendingTx(p); ev != "" {
			all = append(all, pending{p, ev})
		}
	}
	for _, p := range all {
		name := filepath.Base(p.path)
		from, _ := q.itemState(p.path)
		dest, err := q.fire(p.path, p.event)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR %s: %v\n", name, err)
			failures++
			continue
		}
		to, _ := q.itemState(dest)
		fmt.Printf("moved %s: %s --%s--> %s\n", name, from, p.event, to)
	}
	// A done item left behind by a failed move.
	for _, p := range q.items() {
		if s, err := q.itemState(p); err != nil || s != finalState {
			continue
		}
		if _, err := q.complete(p); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR %s: %v\n", filepath.Base(p), err)
			failures++
		}
	}
	return failures
}
