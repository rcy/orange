// tick — process every item waiting in 1-ready/, 4-ready/ and 8-commit/, then exit.
//
// Plan stage:
//
//	0-draft/     you write here; tick never looks at it
//	1-ready/     you move a file here when it's ready to be planned
//	2-planning/  tick moves it here while Claude plans it (the "lock")
//	3-planned/   tick moves it here when the plan is appended; your turn
//
// Implement stage:
//
//	4-ready/     you move a planned file here when it's ready to implement
//	5-hacking/   tick moves it here while Claude implements it in a worktree
//	6-blocked/   Claude has questions, or the run/tests failed; your turn
//	7-review/    implemented and committed on the item's branch; your turn
//
// Merge stage (no agent):
//
//	8-commit/    you move a reviewed file here to accept the work
//	9-blocked/   the merge couldn't go ahead safely; a note says why
//	A-done/      merged into main; worktree removed, branch deleted
//
// Each item is a markdown file whose frontmatter names the target repo, and
// for the implement stage the test command:
//
//	---
//	repo: ~/code/myapp
//	test: go test ./...
//	---
//	Add a dark mode toggle to the settings page...
//
// A failed plan goes back to 1-ready/. A failed implementation goes to
// 6-blocked/ with the reason appended. tick exits non-zero if anything
// failed. Items run one at a time.
//
// The queue directory is -dir, else $AGENTS_DIR, else the current directory.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type queue struct {
	// plan stage
	draft, ready, planning, planned string
	// implement stage
	approved, hacking, blocked, review string
	// merge stage
	accepted, mergeBlocked, done string

	logDir                         string
	planPromptFile, implPromptFile string
}

func newQueue(dir string) queue {
	return queue{
		draft:          filepath.Join(dir, "0-draft"),
		ready:          filepath.Join(dir, "1-ready"),
		planning:       filepath.Join(dir, "2-planning"),
		planned:        filepath.Join(dir, "3-planned"),
		approved:       filepath.Join(dir, "4-ready"),
		hacking:        filepath.Join(dir, "5-hacking"),
		blocked:        filepath.Join(dir, "6-blocked"),
		review:         filepath.Join(dir, "7-review"),
		accepted:       filepath.Join(dir, "8-commit"),
		mergeBlocked:   filepath.Join(dir, "9-blocked"),
		done:           filepath.Join(dir, "A-done"),
		logDir:         filepath.Join(dir, "logs"),
		planPromptFile: filepath.Join(dir, "prompts", "plan.md"),
		implPromptFile: filepath.Join(dir, "prompts", "implement.md"),
	}
}

func main() {
	defaultDir := os.Getenv("AGENTS_DIR")
	if defaultDir == "" {
		defaultDir, _ = os.Getwd()
	}
	dir := flag.String("dir", defaultDir, "queue directory (default $AGENTS_DIR or current directory)")
	budget := flag.String("budget", "5", "max USD per implement run (--max-budget-usd)")
	flag.Parse()

	abs, err := filepath.Abs(*dir)
	if err != nil {
		fatalf("%v", err)
	}
	q := newQueue(abs)
	if err := q.setup(); err != nil {
		fatalf("%v", err)
	}
	for _, bin := range []string{"claude", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			fatalf("%s not found on PATH", bin)
		}
	}

	planPrompt, err := os.ReadFile(q.planPromptFile)
	if err != nil {
		fatalf("%v", err)
	}
	implPrompt, err := os.ReadFile(q.implPromptFile)
	if err != nil {
		fatalf("%v", err)
	}

	failures := 0

	// Plan stage. Snapshot the queue up front so each item is processed at
	// most once per run.
	paths := mdFiles(q.ready)
	fmt.Println("DEBUGX ASsH 3", paths)
	if len(paths) == 0 {
		fmt.Println("tick: no items in", q.ready)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		fmt.Println("DEBUGX dnbd 1", name)

		if err := os.Rename(path, filepath.Join(q.planning, name)); err != nil { // claim it
			fmt.Println("DEBUGX 9b9m 0")

			continue
		}
		if err := q.planItem(name, string(planPrompt)); err != nil {
			fmt.Println("DEBUGX er6F 2 failures++")

			failures++
		}
	}

	// Implement stage.
	paths = mdFiles(q.approved)
	if len(paths) == 0 {
		fmt.Println("tick: no items in", q.approved)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		if err := os.Rename(path, filepath.Join(q.hacking, name)); err != nil { // claim it
			continue
		}
		if err := q.implementItem(name, string(implPrompt), *budget); err != nil {
			failures++
		}
	}

	// Merge stage.
	paths = mdFiles(q.accepted)
	if len(paths) == 0 {
		fmt.Println("tick: no items in", q.accepted)
	}
	for _, path := range paths {
		if err := q.commitItem(filepath.Base(path)); err != nil {
			failures++
		}
	}

	q.printWaiting()

	if failures > 0 {
		fatalf("%d item(s) failed or blocked", failures)
	}
}

// printWaiting lists every item in a folder where it waits on a human, one
// per line as "/full/path:LINE: folder: what to do". Emacs compilation-mode
// (and most editors' error parsers) make these lines clickable. LINE is the
// item's last "## " heading: the newest plan, Blocked or Implemented note.
func (q queue) printWaiting() {
	folders := []struct{ dir, why string }{
		{q.planned, "review the plan"},
		{q.blocked, "answer the questions"},
		{q.review, "review the branch"},
		{q.mergeBlocked, "fix the merge"},
	}
	var lines []string
	for _, f := range folders {
		for _, p := range mdFiles(f.dir) {
			lines = append(lines, fmt.Sprintf("%s:%d: %s: %s", p, lastHeadingLine(p), filepath.Base(f.dir), f.why))
		}
	}
	if len(lines) == 0 {
		fmt.Println("tick: nothing waiting for you")
		return
	}
	fmt.Printf("tick: %d item(s) waiting for you:\n%s\n", len(lines), strings.Join(lines, "\n"))
}

// lastHeadingLine returns the 1-based line number of the last "## " heading
// in the file, or 1 if there is none.
func lastHeadingLine(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 1
	}
	last := 1
	for i, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "## ") {
			last = i + 1
		}
	}
	return last
}

func (q queue) setup() error {
	for _, d := range []string{
		q.draft, q.ready, q.planning, q.planned,
		q.approved, q.hacking, q.blocked, q.review,
		q.accepted, q.mergeBlocked, q.done,
		q.logDir, filepath.Dir(q.planPromptFile),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	// Default prompts, written once so you can edit them.
	for path, text := range map[string]string{
		q.planPromptFile: defaultPlanPrompt,
		q.implPromptFile: defaultImplementPrompt,
	} {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// mdFiles returns the sorted *.md files in dir.
func mdFiles(dir string) []string {
	paths, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	sort.Strings(paths)
	return paths
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "tick: "+format+"\n", args...)
	os.Exit(1)
}
