package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultWorkflowValid(t *testing.T) {
	if err := defaultWorkflow.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestEveryFolderHasAState(t *testing.T) {
	q := newQueue(t.TempDir())
	for _, dir := range []string{q.draft, q.ready, q.planning, q.planned, q.approved, q.split,
		q.hacking, q.blocked, q.review, q.accepted, q.mergeBlocked, q.done} {
		if _, ok := q.stateOf(dir); !ok {
			t.Errorf("no state for %s", dir)
		}
	}
	if n := len(q.folders()); n != 12 {
		t.Errorf("got %d folders, want 12", n)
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
	states := []stateDef{{Name: "a", Dir: "a"}, {Name: "b", Dir: "b"}}
	dup := workflow{States: states, Transitions: []transition{{"a", "go", "b"}, {"a", "go", "a"}}}
	if err := dup.validate(); err == nil {
		t.Error("duplicate (From, Event): want error")
	}
	unknown := workflow{States: states, Transitions: []transition{{"a", "go", "c"}}}
	if err := unknown.validate(); err == nil {
		t.Error("unknown To: want error")
	}
}

func TestLastRecord(t *testing.T) {
	for _, c := range []struct{ body, kind, value string }{
		{"text\n\ntx: approve\n\n  \n", "tx", "approve"},
		{"text\ntx:approve", "tx", "approve"},
		{"text\n  state: build  \n", "state", "build"},
		{"text\ntx: approve\nmore text\n", "", ""},
		{"just text\n", "", ""},
		{"", "", ""},
	} {
		kind, value, _ := lastRecord(writeItem(t, c.body))
		if kind != c.kind || value != c.value {
			t.Errorf("lastRecord(%q) = %q, %q; want %q, %q", c.body, kind, value, c.kind, c.value)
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
	q := newTestQueue(t)
	write(t, filepath.Join(q.draft, "1-a.md"), "Do a thing.\n\nstate: draft\ntx: start\n")
	if f := q.advance(); f != 0 {
		t.Fatalf("failures = %d", f)
	}
	moved := filepath.Join(q.ready, "1-a.md")
	got := readFile(t, moved)
	if want := "Do a thing.\n\nstate: draft\ntx: start\nstate: plan\n"; got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(q.draft, "1-a.md")); !os.IsNotExist(err) {
		t.Fatal("still in draft")
	}

	// Running again changes nothing.
	if f := q.advance(); f != 0 {
		t.Fatalf("second run failures = %d", f)
	}
	if again := readFile(t, moved); again != got {
		t.Fatalf("second run changed the file: %q", again)
	}
	if n := len(mdFiles(q.ready)); n != 1 {
		t.Fatalf("%d items in plan, want 1", n)
	}
}

func TestAdvanceInvalidEvent(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.planned, "2-b.md")
	write(t, p, "Req.\n\n## Plan (x)\n\nplan\n\ntx: aprove\n")
	if f := q.advance(); f != 1 {
		t.Fatalf("failures = %d, want 1", f)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("invalid event moved the item")
	}
	lines := q.waitingLines()
	if len(lines) != 1 || !strings.Contains(lines[0], p+":7: 3-PLAN-REVIEW: unknown event \"aprove\" in plan-review; use tx: approve or tx: revise") {
		t.Fatalf("waiting lines = %q", lines)
	}
}

func TestFire(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.ready, "3-c.md")
	write(t, p, "Req.\n\nstate: plan")
	dest, err := q.fire(p, "start")
	if err != nil {
		t.Fatal(err)
	}
	if dest != filepath.Join(q.planning, "3-c.md") {
		t.Fatalf("dest = %s", dest)
	}
	if got := readFile(t, dest); got != "Req.\n\nstate: plan\ntx: start\nstate: planning\n" {
		t.Fatalf("content = %q", got)
	}

	// A section, then the next event: records follow a blank line.
	if err := appendSection(dest, "Plan", "the plan"); err != nil {
		t.Fatal(err)
	}
	dest, err = q.fire(dest, "done")
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); !strings.HasSuffix(got, "the plan\n\ntx: done\nstate: plan-review\n") {
		t.Fatalf("content = %q", got)
	}

	// Already ends with the tx: line: no second one.
	write(t, dest, "Req.\n\ntx: approve\n")
	dest, err = q.fire(dest, "approve")
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); got != "Req.\n\ntx: approve\nstate: build\n" {
		t.Fatalf("content = %q", got)
	}

	if _, err := q.fire(dest, "approve"); err == nil {
		t.Fatal("approve from build: want error")
	}
}
