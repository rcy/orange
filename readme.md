# Brief: local agent orchestration for my feature workflow 

Codename: ORANGE

Context for picking up this project in a new session. It summarizes the design decisions made so far. The current implementation is `tick`, a Go program in this directory (`main.go`, `plan.go`, `implement.go`, `commit.go`, `agent.go`, `item.go`).

## Goal

Today I do all feature work in one long Claude Code chat: "I want to add X", then Claude creates a GitHub issue, writes a plan, I review it, Claude implements, tests, commits, pushes, and opens a PR linked to the issue, then I verify, merge and deploy.

I want to turn that into an orchestrated pipeline with automated stages and human gates. I'm starting **locally, with folders on disk as the state machine**, and may move it to GitHub (labels as states, Actions as triggers) later. Right now the scope is **planning, implementing and merging**, all local: accepted work is merged into `main` on my machine, and nothing is pushed.

## Design decisions

### Folders are states

One folder per state. Moving a file changes its state. `mv` is atomic on the same filesystem, so it also serves as a lock.

| Folder | Owner | Meaning |
|---|---|---|
| `0-draft/` | me | Scratch space. tick never looks here. |
| `1-ready/` | queue | Ready for the agent to plan. I move files here when they're done. |
| `2-planning/` | tick | Claimed. The item's worktree is created, and the agent is planning in it right now. |
| `3-planned/` | me | Plan appended, waiting for my review. |
| `4-ready/` | queue | Plan approved, ready for the agent to implement. |
| `5-hacking/` | tick | Claimed. The agent is implementing it in a worktree. |
| `6-blocked/` | me | The agent has questions, or the run or tests failed. A `## Blocked` note says why. |
| `7-review/` | me | Implemented, tests passed, committed on the item's branch. |
| `8-commit/` | queue | I accepted the work. tick merges it into `main`. |
| `9-blocked/` | me | The merge couldn't go ahead safely. A `## Blocked` note says why. |
| `A-done/` | — | Merged, worktree removed, branch deleted. The file is the record. |

The number prefixes keep the folders in pipeline order. Every agent stage is *queue → active → waiting for a human*.

### Each item is one markdown file that holds its whole history

It holds the request, then `## Plan (timestamp)`, then my `## Feedback`, then revised plans appended below. Frontmatter names the target repo, which is required. The implement stage also requires `test:`, the command that runs the repo's tests:

```markdown
---
repo: ~/code/myapp
test: go test ./...
base: main          # optional: the branch to merge into (default main)
---
Add a dark mode toggle to the settings page...
```

### The queue lives outside the code repo

It lives in this directory (tick uses `-dir`, else `$AGENTS_DIR`, else the current directory), not inside the code repo, because:
- worktrees would each get their own copy of the state
- moving files around would add noise to git
- implement agents could commit or tidy away their own queue
- one queue can serve multiple repos

Project conventions stay in the repo's `CLAUDE.md`. If an approved plan is worth keeping, it goes into the PR description or `docs/plans/` through the PR.

### Responsibilities: tick owns *where* things are, the agent owns *what's in them*

- **Me:** write requests and move them into the queues (`0-draft → 1-ready`, `3-planned → 4-ready`, `7-review → 8-commit`). I review plans, answer blocked items, and review branches.
- **tick (plain Go, no LLM):** finds work, makes every state change, runs the agent, saves its output.
- **Agent (`claude -p`):** turns a request plus a codebase into a plan, or a plan into code changes. It doesn't know folders or a pipeline exist. It never moves files, and it never runs git.

The planner returns the plan as its final output, and tick appends it to the file. So the planner needs **no write access** at all. If the item has a `test:` line, the planner can also run that one command (`Bash(<test>:*)`), for example to see what currently passes or fails.

The planner runs in the item's worktree, never in my checkout. tick creates the worktree when it claims the item from `1-ready/`, and it lives until the merge stage removes it. So the planner sees a clean tree without my uncommitted edits, plans against exactly the tree the implementer will build on, and can run tests without touching my checkout. Tripwires while planning: my checkout must not change at all. In the worktree, tracked files and `HEAD` must not change, but untracked files (test output) are allowed. A failed plan keeps its worktree, and the next run reuses it.

### Execution model

- tick is a one-shot run: it processes everything in `ready/` one item at a time, then exits. I run it by hand for now. A polling loop or file watcher (`watchexec`, `fswatch`, `inotifywait`) can come later.
- For each item: `mv ready → planning`, run `claude -p` and **block** until it exits, append the plan, `mv planning → planned`. The process exiting is the "done" signal.
- Parallelism (one background worker per item, with a cap) is deferred.

### Implement stage

- For each item in `4-ready/`: claim it into `5-hacking/`, then reuse the item's **git worktree** from planning (or create it, for an item that skipped planning) inside the target repo at `<repo>/.worktrees/<item>` on branch `orange/<item>`, branched from the repo's `HEAD` at the time it's created (normally when planning starts). tick adds `/.worktrees/` to the repo's `.git/info/exclude` (local, never committed), so the worktrees don't show in `git status`. Your own checkout's files are never touched.
- The agent gets `Read, Grep, Glob, Edit, Write` and `Bash`. The permission rules limit Bash to the item's `test:` command (`Bash(<test>:*)`) plus `rm`, `mv` and `mkdir` (`Bash(rm:*)`, `Bash(mv:*)`, `Bash(mkdir:*)`, for deleting, moving and renaming files and creating directories), and `dontAsk` denies everything else. Tested: all three work inside the worktree, and Claude Code's path checks deny them for absolute paths and `../` escapes outside it (in either direction for `mv`, and through a subdirectory like `newdir/../../..` for `mkdir`). `--restricted` confines file edits to the worktree. The run is capped by `--max-turns 150` and `--max-budget-usd` (`-budget`, default $5).
- It ends with a structured verdict (`--json-schema`): `status: done|blocked`, a summary, questions, and a commit message.
- **blocked** → tick appends `## Blocked` with the agent's questions and moves the item to `6-blocked/`. The worktree keeps any partial work.
- **done** → tick stages the changes, **re-runs the tests itself as a hard gate**, commits on the branch, appends `## Implemented` (commit, files, cost), and moves the item to `7-review/`.
- **Any failure** (tests fail, budget or turns exhausted, no changes, an environment check or tripwire trips) → `6-blocked/` with the reason. Nothing retries automatically.
- To resume, add `## Answers` (or `## Feedback` from review) to the item and move it back to `4-ready/`. tick reuses the worktree and branch, and a successful run adds another commit.
- Tripwires: the main checkout's `git status` must not change, and the worktree's `HEAD` must not move during the run (the agent must not commit).
- Known wart: `git add -A` commits everything that isn't ignored, including artifacts from the agent's own test runs. Keep a proper `.gitignore`. The `## Implemented` note lists the committed files, so you'll see any strays.

### Merge stage (no agent)

- For each item in `8-commit/`, tick merges `orange/<item>` into `main` (or `base:`) with `git merge --no-ff` (message `Merge orange/<item>`), **in the repo's own checkout**. Then it removes the worktree (`git worktree remove`, never forced), deletes the branch (`git branch -d`, the safe form), appends `## Merged` with the merge commit, and moves the item to `A-done/`.
- It refuses and moves the item to `9-blocked/`, changing nothing, when:
  - the worktree has uncommitted changes (so nothing is lost)
  - the main checkout isn't on the base branch, or has uncommitted changes to tracked files (untracked files are fine; git itself refuses a merge that would overwrite one)
  - the branch doesn't exist
- On a merge conflict, tick runs `git merge --abort` and the item goes to `9-blocked/` with git's output. `main` is left unchanged.
- To retry, fix the cause and move the item back to `8-commit/`.
- If the worktree or branch can't be removed after a successful merge, the item still goes to `A-done/`. The note and a warning say what's left over.

### Revisions

To ask for changes, I add a `## Feedback` section to a planned item and move it back to `ready/`. The planner sees the earlier plan plus my feedback and writes a revised plan. Open questions from the planner go in the plan, under "Risks and open questions".

## Safety findings (important)

- `claude -p` loads my **whole personal setup**, the same way an interactive session does: MCP servers, connectors, hooks, skills, `CLAUDE.md`, and allow rules from settings. In a test, a `claude -p` run **read my email without asking**, through an MCP server I'd connected in Claude Desktop.
- `--allowedTools` controls *permission*, not *availability*. Unlisted tools still exist. Calls that need no approval (reads in the working directory, read-only shell commands, subagents) run anyway.
- `--permission-mode dontAsk` denies anything that would prompt. That's fail-closed only for calls that *need* approval. Anything my inherited config already approves goes straight through.
- Deny rules accept globs (`"*"`, `"mcp__*"`). Allow rules accept globs only after a server prefix (`mcp__github__*`). Deny always beats allow, so `--disallowedTools "*"` plus an allowlist gives you no tools at all.
- **Current mitigation in tick (planner):** `--restricted --tools "Read,Grep,Glob"` (plus `Bash`, limited to the `test:` command, when the item has one) `--allowedTools "Read,Grep,Glob" --disallowedTools "mcp__*" --strict-mcp-config --permission-mode dontAsk --max-turns 40`. `--tools` limits which built-in tools *exist*, not just which are permitted. `--strict-mcp-config` with no `--mcp-config` loads no MCP servers. `--restricted` ignores user/project/local settings files, so inherited allow rules don't apply. A test run's init event showed only `Glob, Grep, Read` and no MCP servers. Skills and subagents are still listed, but without the `Skill`/`Agent` tools they can't be invoked.
- **Still an option:** `--bare`. It skips auto-discovery of hooks, skills, commands, subagents, MCP servers, memory and `CLAUDE.md`, and loads only what's passed with flags (`--mcp-config`, `--append-system-prompt-file`, `--settings`). Tradeoffs: it requires `ANTHROPIC_API_KEY` (no subscription login), it still reads settings files and their permission rules, and `CLAUDE.md` has to be passed in explicitly.
- **Enforced checks in tick:** (1) it runs with `--output-format stream-json --verbose`, and if the `system/init` event shows any tool outside the stage's list (planner: `Read,Grep,Glob`; implementer: those plus `Edit,Write,Bash` and the `StructuredOutput` tool that `--json-schema` adds) or any MCP server, tick aborts the run (it kills claude's whole process group, then sweeps the group again after exit to catch a child forked mid-kill) and the item fails. (2) It compares `git status --porcelain` in the target repo before and after the run, and fails the item if anything changed. (3) It accepts the output only if the final `result` event has `subtype: success` and `is_error: false`.
- **Note:** the shell has `ANTHROPIC_API_KEY` set, which disables claude.ai connectors. The Makefile blanks it so runs use the subscription login. Tested that way, `--strict-mcp-config` still loaded no MCP servers, and the init check would catch it if one ever did.
- **Principle:** an unattended agent should declare its whole environment explicitly, not inherit mine.

## Deliberately deferred

- Crash handling beyond the minimum (an item stuck in `2-planning/` or `5-hacking/` after tick is killed, retry limits, a PID in the frontmatter). For now, a failed plan goes back to `1-ready/`, a failed implementation goes to `6-blocked/`, and tick exits non-zero.
- Pushing `main` (or a branch plus a PR linked to the issue). Everything stays local.
- Bash for anything other than the test command (linters, formatters, builds).
- An independent review agent before PRs reach me, with a cap on implement↔review rounds
- Polling or watcher, and parallelism
- Moving to GitHub: labels as states, `claude-code-action` on `issues: labeled`. Only humans add the labels that start work, since the action refuses bot actors unless they're listed in `allowed_bots`

## Next steps

1. Run tick on a few real items and tune `prompts/plan.md` and `prompts/implement.md`.
2. ~~Decide on flags; add init-event check and `git status` tripwire.~~ Done (see Safety findings). `--bare` remains optional.
3. ~~Design the implement stage.~~ ~~Merge accepted work and clean up worktrees.~~ Done. Next: decide whether and when to push.

## Running tick

```sh
go build -o tick .   # Go 1.23+
./tick               # queue = current directory
./tick -dir ~/somewhere/else
./tick -budget 2     # max USD per implement run (default 5)
go test ./...        # frontmatter, init-event check, slugs
```
