// orange — a headless orchestrator for AI-assisted work on git repos.
//
// The orange service (`orange serve`) is a long-running process that owns
// all state and does the work. Repos are registered by remote; the service
// clones them into its home and never touches a checkout on your disk.
// Each item of work moves through a state machine (internal/workflow):
// you write it, an agent plans it, you approve the plan, an agent codes it
// in a worktree, orange runs the tests, commits and pushes the item's
// branch, and you review and merge that on the forge; orange notices the
// merge and the item is done. Everything that happens is an event in the
// service's event log (internal/domain, stored with github.com/rcy/evoke),
// agent transcripts included; nothing is parsed out of files. Every other
// command is a client of the service's API (internal/api) and fails if the
// service isn't running.
//
//	orange serve           run the service and its engine (Ctrl-C to stop)
//	orange init <remote>   register a repo: owner/name on Tangled (rcy.sh/test),
//	                       or any git URL; the service clones it
//	orange repos           list the registered repos
//	orange set [N] k v     set an item's or the repo's fields (test, base, title)
//	orange account         the account orange acts as, for every repo; account
//	                       add <handle> gives it one (an SSH key you publish
//	                       on it), account check tests a push
//	orange prompt <stage>  edit the repo's plan or implement prompt
//	orange new             write a new item (a draft) in $EDITOR
//	orange status          items by repo and state, and what's waiting for
//	                       you (the default command)
//	orange show N          print item N
//	orange fire N <sig>    move item N by firing a signal (start, approve, ...)
//	orange approve N       fire approve; revise N and retry N also take
//	                       your feedback or answers, from -m or $EDITOR
//	orange runs N          item N's agent runs
//	orange run <id>        an agent run's transcript (-f follows a live one)
//	orange events [-f]     print (and follow) the event log
//	orange sql [query]     sqlite3, read-only, on the event store
//	orange version         print the build's version and commit
//
// The service keeps everything in its home, $ORANGE_HOME (default
// ~/.local/state/orange): the event store, the API socket, its clones of
// the registered repos (repos/) and a worktree per item in progress
// (worktrees/). Items are rendered as markdown when shown, not kept as
// files.
//
// The packages:
//
//	internal/remote      parsing owner/name and git URLs into remotes
//	internal/domain      events, commands, and the Repo, Item and Run aggregates
//	internal/workflow    the state machine
//	internal/service     the store, the serialized dispatcher, and the views
//	internal/engine      the work: planning, coding, pushing, noticing merges
//	internal/agent       sandboxed claude -p runs (agenttest: a fake for tests)
//	internal/gitutil     git: clones, worktrees, sync, push, merge detection
//	internal/transcript  agent messages as readable lines
//	internal/tangled     Tangled: reads through its index, writes as orange's account
//	internal/forge       taking work in from Tangled: issues, comments, /commands
//	internal/api         the HTTP API on the service's unix socket
//	internal/client      the API client the CLI uses
package main

import (
	"fmt"
	"os"
	"strings"
)

const usage = `usage: orange <command> [flags]

  serve              run the orange service, which plans and codes items with
                     claude, and reads Tangled for issues assigned to orange
                     (keeps running; Ctrl-C to stop now; -budget, -interval,
                     -tangled-interval, -no-engine, -no-tangled)
  shutdown           stop the service once the agent run in progress is done
                     (it starts no new work meanwhile)
  init <remote>      register a repo: owner/name on Tangled, or a git URL
                     (-base branch, default the remote's HEAD; -test command).
                     An empty repo gets a first commit on main from orange;
                     on Tangled, create the repo and add orange's account as a
                     collaborator first
  repos              list the registered repos
  new                write an item in $EDITOR (or -t title [-m body]); it starts as a draft
  status             items by repo and state, and what's waiting for you (default)
  show N             print item N
  fire N <signal>    move item N by firing a signal: start, approve, revise, ...
                     (-m note, -expect state, -as engine)
  approve N          fire approve on item N
  revise N           fire revise, with feedback from -m or $EDITOR
  retry N            fire retry, with answers from -m or $EDITOR
  set [N] key value  set an item's field (title, test, base), or the repo's
                     (base, test)
  account            the account orange acts as on the forge, for every repo;
                     account add <handle> gives it one (a new SSH key to
                     publish on it); account login signs it in to the forge
                     (an app password); account remove; account check tests a push
  prompt plan|implement
                     edit the repo's prompt for a stage in $EDITOR (-show, -default)
  tangled probe <owner/name>
                     check, as orange's account, its reads and writes on a
                     Tangled repo (writes a test issue, comment and label)
  runs N             list item N's agent runs
  run <id>           an agent run's transcript (-f to follow it, -raw, -input)
  events             print the event log (-since N; -f to keep following it;
                     -output to include agents' messages)
  sql [query]        run sqlite3 (read-only) on the service's event store
  version            print the build's version and commit

N is an item number in the repo given by -repo, else the repo whose remote is
the current checkout's origin, else the only registered repo; or repo#N.

The service's home is $ORANGE_HOME (default ~/.local/state/orange).
`

func main() {
	os.Unsetenv("ANTHROPIC_API_KEY") // force claude.ai login

	if len(os.Args) < 2 {
		runStatus(nil)
		return
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "serve":
		runServe(args)
	case "shutdown":
		runShutdown(args)
	case "init":
		runInit(args)
	case "repos":
		runRepos(args)
	case "new":
		runNew(args)
	case "status":
		runStatus(args)
	case "show":
		runShow(args)
	case "fire":
		runFire(args)
	case "approve":
		runShortcut("approve", false, args)
	case "revise":
		runShortcut("revise", true, args)
	case "retry":
		runShortcut("retry", true, args)
	case "events":
		runEvents(args)
	case "set":
		runSet(args)
	case "account":
		runAccount(args)
	case "tangled":
		runTangled(args)
	case "prompt":
		runPrompt(args)
	case "runs":
		runRuns(args)
	case "run":
		runRun(args)
	case "sql":
		runSQL(args)
	case "version", "-version", "--version":
		runVersion(args)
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

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
