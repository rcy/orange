package item

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeItem(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "item.md")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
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

func TestFrontmatter(t *testing.T) {
	cases := []struct {
		name, body string
		want       map[string]string
	}{
		{"keys", "---\nrepo: /src/app  \ntest: go test ./...\n---\nbody\n",
			map[string]string{"repo": "/src/app", "test": "go test ./..."}},
		{"colon in value", "---\ntest: sh -c 'a: b'\n---\n", map[string]string{"test": "sh -c 'a: b'"}},
		{"no frontmatter", "repo: /a\nbody\n", map[string]string{}},
		{"after frontmatter", "---\ntitle: x\n---\nrepo: /a\n", map[string]string{"title": "x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Frontmatter(writeItem(t, c.body))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
		})
	}
}

func TestSetFrontmatter(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"body\n", "---\nstate: plan\n---\nbody\n"},
		{"", "---\nstate: plan\n---\n"},
		{"---\nrepo: /x\n---\nbody\n", "---\nrepo: /x\nstate: plan\n---\nbody\n"},
		{"---\nrepo: /x\nstate: draft\ntest: go test\n---\nbody\nstate: build\n",
			"---\nrepo: /x\nstate: plan\ntest: go test\n---\nbody\nstate: build\n"},
		{"---\nnot closed\n", "---\nstate: plan\n---\n---\nnot closed\n"},
	} {
		if got := string(SetFrontmatter([]byte(c.in), "state", "plan")); got != c.want {
			t.Errorf("SetFrontmatter(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.md")
	write(t, p, "old")
	if err := WriteAtomic(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != "new" {
		t.Fatalf("content = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left files behind: %v", entries)
	}
}

func TestLastRecord(t *testing.T) {
	for _, c := range []struct{ body, kind, value string }{
		{"text\n\ntx: approve\n\n  \n", "event", "approve"},
		{"text\ntx:approve", "event", "approve"},
		{"text\n  state: build  \n", "state", "build"},
		{"text\n\ntx: approve\n\n# State build 2026-12-16 01:34\n", "state", "build"},
		{"text\ntx: approve\nmore text\n", "", ""},
		{"just text\n", "", ""},
		{"", "", ""},
		{"text\n\n/approve\n\n", "event", "approve"},
		{"text\n  /start  \n", "event", "start"},
		{"text\n/approve\n\n# State build 2026-12-16 01:34\n", "state", "build"},
		{"text\n/usr/bin/env\n", "", ""},
		{"text\n/ approve\n", "", ""},
		{"text\n/approve now\n", "", ""},
		{"text\n/\n", "", ""},
		{"text\n/1abc\n", "", ""},
	} {
		p := writeItem(t, c.body)
		kind, value, _ := LastRecord(p)
		if kind != c.kind || value != c.value {
			t.Errorf("LastRecord(%q) = %q, %q; want %q, %q", c.body, kind, value, c.kind, c.value)
		}
		if ev, _ := PendingEvent(p); (ev != "") != (c.kind == "event") {
			t.Errorf("PendingEvent(%q) = %q", c.body, ev)
		}
	}
	if _, _, line := LastRecord(writeItem(t, "a\n\ntx: start\n\n")); line != 3 {
		t.Errorf("line = %d, want 3", line)
	}
	if _, _, line := LastRecord(writeItem(t, "a\n\n/start\n\n")); line != 3 {
		t.Errorf("/start line = %d, want 3", line)
	}
}

func TestTransitionBody(t *testing.T) {
	old := Now
	Now = func() time.Time { return time.Date(2026, 12, 16, 1, 34, 0, 0, time.Local) }
	t.Cleanup(func() { Now = old })
	in := []byte("---\nstate: plan-review\n---\nReq.\n\n/approve\n")
	if got, want := string(TransitionBody(in, "build", "approve")),
		"---\nstate: build\n---\nReq.\n\n/approve\n\n# State build 2026-12-16 01:34\n"; got != want {
		t.Errorf("matching /event: got %q, want %q", got, want)
	}
	if got, want := string(TransitionBody(in, "plan", "revise")),
		"---\nstate: plan\n---\nReq.\n\n/approve\n\n/revise\n\n# State plan 2026-12-16 01:34\n"; got != want {
		t.Errorf("other event: got %q, want %q", got, want)
	}
	// A legacy "tx: event" line counts as the event: no second line added.
	legacy := []byte("---\nstate: plan-review\n---\nReq.\n\ntx: approve\n")
	if got, want := string(TransitionBody(legacy, "build", "approve")),
		"---\nstate: build\n---\nReq.\n\ntx: approve\n\n# State build 2026-12-16 01:34\n"; got != want {
		t.Errorf("legacy tx: event: got %q, want %q", got, want)
	}
}

func TestDiffPathFor(t *testing.T) {
	p := DiffPathFor("/q/logs", "12-thing.md")
	if filepath.Dir(p) != "/q/logs" {
		t.Errorf("dir = %q, want /q/logs", filepath.Dir(p))
	}
	base := filepath.Base(p)
	if !strings.HasPrefix(base, "12-thing-review-") || !strings.HasSuffix(base, ".diff") || strings.Contains(base, ".md") {
		t.Errorf("name = %q, want 12-thing-review-<stamp>.diff", base)
	}
	stamp := strings.TrimSuffix(strings.TrimPrefix(base, "12-thing-review-"), ".diff")
	if len(stamp) != len("20060102-150405") {
		t.Errorf("stamp = %q, want YYYYMMDD-HHMMSS", stamp)
	}
}

// Other packages' tests replace Now to fix the time in # State lines.
func TestStateLineUsesNow(t *testing.T) {
	old := Now
	Now = func() time.Time { return time.Date(2026, 12, 16, 1, 34, 0, 0, time.Local) }
	t.Cleanup(func() { Now = old })
	if got := StateLine("plan"); got != "# State plan 2026-12-16 01:34" {
		t.Errorf("StateLine = %q", got)
	}
}
