// tick — process every item waiting in 1-plan/, 4-build/ and 8-merge/, then exit.
//
// Folder names say who acts next: CAPITALS are your turn, a double dash
// (--) is tick's (never put files there), and single-dash lowercase folders
// are where you move work in.
//
// Plan stage:
//
//	0-draft/          you write here; tick never looks at it
//	1-plan/           you move a file here to have it planned
//	2--planning/      tick: Claude is planning it in the item's worktree
//	3-PLAN-REVIEW/    your turn: review the appended plan
//
// Build stage:
//
//	4-build/          you move a reviewed plan here to have it built
//	4--split/         tick: an approved split waits here until its steps land
//	5--building/      tick: Claude is implementing it in the worktree
//	6-BUILD-BLOCKED/  your turn: questions, a failed run, or a merge conflict
//	7-BUILD-REVIEW/   your turn: implemented and committed on the item's branch
//
// Merge stage (no agent):
//
//	8-merge/          you move reviewed work here to land it on main
//	9-MERGE-BLOCKED/  your turn: the merge couldn't go ahead safely
//	A--done/          tick: squashed into main; worktree and branch removed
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
// A failed plan goes back to 1-plan/. A failed implementation goes to
// 6-BUILD-BLOCKED/ with the reason appended. tick exits non-zero if anything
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
	// implement stage (split is where a split parent waits on its children)
	approved, split, hacking, blocked, review string
	// merge stage
	accepted, mergeBlocked, done string

	logDir                         string
	planPromptFile, implPromptFile string
}

func newQueue(dir string) queue {
	return queue{
		draft:          filepath.Join(dir, "0-draft"),
		ready:          filepath.Join(dir, "1-plan"),
		planning:       filepath.Join(dir, "2--planning"),
		planned:        filepath.Join(dir, "3-PLAN-REVIEW"),
		approved:       filepath.Join(dir, "4-build"),
		split:          filepath.Join(dir, "4--split"),
		hacking:        filepath.Join(dir, "5--building"),
		blocked:        filepath.Join(dir, "6-BUILD-BLOCKED"),
		review:         filepath.Join(dir, "7-BUILD-REVIEW"),
		accepted:       filepath.Join(dir, "8-merge"),
		mergeBlocked:   filepath.Join(dir, "9-MERGE-BLOCKED"),
		done:           filepath.Join(dir, "A--done"),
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
	if len(paths) == 0 {
		fmt.Println("tick: no items in", q.ready)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		if dep := q.waitingOn(path); dep != "" {
			fmt.Printf("tick: holding %s until %s is done\n", name, dep)
			continue
		}
		if err := os.Rename(path, filepath.Join(q.planning, name)); err != nil { // claim it
			continue
		}
		if err := q.planItem(name, string(planPrompt), q.splitDepth(filepath.Join(q.planning, name)) < maxSplitDepth); err != nil {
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
		if dep := q.waitingOn(path); dep != "" {
			fmt.Printf("tick: holding %s until %s is done\n", name, dep)
			continue
		}
		if latestPlanKind(path) == "split" {
			// An approved split: create the children; the parent never builds.
			if err := q.splitItem(name); err != nil {
				failures++
			}
			continue
		}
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

	// Split parents whose last child just landed are done too.
	q.finishParents()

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
	// A split parent is tick's, but a stuck child stalls the whole job.
	for _, p := range mdFiles(q.split) {
		if child, where := q.stuckChild(p); child != "" {
			lines = append(lines, fmt.Sprintf("%s:%d: %s: step %s is stuck in %s", p, lastHeadingLine(p), filepath.Base(q.split), child, where))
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
		q.approved, q.split, q.hacking, q.blocked, q.review,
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

// folder returns a queue folder's name as shown to people, e.g. "4-build/".
func folder(dir string) string { return filepath.Base(dir) + "/" }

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
