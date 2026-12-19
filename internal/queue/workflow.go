package queue

import (
	"fmt"
	"os"
	"path/filepath"

	"orange/internal/item"
	"orange/internal/workflow"
)

// The workflow's states and transitions are in internal/workflow; itemState,
// fire and advance apply them to item files.

// itemState returns the item's state: its frontmatter `state:`, or "draft"
// when there is none (a hand-written file). An unknown value is an error.
func (q Queue) itemState(path string) (string, error) {
	fm, err := item.Frontmatter(path)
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
func (q Queue) items() []string { return item.MdFiles(q.root) }

// itemsIn returns the items in state; for the final state, those in
// completed/.
func (q Queue) itemsIn(state string) []string {
	if state == workflow.Final {
		return item.MdFiles(q.completed)
	}
	var out []string
	for _, p := range q.items() {
		if s, err := q.itemState(p); err == nil && s == state {
			out = append(out, p)
		}
	}
	return out
}

// fire applies event to the item at path, in its current (frontmatter)
// state: one atomic rewrite sets the new state and records the move. An
// item reaching the final state then moves to completed/; fire returns the
// item's path afterwards. Because the rewrite is atomic, the file either
// still ends in the event line with the old state, or has the new state and
// its "# State" line, so an event can't fire twice. A failed move to
// completed/ leaves a done item in the queue; advance sweeps it later.
func (q Queue) fire(path, event string) (string, error) {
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
	if err := item.WriteAtomic(path, item.TransitionBody(data, to, event)); err != nil {
		return path, err
	}
	if to == workflow.Final {
		return q.complete(path)
	}
	return path, nil
}

// complete moves a done item into completed/, refusing to overwrite.
func (q Queue) complete(path string) (string, error) {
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

// advance applies every pending "/event" line (or legacy "tx:" line) in the
// queue, moves any done item still in the queue to completed/, and returns
// how many could not be handled.
func (q Queue) advance() (failures int) {
	type pending struct{ path, event string }
	var all []pending
	for _, p := range q.items() {
		if ev, _ := item.PendingEvent(p); ev != "" {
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
