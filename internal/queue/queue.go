// Package queue is the .orange/ work queue: the items in progress, plus
// completed/, logs/ and prompts/. It applies internal/workflow's transitions
// to item files. Queue.Run applies pending /event lines and then runs the plan,
// build, merge and split stages. The package also covers status
// (WriteStatus), new items (NewItem, ClaudeSlug, EditDescription), and Init
// and Find.
package queue

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"orange/internal/gitutil"
	"orange/internal/item"
	"orange/internal/workflow"
)

// Queue is a queue directory and the workflow its items follow.
type Queue struct {
	root      string // the queue directory itself: items in progress
	completed string // finished items (state done)

	logDir                         string
	planPromptFile, implPromptFile string

	wf workflow.Workflow // the states and the events that move items between them
}

// New returns the queue in dir, using the default workflow. It touches
// nothing on disk; call Setup to create the folders.
func New(dir string) Queue {
	return Queue{
		root:           dir,
		completed:      filepath.Join(dir, "completed"),
		wf:             workflow.Default,
		logDir:         filepath.Join(dir, "logs"),
		planPromptFile: filepath.Join(dir, "prompts", "plan.md"),
		implPromptFile: filepath.Join(dir, "prompts", "implement.md"),
	}
}

// DirName is the queue directory `orange init` creates.
const DirName = ".orange"

// Init creates the queue in parent/.orange and returns its path. parent
// must be inside a git work tree: that repo is where items without `repo:`
// get built. The queue's churn must never show up in `git status`, which
// the planning tripwire watches: init writes .orange/.gitignore (`*`),
// so the queue ignores itself. `orange run` and `orange new` never write it,
// so it can be deleted (or edited) to commit the queue instead.
func Init(parent string) (string, error) {
	if _, err := gitutil.Run(parent, "rev-parse", "--show-toplevel"); err != nil {
		return "", fmt.Errorf("%s is not inside a git repository; run 'git init' first", parent)
	}
	dir := filepath.Join(parent, DirName)
	if err := New(dir).Setup(); err != nil {
		return "", err
	}
	gi := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(gi); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(gi, []byte(queueGitignore), 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// Find returns the nearest .orange directory at or above dir.
func Find(dir string) (string, bool) {
	for {
		p := filepath.Join(dir, DirName)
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

// Run sets up the queue, checks that claude and git are on PATH, applies
// the events you added (/event lines), runs the plan, build, merge and split
// stages, and prints the waiting list. It returns the number of items that
// failed or were blocked, or an error if the run could not start.
func (q Queue) Run(budget string) (failures int, err error) {
	if err := q.Setup(); err != nil {
		return 0, err
	}
	for _, bin := range []string{"claude", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			return 0, fmt.Errorf("%s not found on PATH", bin)
		}
	}

	planPrompt, err := os.ReadFile(q.planPromptFile)
	if err != nil {
		return 0, err
	}
	implPrompt, err := os.ReadFile(q.implPromptFile)
	if err != nil {
		return 0, err
	}

	// Apply the events you added (/event lines) first, so an item you approved
	// is picked up by its stage in this same run.
	failures = q.advance()

	// Then each state orange run owns gets its stage, in order. Each stage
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
			claimed, claimErr := q.fire(path, "start")
			if claimErr != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: could not claim it: %v\n", name, claimErr)
				return claimErr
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
			if item.LatestPlanKind(path) == "split" {
				// An approved split: create the children; the parent never builds.
				return q.splitItem(path)
			}
			claimed, claimErr := q.fire(path, "start")
			if claimErr != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: could not claim it: %v\n", name, claimErr)
				return claimErr
			}
			return q.implementItem(claimed, string(implPrompt), budget)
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
			if ev, _ := item.PendingEvent(path); ev != "" {
				// advance already reported why it couldn't be applied.
				fmt.Printf("skipping %s: its /%s was not applied\n", filepath.Base(path), ev)
				continue
			}
			if stageErr := st.act(path); stageErr != nil {
				failures++
			}
		}
	}

	q.printWaiting()

	return failures, nil
}

// printWaiting lists every item in a state where it waits on a human, one
// per line as "/full/path:LINE: state: what to do". Emacs compilation-mode
// (and most editors' error parsers) make these lines clickable. LINE is the
// item's last "## " heading: the newest plan, Blocked or Implemented note.
func (q Queue) printWaiting() {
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
// An item ending in an /event line that isn't valid in its state is listed too,
// at that line, as is one whose state: is unknown.
func (q Queue) waitingLines() []string {
	var lines []string
	for _, p := range q.items() {
		name, err := q.itemState(p)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s:1: %v; set state: in the frontmatter", p, err))
			continue
		}
		s, _ := q.wf.State(name)
		if ev, line := item.PendingEvent(p); ev != "" {
			if _, ok := q.wf.Next(name, ev); !ok {
				lines = append(lines, fmt.Sprintf("%s:%d: %s: unknown event %q in %s; use %s",
					p, line, name, ev, name, q.wf.Hint(name)))
				continue
			}
		}
		if s.Hint != "" {
			lines = append(lines, fmt.Sprintf("%s:%d: %s: %s, then add %s",
				p, item.LastHeadingLine(p), name, s.Hint, q.wf.Hint(name)))
		}
	}
	// A split parent is orange run's, but a stuck child stalls the whole job.
	for _, p := range q.itemsIn("split") {
		if child, where := q.stuckChild(p); child != "" {
			lines = append(lines, fmt.Sprintf("%s:%d: split: step %s is stuck in %s", p, item.LastHeadingLine(p), child, where))
		}
	}
	return lines
}

// queueGitignore is the .gitignore `orange init` writes: it ignores everything
// in the queue, itself included, so the queue stays out of git wherever it
// lives.
const queueGitignore = "# created by orange init: keep the queue out of git\n*\n"

// Setup creates the queue's folders and default prompts, and migrates a
// queue that still uses the old one-folder-per-state layout. It does not
// write .gitignore; only init does.
func (q Queue) Setup() error {
	for _, d := range []string{q.completed, q.logDir, filepath.Dir(q.planPromptFile)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := q.migrate(); err != nil {
		return err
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
func (q Queue) hasLegacyFolders() bool {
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
// ends in a pending event line (/event, or a legacy tx:), which the next
// advance applies. An item whose
// name is already taken is left where it is, with a warning. Emptied
// folders are removed.
func (q Queue) migrate() error {
	for _, l := range legacyFolders {
		dir := filepath.Join(q.root, l.dir)
		for _, p := range item.MdFiles(dir) {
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
			data = item.SetFrontmatter(data, "state", l.state)
			if kind, _, _ := item.LastRecordIn(string(data)); kind != "event" {
				data = []byte(strings.TrimRight(string(data), " \t\r\n") +
					"\n\n" + item.StateLine(l.state) + "  (migrated from " + l.dir + "/)\n")
			}
			if err := item.WriteAtomic(p, data); err != nil {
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
