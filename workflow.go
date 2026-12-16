package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"orange/internal/workflow"
)

// The workflow's states and transitions are in internal/workflow; this file
// applies them to item files.

// now is the clock for # State lines; tests replace it.
var now = time.Now

// stamp is the time format of # State lines and ## sections.
const stamp = "2006-01-02 15:04"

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
	if _, ok := q.wf.State(s); !ok {
		return "", fmt.Errorf("unknown state %q", s)
	}
	return s, nil
}

// items returns the items in progress: every *.md directly in the queue.
func (q queue) items() []string { return mdFiles(q.root) }

// itemsIn returns the items in state; for the final state, those in
// completed/.
func (q queue) itemsIn(state string) []string {
	if state == workflow.Final {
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
	to, ok := q.wf.Next(from, event)
	if !ok {
		return path, fmt.Errorf("unknown event %q in %s; use %s", event, from, q.wf.Hint(from))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return path, err
	}
	if err := writeAtomic(path, transitionBody(data, to, event)); err != nil {
		return path, err
	}
	if to == workflow.Final {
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
		if s, err := q.itemState(p); err != nil || s != workflow.Final {
			continue
		}
		if _, err := q.complete(p); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR %s: %v\n", filepath.Base(p), err)
			failures++
		}
	}
	return failures
}
