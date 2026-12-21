// orange — a headless orchestrator for AI-assisted work on git repos.
//
// The orange service (`orange serve`) is a long-running process that owns
// all state: the repos it works on and the items of work in them, each moving
// through a state machine (internal/workflow). State is an event log
// (internal/domain, stored with github.com/rcy/evoke), never parsed out of
// files. Every other command is a client of the service's API
// (internal/api) and fails if the service isn't running.
//
//	orange serve           run the service (Ctrl-C to stop)
//	orange init <remote>   register a repo: owner/name on Tangled (rcy.sh/test),
//	                       or any git URL
//	orange repos           list the registered repos
//	orange new             write a new item (a draft) in $EDITOR
//	orange status          items by repo and state, and what's waiting for
//	                       you (the default command)
//	orange show N          print item N
//	orange fire N <ev>     move item N by firing event ev
//	orange approve N       fire approve; revise N and retry N also take
//	                       your feedback or answers, from -m or $EDITOR
//	orange runs N          item N's agent runs
//	orange run <id>        an agent run's transcript (-f follows a live one)
//	orange events [-f]     print (and follow) the event log
//	orange sql [query]     sqlite3, read-only, on the event store
//	orange legacy <cmd>    the old file-based .orange/ queue (init, new,
//	                       status, run), until the service runs agents
//	orange version         print the build's version and commit
//
// The service keeps everything in its home, $ORANGE_HOME (default
// ~/.local/state/orange): the event store, the API socket, and its clones of
// the registered repos. Repos are registered by remote, not by a checkout on
// your disk. Items are rendered as markdown when shown, not kept as files.
//
// The packages:
//
//	internal/remote    parsing owner/name and git URLs into remotes
//	internal/domain    events, commands, and the Repo and Item aggregates
//	internal/service   the store, the serialized dispatcher, and the views
//	internal/api       the HTTP API on the service's unix socket
//	internal/client    the API client the CLI uses
//	internal/workflow  the state machine
//
// The legacy queue's packages (internal/queue, internal/item,
// internal/agent, internal/gitutil) are described in legacy.go.
package main

import (
	"fmt"
	"os"
	"strings"
)

const usage = `usage: orange <command> [flags]

  serve              run the orange service, which plans and codes items with
                     claude (keeps running; Ctrl-C to stop; -budget, -interval,
                     -no-engine)
  init <remote>      register a repo: owner/name on Tangled, or a git URL
                     (-base branch, default the remote's HEAD; -test command)
  repos              list the registered repos
  new                write an item in $EDITOR (or -t title [-m body]); it starts as a draft
  status             items by repo and state, and what's waiting for you (default)
  show N             print item N
  fire N <event>     move item N by an event (-m note, -expect state, -as engine)
  approve N          fire approve on item N
  revise N           fire revise, with feedback from -m or $EDITOR
  retry N            fire retry, with answers from -m or $EDITOR
  set [N] key value  set an item's field (title, test, base), or the repo's
                     (base, test)
  prompt plan|implement
                     edit the repo's prompt for a stage in $EDITOR (-show, -default)
  runs N             list item N's agent runs
  run <id>           an agent run's transcript (-f to follow it, -raw, -input)
  events             print the event log (-since N; -f to keep following it;
                     -output to include agents' messages)
  sql [query]        run sqlite3 (read-only) on the service's event store
  legacy <command>   the old .orange/ queue: init, new, status, run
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
	case "prompt":
		runPrompt(args)
	case "runs":
		runRuns(args)
	case "run":
		runRun(args)
	case "sql":
		runSQL(args)
	case "legacy":
		runLegacy(args)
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
