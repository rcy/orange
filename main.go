// orange — a folder-based work queue for Claude agents.
//
//	orange status show the queue (the default when no command is given):
//	              drafts, in-flight work, the number of completed items and
//	              the last 5, and the items waiting for you
//	orange init   create .orange/ (the queue) in the current directory,
//	              which must be inside a git repository
//	orange new    open $EDITOR for a description of the work, then save it
//	              as 0-draft/N-slug.md (N is the next item number; Claude
//	              names the slug)
//	orange run    apply the events you added (tx: lines), then process every
//	              item waiting in 1-plan/, 4-build/ and 8-merge/, then exit
//
// The queue is a state machine (see workflow.go). Each state is a folder in
// .orange/, and an item moves between states only through an event. Both
// are recorded at the end of the item:
//
//	tx: approve
//	state: build
//
// To move an item, add "tx: <event>" as its last line; the next 'orange run'
// looks up the event in the item's current state, appends "state: <new>",
// and moves the file. tick records its own moves the same way, so each item
// keeps its history. Moving a file by hand still works (the folder is the
// item's state), but leaves no record.
//
// Folder names say who acts next: CAPITALS are your turn, a double dash
// (--) is tick's, and single-dash lowercase folders are tick's inbox.
//
// Plan stage:
//
//	0-draft/          you write here; tx: start sends it to 1-plan/
//	1-plan/           tick claims it (start)
//	2--planning/      tick: Claude is planning it in the item's worktree;
//	                  done (to review) or fail (back to 1-plan/)
//	3-PLAN-REVIEW/    your turn: tx: approve, or add ## Feedback and tx: revise
//
// Build stage:
//
//	4-build/          tick claims a plan (start), or splits a split (split)
//	4--split/         tick: an approved split waits here until its steps land
//	5--building/      tick: Claude is implementing it in the worktree;
//	                  done (to review) or blocked
//	6-BUILD-BLOCKED/  your turn: questions, a failed run, or a merge conflict;
//	                  tx: retry
//	7-BUILD-REVIEW/   your turn: implemented and committed on the item's
//	                  branch; tx: approve to merge, or tx: revise
//
// Merge stage (no agent):
//
//	8-merge/          tick lands it on main: done, or blocked
//	9-MERGE-BLOCKED/  your turn: the merge couldn't go ahead safely; tx: retry
//	A--done/          tick: squashed into main; worktree and branch removed
//
// Each item is a markdown file whose frontmatter names the target repo, and
// for the implement stage the test command. repo: may be left out when
// .orange/ sits inside the target repo; it defaults to .orange's parent.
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
// orange run's queue directory is -dir, else $AGENTS_DIR, else the nearest .orange/
// found by walking up from the current directory.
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
	root string // the queue directory itself

	// plan stage
	draft, ready, planning, planned string
	// implement stage (split is where a split parent waits on its children)
	approved, split, hacking, blocked, review string
	// merge stage
	accepted, mergeBlocked, done string

	logDir                         string
	planPromptFile, implPromptFile string

	wf workflow // the states (folders) and the events that move items between them
}

func newQueue(dir string) queue {
	q := queue{
		root:           dir,
		wf:             defaultWorkflow,
		logDir:         filepath.Join(dir, "logs"),
		planPromptFile: filepath.Join(dir, "prompts", "plan.md"),
		implPromptFile: filepath.Join(dir, "prompts", "implement.md"),
	}
	q.draft = q.dirOf("draft")
	q.ready = q.dirOf("plan")
	q.planning = q.dirOf("planning")
	q.planned = q.dirOf("plan-review")
	q.approved = q.dirOf("build")
	q.split = q.dirOf("split")
	q.hacking = q.dirOf("building")
	q.blocked = q.dirOf("build-blocked")
	q.review = q.dirOf("build-review")
	q.accepted = q.dirOf("merge")
	q.mergeBlocked = q.dirOf("merge-blocked")
	q.done = q.dirOf("done")
	return q
}

// queueDirName is the queue directory `orange init` creates.
const queueDirName = ".orange"

const usage = `usage:
  orange [status]
                show the queue: drafts, work in progress, how many items are
                done and the last 5, and what is waiting for you (default)
  orange init  create .orange/ (the work queue) in the current directory,
                which must be inside a git repository
  orange new    write a description in $EDITOR; it becomes 0-draft/N-slug.md
  orange run    process the queue, then exit (orange run -h for flags)
`

func main() {
	os.Unsetenv("ANTHROPIC_API_KEY") // force claude.ai login

	if len(os.Args) < 2 {
		runStatus(nil)
		return
	}
	switch os.Args[1] {
	case "status":
		runStatus(os.Args[2:])
	case "init":
		runInit(os.Args[2:])
	case "run":
		runQueue(os.Args[2:])
	case "new":
		runNew(os.Args[2:])
	case "-h", "-help", "--help", "help":
		fmt.Print(usage)
	default:
		if strings.HasPrefix(os.Args[1], "-") {
			// Flags with no command go to the default command, status.
			runStatus(os.Args[1:])
			return
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

// runInit creates .orange/ and its folders in the current directory. It is
// safe to re-run: existing folders and edited prompts are left alone.
func runInit(args []string) {
	fs := flag.NewFlagSet("orange init", flag.ExitOnError)
	fs.Parse(args)
	cwd, err := os.Getwd()
	if err != nil {
		fatalf("%v", err)
	}
	dir, err := initQueue(cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("queue ready in %s\n", dir)
	fmt.Printf("write items in %s, add 'tx: start' at the end of one, then 'orange run'\n",
		folder(newQueue(dir).draft))
}

// initQueue creates the queue in parent/.orange and returns its path. parent
// must be inside a git work tree: that repo is where items without `repo:`
// get built. .orange/ is added to the repo's local exclude file (never
// committed) so the queue's churn never shows up in `git status`, which
// tick's planning tripwire watches.
func initQueue(parent string) (string, error) {
	top, err := git(parent, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git repository; run 'git init' first", parent)
	}
	dir := filepath.Join(parent, queueDirName)
	if err := newQueue(dir).setup(); err != nil {
		return "", err
	}
	exclude, err := git(parent, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(dir); err == nil {
		dir = p
	}
	if p, err := filepath.EvalSymlinks(top); err == nil {
		top = p
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil {
		return "", err
	}
	if err := ensureLine(exclude, "/"+filepath.ToSlash(rel)+"/"); err != nil {
		return "", fmt.Errorf("adding %s to %s: %w", rel, exclude, err)
	}
	return dir, nil
}

// findQueue returns the nearest .orange directory at or above dir.
func findQueue(dir string) (string, bool) {
	for {
		p := filepath.Join(dir, queueDirName)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// resolveQueueDir returns the absolute queue directory: dir if set (the -dir
// flag, which defaults to $AGENTS_DIR), else the nearest .orange/ above the
// current directory. It exits on failure.
func resolveQueueDir(dir string) string {
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fatalf("%v", err)
		}
		found, ok := findQueue(cwd)
		if !ok {
			fatalf("no %s found here or in any parent directory; run 'orange init'", queueDirName)
		}
		dir = found
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fatalf("%v", err)
	}
	return abs
}

func runQueue(args []string) {
	fs := flag.NewFlagSet("orange run", flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("AGENTS_DIR"), "queue directory (default $AGENTS_DIR, else the nearest .orange/)")
	budget := fs.String("budget", "5", "max USD per implement run (--max-budget-usd)")
	fs.Parse(args)

	q := newQueue(resolveQueueDir(*dir))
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

	// Apply the events you added (tx: lines) first, so an item you approved
	// is picked up by its stage in this same run.
	failures := q.advance()

	// Then each state tick owns gets its stage, in order. Each stage
	// snapshots its folder up front so an item is processed at most once
	// per run.
	stages := []struct {
		state      string
		act        func(path string) error
		quietEmpty bool
	}{
		// Plan stage.
		{state: "plan", act: func(path string) error {
			name := filepath.Base(path)
			if dep := q.waitingOn(path); dep != "" {
				fmt.Printf("holding %s until %s is done\n", name, dep)
				return nil
			}
			claimed, err := q.fire(path, "start")
			if err != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: could not claim it: %v\n", name, err)
				return err
			}
			return q.planItem(name, string(planPrompt), q.splitDepth(claimed) < maxSplitDepth)
		}},
		// Implement stage.
		{state: "build", act: func(path string) error {
			name := filepath.Base(path)
			if dep := q.waitingOn(path); dep != "" {
				fmt.Printf("holding %s until %s is done\n", name, dep)
				return nil
			}
			if latestPlanKind(path) == "split" {
				// An approved split: create the children; the parent never builds.
				return q.splitItem(name)
			}
			if _, err := q.fire(path, "start"); err != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: could not claim it: %v\n", name, err)
				return err
			}
			return q.implementItem(name, string(implPrompt), *budget)
		}},
		// Merge stage.
		{state: "merge", act: func(path string) error {
			return q.commitItem(filepath.Base(path))
		}},
		// Split parents whose last child just landed are done too.
		{state: "split", act: q.finishParent, quietEmpty: true},
	}
	for _, st := range stages {
		dir := q.dirOf(st.state)
		paths := mdFiles(dir)
		if len(paths) == 0 && !st.quietEmpty {
			fmt.Println("no items in", dir)
		}
		for _, path := range paths {
			if ev, _ := pendingTx(path); ev != "" {
				// advance already reported why it couldn't be applied.
				fmt.Printf("skipping %s: its tx: %s was not applied\n", filepath.Base(path), ev)
				continue
			}
			if err := st.act(path); err != nil {
				failures++
			}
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
	fmt.Print(waitingBlock(q.waitingLines()))
}

// waitingBlock formats waiting lines as printWaiting and status show them.
func waitingBlock(lines []string) string {
	if len(lines) == 0 {
		return "nothing waiting for you\n"
	}
	return fmt.Sprintf("%d item(s) waiting for you:\n%s\n", len(lines), strings.Join(lines, "\n"))
}

// waitingLines returns one "/full/path:LINE: folder: what to do" line per
// item waiting on a human, plus split parents with a stuck child.
// An item ending in a tx: line that isn't valid in its state is listed too,
// at that line.
func (q queue) waitingLines() []string {
	var lines []string
	for _, s := range q.wf.States {
		dir := q.dirOf(s.Name)
		for _, p := range mdFiles(dir) {
			if ev, line := pendingTx(p); ev != "" {
				if _, ok := q.wf.next(s.Name, ev); !ok {
					lines = append(lines, fmt.Sprintf("%s:%d: %s: unknown event %q in %s; use %s",
						p, line, filepath.Base(dir), ev, s.Name, q.wf.eventsHint(s.Name)))
					continue
				}
			}
			if s.Hint != "" {
				lines = append(lines, fmt.Sprintf("%s:%d: %s: %s, then add %s",
					p, lastHeadingLine(p), filepath.Base(dir), s.Hint, q.wf.eventsHint(s.Name)))
			}
		}
	}
	// A split parent is tick's, but a stuck child stalls the whole job.
	for _, p := range mdFiles(q.split) {
		if child, where := q.stuckChild(p); child != "" {
			lines = append(lines, fmt.Sprintf("%s:%d: %s: step %s is stuck in %s", p, lastHeadingLine(p), filepath.Base(q.split), child, where))
		}
	}
	return lines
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
	for _, d := range append(q.folders(), q.logDir, filepath.Dir(q.planPromptFile)) {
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
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
