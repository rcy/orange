// orange — a work queue for Claude agents.
//
//	orange status show the queue (the default when no command is given):
//	              items by state, the number of completed items and the
//	              last 5, and the items waiting for you
//	orange init   create .orange/ (the queue, git-ignored) in the current
//	              directory, which must be inside a git repository
//	orange new    open $EDITOR for a description of the work, then save it
//	              as .orange/N-slug.md (N is the next item number; Claude
//	              names the slug)
//	orange run    apply the events you added (tx: lines), then process every
//	              item in states plan, build, merge and split, then exit
//
// Work in progress lives directly in .orange/, one markdown file per item;
// finished items move to .orange/completed/. The queue is a state machine
// (see internal/workflow): an item's state is `state:` in its frontmatter, and it
// moves between states only through an event. Each move is recorded at the
// end of the item:
//
//	tx: approve
//
//	# State build 2026-12-16 01:34
//
// To move an item, add "tx: <event>" as its last line; the next 'orange run'
// looks up the event in the item's current state, sets the new state in the
// frontmatter and appends the "# State" line. tick records its own moves the
// same way, so each item keeps its history. Editing state: by hand still
// works, but leaves no record.
//
// The states (yours are the ones tick waits on):
//
//	draft          you write it; tx: start sends it to plan
//	plan           tick claims it (start)
//	planning       tick: Claude is planning it in the item's worktree;
//	               done (to review) or fail (back to plan)
//	plan-review    your turn: tx: approve, or add ## Feedback and tx: revise
//	build          tick claims a plan (start), or splits a split (split)
//	split          tick: an approved split waits here until its steps land
//	building       tick: Claude is implementing it in the worktree;
//	               done (to review) or blocked
//	build-blocked  your turn: questions, a failed run, or a merge conflict;
//	               tx: retry
//	build-review   your turn: implemented and committed on the item's
//	               branch; the Implemented note links to a diff of the
//	               branch in logs/; tx: approve to merge, or tx: revise
//	merge          tick lands it on main (no agent): done, or blocked
//	merge-blocked  your turn: the merge couldn't go ahead safely; tx: retry
//	done           squashed into main; worktree and branch removed; the
//	               item is in completed/
//
// Each item is a markdown file whose frontmatter holds its state, names the
// target repo, and for the implement stage the test command. repo: may be
// left out when .orange/ sits inside the target repo; it defaults to
// .orange's parent.
//
//	---
//	repo: ~/code/myapp
//	test: go test ./...
//	state: draft
//	---
//	Add a dark mode toggle to the settings page...
//
// A failed plan goes back to plan. A failed implementation goes to
// build-blocked with the reason appended. tick exits non-zero if anything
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

	"orange/internal/gitutil"
	"orange/internal/workflow"
)

type queue struct {
	root      string // the queue directory itself: items in progress
	completed string // finished items (state done)

	logDir                         string
	planPromptFile, implPromptFile string

	wf workflow.Workflow // the states and the events that move items between them
}

func newQueue(dir string) queue {
	return queue{
		root:           dir,
		completed:      filepath.Join(dir, "completed"),
		wf:             workflow.Default,
		logDir:         filepath.Join(dir, "logs"),
		planPromptFile: filepath.Join(dir, "prompts", "plan.md"),
		implPromptFile: filepath.Join(dir, "prompts", "implement.md"),
	}
}

// queueDirName is the queue directory `orange init` creates.
const queueDirName = ".orange"

const usage = `usage:
  orange [status]
                show the queue: work in progress by state, how many items
                are done and the last 5, and what is waiting for you (default)
  orange init  create .orange/ (the work queue, git-ignored) in the current
                directory, which must be inside a git repository
  orange new    write a description in $EDITOR; it becomes .orange/N-slug.md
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
	fmt.Printf("write items in %s/ (or 'orange new'), add 'tx: start' at the end of one, then 'orange run'\n",
		queueDirName)
}

// initQueue creates the queue in parent/.orange and returns its path. parent
// must be inside a git work tree: that repo is where items without `repo:`
// get built. The queue's churn must never show up in `git status`, which
// tick's planning tripwire watches: setup writes .orange/.gitignore (`*`),
// so the queue ignores itself, and as a fallback .orange/ is also added to
// the repo's local exclude file (never committed). To commit the queue
// instead, delete .orange/.gitignore (it is written only once, so it stays
// gone) and the exclude entry.
func initQueue(parent string) (string, error) {
	top, err := gitutil.Run(parent, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not inside a git repository; run 'git init' first", parent)
	}
	dir := filepath.Join(parent, queueDirName)
	if err := newQueue(dir).setup(); err != nil {
		return "", err
	}
	exclude, err := gitutil.Run(parent, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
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
	if err := gitutil.EnsureLine(exclude, "/"+filepath.ToSlash(rel)+"/"); err != nil {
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
	// snapshots its items up front so an item is processed at most once
	// per stage.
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
			return q.planItem(claimed, string(planPrompt), q.splitDepth(claimed) < maxSplitDepth)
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
				return q.splitItem(path)
			}
			claimed, err := q.fire(path, "start")
			if err != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: could not claim it: %v\n", name, err)
				return err
			}
			return q.implementItem(claimed, string(implPrompt), *budget)
		}},
		// Merge stage.
		{state: "merge", act: q.commitItem},
		// Split parents whose last child just landed are done too.
		{state: "split", act: q.finishParent, quietEmpty: true},
	}
	for _, st := range stages {
		paths := q.itemsIn(st.state)
		if len(paths) == 0 && !st.quietEmpty {
			fmt.Println("no items in state", st.state)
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

// printWaiting lists every item in a state where it waits on a human, one
// per line as "/full/path:LINE: state: what to do". Emacs compilation-mode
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

// waitingLines returns one "/full/path:LINE: state: what to do" line per
// item waiting on a human, plus split parents with a stuck child.
// An item ending in a tx: line that isn't valid in its state is listed too,
// at that line, as is one whose state: is unknown.
func (q queue) waitingLines() []string {
	var lines []string
	for _, p := range q.items() {
		name, err := q.itemState(p)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s:1: %v; set state: in the frontmatter", p, err))
			continue
		}
		s, _ := q.wf.State(name)
		if ev, line := pendingTx(p); ev != "" {
			if _, ok := q.wf.Next(name, ev); !ok {
				lines = append(lines, fmt.Sprintf("%s:%d: %s: unknown event %q in %s; use %s",
					p, line, name, ev, name, q.wf.Hint(name)))
				continue
			}
		}
		if s.Hint != "" {
			lines = append(lines, fmt.Sprintf("%s:%d: %s: %s, then add %s",
				p, lastHeadingLine(p), name, s.Hint, q.wf.Hint(name)))
		}
	}
	// A split parent is tick's, but a stuck child stalls the whole job.
	for _, p := range q.itemsIn("split") {
		if child, where := q.stuckChild(p); child != "" {
			lines = append(lines, fmt.Sprintf("%s:%d: split: step %s is stuck in %s", p, lastHeadingLine(p), child, where))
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

// queueGitignore is the queue's own .gitignore: it ignores everything in the
// queue, itself included, so the queue stays out of git wherever it lives and
// however it was created.
const queueGitignore = "# created by orange: keep the queue out of git\n*\n"

// setup creates the queue's folders, default prompts and .gitignore, and
// migrates a queue that still uses the old one-folder-per-state layout.
func (q queue) setup() error {
	for _, d := range []string{q.completed, q.logDir, filepath.Dir(q.planPromptFile)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := q.migrate(); err != nil {
		return err
	}
	// Default prompts and the queue's .gitignore, written once so you can
	// edit them (delete .gitignore to commit the queue).
	for path, text := range map[string]string{
		q.planPromptFile:                     defaultPlanPrompt,
		q.implPromptFile:                     defaultImplementPrompt,
		filepath.Join(q.root, ".gitignore"): queueGitignore,
	} {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// legacyFolders are the folders an older orange kept one per state, and the
// state each held.
var legacyFolders = []struct{ dir, state string }{
	{"0-draft", "draft"},
	{"1-plan", "plan"},
	{"2--planning", "planning"},
	{"3-PLAN-REVIEW", "plan-review"},
	{"4-build", "build"},
	{"4--split", "split"},
	{"5--building", "building"},
	{"6-BUILD-BLOCKED", "build-blocked"},
	{"7-BUILD-REVIEW", "build-review"},
	{"8-merge", "merge"},
	{"9-MERGE-BLOCKED", "merge-blocked"},
	{"A--done", "done"},
}

// hasLegacyFolders reports whether any old state folder exists.
func (q queue) hasLegacyFolders() bool {
	for _, l := range legacyFolders {
		if fi, err := os.Stat(filepath.Join(q.root, l.dir)); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

// migrate moves items out of the old state folders: into the queue, or into
// completed/ from A--done/. The folder was the item's state, so it becomes
// the frontmatter state:, recorded with a "# State" line unless the item
// ends in a pending tx: (which the next advance applies). An item whose
// name is already taken is left where it is, with a warning. Emptied
// folders are removed.
func (q queue) migrate() error {
	for _, l := range legacyFolders {
		dir := filepath.Join(q.root, l.dir)
		for _, p := range mdFiles(dir) {
			destDir := q.root
			if l.state == workflow.Final {
				destDir = q.completed
			}
			dest := filepath.Join(destDir, filepath.Base(p))
			if _, err := os.Stat(dest); err == nil {
				fmt.Fprintf(os.Stderr, "WARNING not migrating %s: %s already exists\n", p, dest)
				continue
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			data = setFrontmatter(data, "state", l.state)
			if kind, _, _ := lastRecordIn(string(data)); kind != "tx" {
				data = []byte(strings.TrimRight(string(data), " \t\r\n") +
					"\n\n" + stateLine(l.state) + "  (migrated from " + l.dir + "/)\n")
			}
			if err := writeAtomic(p, data); err != nil {
				return err
			}
			if err := os.Rename(p, dest); err != nil {
				return err
			}
			fmt.Printf("migrated %s/%s to %s (state %s)\n", l.dir, filepath.Base(p), dest, l.state)
		}
		os.Remove(dir) // only succeeds once it's empty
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
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
