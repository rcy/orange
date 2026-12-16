package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixClock makes # State lines read "2026-12-16 01:34" for the test.
func fixClock(t *testing.T) string {
	t.Helper()
	old := now
	now = func() time.Time { return time.Date(2026, 12, 16, 1, 34, 0, 0, time.Local) }
	t.Cleanup(func() { now = old })
	return "2026-12-16 01:34"
}

func TestDefaultWorkflowValid(t *testing.T) {
	if err := defaultWorkflow.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestItemState(t *testing.T) {
	q := newTestQueue(t)
	for _, c := range []struct{ body, want string }{
		{"no frontmatter\n", "draft"},
		{"---\nrepo: /x\n---\nbody\n", "draft"},
		{"---\nstate: plan\n---\nbody\n\n## Plan (x)\n\nstuff\n", "plan"},
		{"---\nstate: plan\n---\nbody\nstate: build\n", "plan"},
	} {
		p := filepath.Join(q.root, "a.md")
		write(t, p, c.body)
		if got, err := q.itemState(p); err != nil || got != c.want {
			t.Errorf("itemState(%q) = %q, %v; want %q", c.body, got, err, c.want)
		}
	}
	p := filepath.Join(q.root, "a.md")
	write(t, p, "---\nstate: bogus\n---\n")
	if _, err := q.itemState(p); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("unknown state: got %v", err)
	}
}

func TestWorkflowNext(t *testing.T) {
	w := defaultWorkflow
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
		if got, ok := w.next(c.from, c.event); !ok || got != c.to {
			t.Errorf("next(%s, %s) = %q, %v; want %q", c.from, c.event, got, ok, c.to)
		}
	}
	if _, ok := w.next("draft", "approve"); ok {
		t.Error("approve from draft: want not ok")
	}
	if _, ok := w.next("plan-review", "nonsense"); ok {
		t.Error("unknown event: want not ok")
	}
	if got := w.eventsHint("plan-review"); got != "tx: approve or tx: revise" {
		t.Errorf("eventsHint = %q", got)
	}
}

func TestValidateRejects(t *testing.T) {
	states := []stateDef{{Name: "a"}, {Name: "b"}}
	dup := workflow{States: states, Transitions: []transition{{"a", "go", "b"}, {"a", "go", "a"}}}
	if err := dup.validate(); err == nil {
		t.Error("duplicate (From, Event): want error")
	}
	unknown := workflow{States: states, Transitions: []transition{{"a", "go", "c"}}}
	if err := unknown.validate(); err == nil {
		t.Error("unknown To: want error")
	}
	dupState := workflow{States: []stateDef{{Name: "a"}, {Name: "a"}}}
	if err := dupState.validate(); err == nil {
		t.Error("duplicate state: want error")
	}
}

func TestLastRecord(t *testing.T) {
	for _, c := range []struct{ body, kind, value string }{
		{"text\n\ntx: approve\n\n  \n", "tx", "approve"},
		{"text\ntx:approve", "tx", "approve"},
		{"text\n  state: build  \n", "state", "build"},
		{"text\n\ntx: approve\n\n# State build 2026-12-16 01:34\n", "state", "build"},
		{"text\ntx: approve\nmore text\n", "", ""},
		{"just text\n", "", ""},
		{"", "", ""},
	} {
		p := writeItem(t, c.body)
		kind, value, _ := lastRecord(p)
		if kind != c.kind || value != c.value {
			t.Errorf("lastRecord(%q) = %q, %q; want %q, %q", c.body, kind, value, c.kind, c.value)
		}
		if ev, _ := pendingTx(p); (ev != "") != (c.kind == "tx") {
			t.Errorf("pendingTx(%q) = %q", c.body, ev)
		}
	}
	if _, _, line := lastRecord(writeItem(t, "a\n\ntx: start\n\n")); line != 3 {
		t.Errorf("line = %d, want 3", line)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAdvance(t *testing.T) {
	ts := fixClock(t)
	q := newTestQueue(t)
	p := filepath.Join(q.root, "1-a.md")
	write(t, p, "Do a thing.\n\ntx: start\n")
	if f := q.advance(); f != 0 {
		t.Fatalf("failures = %d", f)
	}
	got := readFile(t, p)
	if want := "---\nstate: plan\n---\nDo a thing.\n\ntx: start\n\n# State plan " + ts + "\n"; got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}

	// Running again changes nothing.
	if f := q.advance(); f != 0 {
		t.Fatalf("second run failures = %d", f)
	}
	if again := readFile(t, p); again != got {
		t.Fatalf("second run changed the file: %q", again)
	}
	if n := len(q.itemsIn("plan")); n != 1 {
		t.Fatalf("%d items in plan, want 1", n)
	}
}

func TestAdvanceSweepsDone(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.root, "1-a.md")
	write(t, p, "---\nstate: done\n---\nx\n")
	if f := q.advance(); f != 0 {
		t.Fatalf("failures = %d", f)
	}
	if _, err := os.Stat(filepath.Join(q.completed, "1-a.md")); err != nil {
		t.Fatal("done item not moved to completed/")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("done item still in the queue")
	}
}

func TestAdvanceInvalidEvent(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.root, "2-b.md")
	write(t, p, "---\nstate: plan-review\n---\nReq.\n\n## Plan (x)\n\nplan\n\ntx: aprove\n")
	if f := q.advance(); f != 1 {
		t.Fatalf("failures = %d, want 1", f)
	}
	if s, _ := q.itemState(p); s != "plan-review" {
		t.Fatalf("invalid event changed the state to %q", s)
	}
	lines := q.waitingLines()
	if len(lines) != 1 || !strings.Contains(lines[0], p+":10: plan-review: unknown event \"aprove\" in plan-review; use tx: approve or tx: revise") {
		t.Fatalf("waiting lines = %q", lines)
	}
}

func TestFire(t *testing.T) {
	ts := fixClock(t)
	q := newTestQueue(t)
	p := filepath.Join(q.root, "3-c.md")
	write(t, p, "---\nrepo: /x\nstate: plan\n---\nReq.")
	dest, err := q.fire(p, "start")
	if err != nil {
		t.Fatal(err)
	}
	if dest != p {
		t.Fatalf("dest = %s, want %s", dest, p)
	}
	if got := readFile(t, dest); got != "---\nrepo: /x\nstate: planning\n---\nReq.\n\ntx: start\n\n# State planning "+ts+"\n" {
		t.Fatalf("content = %q", got)
	}

	// A section, then the next event.
	if err := appendSection(dest, "Plan", "the plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.fire(dest, "done"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); !strings.HasSuffix(got, "the plan\n\ntx: done\n\n# State plan-review "+ts+"\n") {
		t.Fatalf("content = %q", got)
	}

	// Already ends with the tx: line (a human's): no second one.
	write(t, dest, "---\nstate: plan-review\n---\nReq.\n\ntx: approve\n")
	if _, err := q.fire(dest, "approve"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "---\nstate: build\n---\nReq.\n\ntx: approve\n\n# State build "+ts+"\n" {
		t.Fatalf("content = %q", got)
	}

	if _, err := q.fire(dest, "approve"); err == nil {
		t.Fatal("approve from build: want error")
	}
}

func TestFireToDone(t *testing.T) {
	ts := fixClock(t)
	for _, from := range []string{"merge", "split"} {
		q := newTestQueue(t)
		p := filepath.Join(q.root, "4-d.md")
		write(t, p, "---\nstate: "+from+"\n---\nReq.\n")
		dest, err := q.fire(p, "done")
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(q.completed, "4-d.md"); dest != want {
			t.Fatalf("%s: dest = %s, want %s", from, dest, want)
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s: still in the queue", from)
		}
		if got := readFile(t, dest); !strings.HasSuffix(got, "tx: done\n\n# State done "+ts+"\n") {
			t.Fatalf("%s: content = %q", from, got)
		}
		if n := len(q.itemsIn("done")); n != 1 {
			t.Fatalf("%s: %d done items, want 1", from, n)
		}
	}
}
