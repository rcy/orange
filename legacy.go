package main

// The legacy commands: the file-based .orange/ queue, as it was before the
// orange service. They run under `orange legacy <command>` until the
// service takes over agent runs (stage 2 of the roadmap), then go away.
// What follows is the old command documentation.
//
//	orange status show the queue (the default when no command is given):
//	              items by state, the number of completed items and the
//	              last 5, and the items waiting for you
//	orange init   create .orange/ (the queue, git-ignored) in the current
//	              directory, which must be inside a git repository
//	orange new    open $EDITOR for a description of the work, then save it
//	              as .orange/N-slug.md (N is the next item number; Claude
//	              names the slug)
//	orange run    apply the events you added (/event lines), then process every
//	              item in states plan, build, merge and split, then exit
//	orange version
//	              print the build's version and commit (also -version,
//	              --version)
//
// Work in progress lives directly in .orange/, one markdown file per item;
// finished items move to .orange/completed/. An item's state is `state:` in
// its frontmatter, and it moves between states only through an event. Each
// move is recorded at the end of the item:
//
//	/approve
//
//	# State build 2026-12-16 01:34
//
// To move an item, add a "/<event>" line (e.g. "/approve") as its last line;
// the next 'orange run' applies it and appends the "# State" line. An older
// "tx: <event>" line is still read. orange run records its own moves the
// same way, so each item keeps its history. Editing state: by hand still
// works, but leaves no record.
//
// The states (yours are the ones orange run waits on):
//
//	draft          you write it; /start sends it to plan
//	plan           orange run claims it (start)
//	planning       orange run: Claude is planning it in the item's worktree;
//	               done (to review) or fail (back to plan)
//	plan-review    your turn: /approve, or add ## Feedback and /revise
//	build          orange run claims a plan (start), or splits a split (split)
//	split          orange run: an approved split waits here until its steps land
//	building       orange run: Claude is implementing it in the worktree;
//	               done (to review) or blocked
//	build-blocked  your turn: questions, a failed run, or a merge conflict;
//	               /retry
//	build-review   your turn: implemented and committed on the item's
//	               branch; the Implemented note links to a diff of the
//	               branch in logs/; /approve to merge, or /revise
//	merge          orange run lands it on main (no agent): done, or blocked
//	merge-blocked  your turn: the merge couldn't go ahead safely; /retry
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
// build-blocked with the reason appended. orange run exits non-zero if
// anything failed. Items run one at a time.
//
// The queue directory is -dir, else $AGENTS_DIR, else the nearest .orange/
// found by walking up from the current directory.
//
// This package is only the CLI: usage, command dispatch and flags. The
// details live in the internal packages:
//
//	internal/workflow  the state machine: its states, events and transition
//	                   table
//	internal/item      reading and writing item files: frontmatter,
//	                   /event lines and # State records
//	internal/queue     the queue: orange run's stages (plan, implement,
//	                   merge, split), status, new items and init
//	internal/agent     the sandboxed claude -p runs
//	internal/gitutil   git and worktrees

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"orange/internal/queue"
)

const legacyUsage = `usage: orange legacy <command>

the file-based .orange/ queue, as before the orange service:

  init    create .orange/ (the work queue, git-ignored) in the current directory
  new     write a description in $EDITOR; it becomes .orange/N-slug.md
  status  show the queue (default)
  run     process the queue, then exit (orange legacy run -h for flags)
`

// runLegacy dispatches `orange legacy <command>`.
func runLegacy(args []string) {
	if len(args) == 0 {
		legacyStatus(nil)
		return
	}
	switch args[0] {
	case "init":
		legacyInit(args[1:])
	case "new":
		legacyNew(args[1:])
	case "status":
		legacyStatus(args[1:])
	case "run":
		legacyRun(args[1:])
	case "-h", "-help", "--help", "help":
		fmt.Print(legacyUsage)
	default:
		fmt.Fprintf(os.Stderr, "unknown legacy command %q\n\n%s", args[0], legacyUsage)
		os.Exit(2)
	}
}

func legacyInit(args []string) {
	fs := flag.NewFlagSet("orange legacy init", flag.ExitOnError)
	fs.Parse(args)
	cwd, err := os.Getwd()
	if err != nil {
		fatalf("%v", err)
	}
	dir, err := queue.Init(cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("queue ready in %s\n", dir)
	fmt.Printf("write items in %s/ (or 'orange legacy new'), add '/start' at the end of one, then 'orange legacy run'\n",
		queue.DirName)
}

func legacyStatus(args []string) {
	fs := flag.NewFlagSet("orange legacy status", flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("AGENTS_DIR"), "queue directory (default $AGENTS_DIR, else the nearest .orange/)")
	fs.Parse(args)

	cwd, err := os.Getwd()
	if err != nil {
		fatalf("%v", err)
	}
	root, err := queue.StatusDir(*dir, cwd)
	if err != nil {
		fatalf("%v", err)
	}
	queue.New(root).WriteStatus(os.Stdout)
}

func legacyNew(args []string) {
	fs := flag.NewFlagSet("orange legacy new", flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("AGENTS_DIR"), "queue directory (default $AGENTS_DIR, else the nearest .orange/)")
	fs.Parse(args)

	q := queue.New(resolveQueueDir(*dir))
	if err := q.Setup(); err != nil {
		fatalf("%v", err)
	}
	desc, err := queue.EditDescription()
	if err != nil {
		fatalf("%v", err)
	}
	if desc == "" {
		fmt.Fprintln(os.Stderr, "empty description; nothing created")
		os.Exit(1)
	}
	path, err := q.NewItem(desc, q.ClaudeSlug)
	if err != nil {
		fatalf("%v", err)
	}
	fmt.Printf("created %s\n", path)
}

func legacyRun(args []string) {
	fs := flag.NewFlagSet("orange legacy run", flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("AGENTS_DIR"), "queue directory (default $AGENTS_DIR, else the nearest .orange/)")
	budget := fs.String("budget", "5", "max USD per implement run (--max-budget-usd)")
	fs.Parse(args)

	failures, err := queue.New(resolveQueueDir(*dir)).Run(*budget)
	if err != nil {
		fatalf("%v", err)
	}
	if failures > 0 {
		fatalf("%d item(s) failed or blocked", failures)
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
		found, ok := queue.Find(cwd)
		if !ok {
			fatalf("no %s found here or in any parent directory; run 'orange legacy init'", queue.DirName)
		}
		dir = found
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fatalf("%v", err)
	}
	return abs
}
