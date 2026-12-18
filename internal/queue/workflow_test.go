package queue

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orange/internal/item"
)

// fixClock makes # State lines read "2026-12-16 01:34" for the test.
func fixClock(t *testing.T) string {
	t.Helper()
	old := item.Now
	item.Now = func() time.Time { return time.Date(2026, 12, 16, 1, 34, 0, 0, time.Local) }
	t.Cleanup(func() { item.Now = old })
	return "2026-12-16 01:34"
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
	// A legacy "tx: start" line still advances, and gets no second event line.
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
	if len(lines) != 1 || !strings.Contains(lines[0], p+":10: plan-review: unknown event \"aprove\" in plan-review; use /approve or /revise") {
		t.Fatalf("waiting lines = %q", lines)
	}
}

func TestAdvanceSlashEvent(t *testing.T) {
	ts := fixClock(t)
	q := newTestQueue(t)
	p := filepath.Join(q.root, "1-a.md")
	write(t, p, "Do a thing.\n\n/start\n")
	r := filepath.Join(q.root, "2-b.md")
	write(t, r, "---\nstate: plan-review\n---\nReq.\n\n## Plan (x)\n\nplan\n\n/approve\n")
	if f := q.advance(); f != 0 {
		t.Fatalf("failures = %d", f)
	}
	got := readFile(t, p)
	if want := "---\nstate: plan\n---\nDo a thing.\n\n/start\n\n# State plan " + ts + "\n"; got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
	if s, _ := q.itemState(r); s != "build" {
		t.Fatalf("/approve: state = %q, want build", s)
	}
	if body := readFile(t, r); strings.Contains(body, "tx: approve") || strings.Count(body, "/approve") != 1 {
		t.Fatalf("/approve: event line added: %q", body)
	}
}

func TestAdvanceInvalidSlashEvent(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.root, "2-b.md")
	write(t, p, "---\nstate: plan-review\n---\nReq.\n\n## Plan (x)\n\nplan\n\n/aprove\n")
	if f := q.advance(); f != 1 {
		t.Fatalf("failures = %d, want 1", f)
	}
	if s, _ := q.itemState(p); s != "plan-review" {
		t.Fatalf("invalid event changed the state to %q", s)
	}
	lines := q.waitingLines()
	if len(lines) != 1 || !strings.Contains(lines[0], p+":10: plan-review: unknown event \"aprove\" in plan-review; use ") {
		t.Fatalf("waiting lines = %q", lines)
	}
}

func TestAdvanceSlashNearMiss(t *testing.T) {
	q := newTestQueue(t)
	p := filepath.Join(q.root, "2-b.md")
	write(t, p, "---\nstate: plan-review\n---\nReq.\n\n## Plan (x)\n\nplan\n\n/approve now\n")
	if f := q.advance(); f != 0 {
		t.Fatalf("failures = %d, want 0", f)
	}
	if s, _ := q.itemState(p); s != "plan-review" {
		t.Fatalf("state = %q, want plan-review", s)
	}
	lines := q.waitingLines()
	if len(lines) != 1 || strings.Contains(lines[0], "unknown event") {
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
	if got := readFile(t, dest); got != "---\nrepo: /x\nstate: planning\n---\nReq.\n\n/start\n\n# State planning "+ts+"\n" {
		t.Fatalf("content = %q", got)
	}

	// A section, then the next event.
	if err := item.AppendSection(dest, "Plan", "the plan"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.fire(dest, "done"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, dest); !strings.HasSuffix(got, "the plan\n\n/done\n\n# State plan-review "+ts+"\n") {
		t.Fatalf("content = %q", got)
	}

	// Already ends with a legacy tx: line (a human's): no second one.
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
		if got := readFile(t, dest); !strings.HasSuffix(got, "/done\n\n# State done "+ts+"\n") {
			t.Fatalf("%s: content = %q", from, got)
		}
		if n := len(q.itemsIn("done")); n != 1 {
			t.Fatalf("%s: %d done items, want 1", from, n)
		}
	}
}
