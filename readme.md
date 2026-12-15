# Brief: local agent orchestration for my feature workflow 

Codename: ORANGE

Context for picking up this project in a new session. It summarizes the design decisions made so far. The current implementation is `tick`, a Go program in this directory (`main.go`, `plan.go`, `implement.go`, `commit.go`, `agent.go`, `item.go`).

## Goal

Today I do all feature work in one long Claude Code chat: "I want to add X", then Claude creates a GitHub issue, writes a plan, I review it, Claude implements, tests, commits, pushes, and opens a PR linked to the issue, then I verify, merge and deploy.

I want to turn that into an orchestrated pipeline with automated stages and human gates. I'm starting **locally, with folders on disk as the state machine**, and may move it to GitHub (labels as states, Actions as triggers) later. Right now the scope is **planning, implementing and merging**, all local: accepted work is merged into `main` on my machine, and nothing is pushed.

## Design decisions

### Folders are states

One folder per state. Moving a file changes its state. `mv` is atomic on the same filesystem, so it also serves as a lock.

Folder names say who acts next:
- **CAPITALS** are my turn: tick has finished, and the item waits for me to review or unblock it. These are exactly the folders on tick's end-of-run "waiting for you" list.
- **A double dash (`--`)** marks tick's folders. I never put files there.
- **Single-dash lowercase** folders are the only places I move work into: `1-plan/`, `4-build/` and `8-merge/`. Each name says what dropping a file there asks for. (`0-draft/` is my scratch space, and tick never looks at it.)

```
0-draft  1-plan  2--planning  3-PLAN-REVIEW  4--split  4-build  5--building
6-BUILD-BLOCKED  7-BUILD-REVIEW  8-merge  9-MERGE-BLOCKED  A--done
```

| Folder | Owner | Meaning |
|---|---|---|
| `0-draft/` | me | Scratch space. tick never looks here. |
| `1-plan/` | me → tick | "Plan this." I move a finished draft here. |
| `2--planning/` | tick | Claimed. The item's worktree is created, and the agent is planning in it right now. |
| `3-PLAN-REVIEW/` | me | Plan appended, waiting for my review. |
| `4-build/` | me → tick | "Build this." I move a reviewed plan (or an approved split) here. |
| `4--split/` | tick | An approved split. The parent waits here until all its steps have landed. |
| `5--building/` | tick | Claimed. The agent is implementing it in a worktree. |
| `6-BUILD-BLOCKED/` | me | The agent has questions, or the run or tests failed (a `## Blocked` note says why), or merging `main` in conflicted (a `## Merge conflict` note). |
| `7-BUILD-REVIEW/` | me | Implemented, tests passed, committed on the item's branch. |
| `8-merge/` | me → tick | "Merge this." I accepted the work; tick squashes it into `main` as one commit. |
| `9-MERGE-BLOCKED/` | me | The merge couldn't go ahead safely (a `## Blocked` note says why), or merging `main` into the branch conflicted (a `## Merge conflict` note). |
| `A--done/` | tick | Squashed into `main`, worktree removed, branch deleted. The file is the record. |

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

- **Me:** write requests and move them into the queues (`0-draft → 1-plan`, `3-PLAN-REVIEW → 4-build`, `7-BUILD-REVIEW → 8-merge`). I review plans, answer blocked items, and review branches.
- **tick (plain Go, no LLM):** finds work, makes every state change, runs the agent, saves its output.
- **Agent (`claude -p`):** turns a request plus a codebase into a plan, or a plan into code changes. It doesn't know folders or a pipeline exist. It never moves files, and it never runs git.

The planner returns the plan as its final output, and tick appends it to the file. So the planner needs **no write access** at all. If the item has a `test:` line, the planner can also run that one command (`Bash(<test>:*)`), for example to see what currently passes or fails.

The planner runs in the item's worktree, never in my checkout. tick creates the worktree when it claims the item from `1-plan/`, and it lives until the merge stage removes it. So the planner sees a clean tree without my uncommitted edits, plans against exactly the tree the implementer will build on, and can run tests without touching my checkout. Tripwires while planning: my checkout must not change at all. In the worktree, tracked files and `HEAD` must not change, but untracked files (test output) are allowed. A failed plan keeps its worktree, and the next run reuses it.

### Execution model

- At the end of every run, tick lists the items waiting on me (in `3-PLAN-REVIEW/`, `6-BUILD-BLOCKED/`, `7-BUILD-REVIEW/` and `9-MERGE-BLOCKED/`), one per line as `/full/path:LINE: folder: what to do`. That's the compiler-error format, so in an Emacs compilation buffer (`M-x compile RET ./tick`) each line is highlighted and clickable. LINE is the item's last `## ` heading, so a click lands on the newest plan, `Blocked` note or `Implemented` note.
- tick is a one-shot run: it processes everything in `1-plan/`, `4-build/` and `8-merge/` one item at a time, then exits. I run it by hand for now. A polling loop or file watcher (`watchexec`, `fswatch`, `inotifywait`) can come later.
- For each planning item: `mv 1-plan → 2--planning`, run `claude -p` and **block** until it exits, append the plan, `mv 2--planning → 3-PLAN-REVIEW`. The process exiting is the "done" signal. The other stages work the same way: claim by moving, run, move to the next folder.
- Parallelism (one background worker per item, with a cap) is deferred.

### Implement stage

- For each item in `4-build/`: claim it into `5--building/`, then reuse the item's **git worktree** from planning (or create it, for an item that skipped planning) inside the target repo at `<repo>/.worktrees/<item>` on branch `orange/<item>`, branched from the repo's `HEAD` at the time it's created (normally when planning starts). tick adds `/.worktrees/` to the repo's `.git/info/exclude` (local, never committed), so the worktrees don't show in `git status`. Your own checkout's files are never touched.
- The agent gets `Read, Grep, Glob, Edit, Write` and `Bash`. The permission rules limit Bash to the item's `test:` command (`Bash(<test>:*)`) plus `rm`, `mv` and `mkdir` (`Bash(rm:*)`, `Bash(mv:*)`, `Bash(mkdir:*)`, for deleting, moving and renaming files and creating directories), and `dontAsk` denies everything else. Tested: all three work inside the worktree, and Claude Code's path checks deny them for absolute paths and `../` escapes outside it (in either direction for `mv`, and through a subdirectory like `newdir/../../..` for `mkdir`). `--restricted` confines file edits to the worktree. The run is capped by `--max-turns 150` and `--max-budget-usd` (`-budget`, default $5).
- **Before the agent starts, tick brings the branch up to date with `main`** (or `base:`), by merging it into the worktree. The agent has no git, and gets none: git in the agent could touch other items' branches and worktrees (one shared `.git`) or push with my credentials.
  - First run: the branch has no changes of its own yet, so this is a fast-forward and can't conflict.
  - Resumed item: a real merge, recorded as a merge commit (`Merge main into orange/<item>`).
  - **Conflict:** tick aborts the merge (the worktree is left exactly as it was), does **not** start the agent, and moves the item to `6-BUILD-BLOCKED/` with a `## Merge conflict` note: the conflicting files, the commits on `main` that caused it, and the commands to resolve it by hand in the worktree. Concurrent work colliding is unusual and worth human eyes. After resolving and committing, move the item back to `4-build/`.
- **Worktrees are kept clean between runs.** When a run ends blocked or failed and left changes, tick commits them on the branch as `wip: <item>`. Leftover uncommitted changes at the start of a run (e.g. hand edits) are committed the same way before the merge. Nothing is lost, and the next merge isn't blocked.
- It ends with a structured verdict (`--json-schema`): `status: done|blocked`, a summary, questions, and a commit message.
- **blocked** → tick appends `## Blocked` with the agent's questions, commits any partial work as `wip: <item>`, and moves the item to `6-BUILD-BLOCKED/`.
- **done** → tick stages the changes, **re-runs the tests itself as a hard gate**, commits on the branch (if the run made no new changes but the work is already on the branch, e.g. as a WIP commit from an earlier run, it accepts that and makes no new commit; it only fails if the branch has nothing compared to `main`), appends `## Implemented` (commit, files, cost, and the branch's diff against `main`, cut at 1000 lines), and moves the item to `7-BUILD-REVIEW/`.
- **Any failure** (tests fail, budget or turns exhausted, no changes, an environment check or tripwire trips) → `6-BUILD-BLOCKED/` with the reason. Nothing retries automatically.
- To resume, add `## Answers` (or `## Feedback` from review) to the item and move it back to `4-build/`. tick reuses the worktree and branch, and a successful run adds another commit.
- Tripwires: the main checkout's `git status` must not change, and the worktree's `HEAD` must not move during the run (the agent must not commit).
- Known wart: `git add -A` commits everything that isn't ignored, including artifacts from the agent's own test runs. Keep a proper `.gitignore`. The `## Implemented` note lists the committed files, so you'll see any strays.

### Merge stage (no agent)

Every item lands on `main` as **one squashed commit with a clean message**. The branch's WIP commits, sync merges and review rounds never reach `main`. For each item in `8-merge/`:

1. **Sync:** merge `main` (or `base:`) into the branch, in the worktree. This is the same step the implement stage runs. A conflict sends the item to `9-MERGE-BLOCKED/` with a `## Merge conflict` note, and nothing else happens. If `main` had moved, the combined code is untested, so tick runs `test:` first, and a failure goes to `9-MERGE-BLOCKED/`.
2. **Squash:** in my checkout, `git merge --squash orange/<item>`. The branch now contains `main`, so this can't conflict, and the result is exactly the branch's tree.
3. **Commit:** the subject is the `Commit message:` line from the latest `## Implemented` note (the implementer's suggestion), the body is that note's summary wrapped at 72, and an `Orange-Item: <item>` trailer is added. If there's no note, the subject falls back to `orange: <item>`.
4. **Clean up:** remove the worktree (`git worktree remove`, never forced). After a squash, git considers the branch unmerged, so tick first verifies that `main`'s tree matches the branch exactly, and only then deletes it with `git branch -D`. If they don't match, the branch is kept and the note says so.

It refuses and moves the item to `9-MERGE-BLOCKED/`, changing nothing on `main`, when:
- the worktree has uncommitted changes (so nothing is lost)
- my checkout isn't on the base branch, or has uncommitted changes to tracked files (untracked files are fine; git itself refuses if one would be overwritten)
- the branch doesn't exist, or it's behind `main` and has no worktree to sync in
- the sync conflicts, or the tests fail after the sync

To retry, fix the cause and move the item back to `8-merge/`. If the worktree or branch can't be removed after the commit lands, the item still goes to `A--done/`, and the note and a warning say what's left over.

**Why squash, even with review loops.** A branch's commits are artifacts of tick's process, not units of work anyone chose:
- `wip:` commits are cut wherever a run happened to stop, and may not even build.
- Sync merges record syncing, not work.
- Per-run commits are "one agent session", not "one logical change".

The real history of a review loop (the feedback, the blocked questions and answers, what each round changed) lives in the item file, which is kept in `A--done/`. The `Orange-Item:` trailer links the commit to it. One item, one commit keeps every change reviewable and revertable on its own. If an item needs several commits, it should be several items (see "Splitting large jobs" below). Possible later: a per-item `merge: keep` option for a plain `--no-ff` merge, or a short review log in the squash commit's body if the review history should live in the repo. Neither is built until a real case needs it.

### Revisions

To ask for changes, I add a `## Feedback` section to a planned item and move it back to `1-plan/`. The planner sees the earlier plan plus my feedback and writes a revised plan. Open questions from the planner go in the plan, under "Risks and open questions".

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

- Crash handling beyond the minimum (an item stuck in `2--planning/` or `5--building/` after tick is killed, retry limits, a PID in the frontmatter). For now, a failed plan goes back to `1-plan/`, a failed implementation goes to `6-BUILD-BLOCKED/`, and tick exits non-zero.
- Pushing `main` (or a branch plus a PR linked to the issue). Everything stays local.
- Bash beyond the test command, `rm`, `mv` and `mkdir` (linters, formatters, builds, `go mod tidy`). If needed: a per-item `tools:` frontmatter option adding extra `Bash(...)` prefixes, with `git` always refused. git in the agent could reach other items' branches and worktrees (one shared `.git`) or push with my credentials; tick does all git work.
- A `setup:` frontmatter command (e.g. `npm ci`) that tick runs once after creating a worktree. Fresh worktrees have no `node_modules`, virtualenv or build cache, so `test:` can fail in projects that need an install step.
- A discard folder (e.g. `Z-dropped/`) for items that won't be implemented: tick removes the worktree but keeps the branch, since deleting unmerged work loses it.
- An independent review agent before PRs reach me, with a cap on implement↔review rounds
- Polling or watcher, and parallelism
- Moving to GitHub: labels as states, `claude-code-action` on `issues: labeled`. Only humans add the labels that start work, since the action refuses bot actors unless they're listed in `allowed_bots`

### Splitting large jobs into steps

Large jobs, like a refactor that should land in stages, should be broken into sub-items. The planner is the place to decide that: it already reads the codebase and judges the approach, and "this is too big for one step" is a planning judgment. Squashing fits this well: each step lands on `main` as its own small, bisectable commit.

**A split parent never does any code work itself.** Its job is the decision (the split I approved) and the record. Anything that touches code is a step, including a final cleanup like "remove the old API once everything has moved". So every commit on `main` comes from exactly one item. A parent produces no commit; each child's squash commit gets an `Orange-Parent:` trailer next to its `Orange-Item:`.

**Flow:**

1. **Planning decides.** The planner gives a structured verdict (`--json-schema`): either `plan` or `split`. The prompt says to prefer a plan, to split when one change would be too big to review well or when the item asks for stages, and that a plan lands as exactly one commit, so it shouldn't plan a series of commits. (Tested: without that last rule, the real planner planned "6 commits" for a job that asked for stages. With it, it split the job into 5 self-contained steps.) For a split, tick appends the steps under `## Split (timestamp)` instead of `## Plan (timestamp)`. tick picks the heading, so it always knows which is which. Each step is a `### Step N: <title>` subsection with the step's request below it. The parent goes to `3-PLAN-REVIEW/` as usual.
2. **I review the split.** This is where I'd say "merge steps 2 and 3" or "do X first", either as `## Feedback` (sent back to `1-plan/` for a revised split, or a plain plan instead) or by editing the steps directly.
3. **Approval = moving it to `4-build/`.** In `4-build/`, the *latest* `## Plan` or `## Split` heading decides what happens. A plan is implemented as today. For a split, tick:
   - reads the `### Step` subsections **as they are in the file then**, so my edits count (order comes from the file, and the "Step N:" prefix is optional), and creates one child item per step in `1-plan/`, named `<parent>-<N>-<title>`. Below the step's request, each child gets a `## Context` section with the whole job's request and the list of steps, its own marked. Each child has the parent's `repo:`, `test:` and `base:`, plus `parent: <parent>`, and from step 2 on, `after: <previous step>`. Its body is the step's request.
   - removes the parent's worktree and branch. Planning created them, but they're unused; the branch has no commits, so the safe `git branch -d` works.
   - appends `## Split into` (the list of children) and moves the parent to **`4--split/`**. It can't stay in `4-build/`, or tick would pick it up again every run. The name sorts right next to `4-build/`, where the parent left the main line, and says why it's there; tick looks folders up by exact name, so sharing the `4` is fine. `4--split/` is tick-owned (like `2--planning/` and `5--building/`), so it isn't on the end-of-run "waiting for you" list.
4. **Children run just in time.** A child is an ordinary item, but tick only picks it up from `1-plan/` once its `after:` dependency is in `A--done/`. So each step is planned after the previous one is merged, and its plan reads the real code instead of guessing what the earlier step will produce. tick lists children that are waiting with their dependency ("waiting on <step>"), so it's clear why they aren't moving.
5. **The parent finishes** when all its children are in `A--done/`: tick appends a summary (each child and its commit on `main`) and moves the parent to `A--done/`. Its file is the record of the whole job.

**Also:**
- **Steps can be split again** (a child's planner may split it), down to depth 2 (`maxSplitDepth`). At the limit, the planner's schema only allows `plan`, so it can't split further. Every split is still a human gate.
- **Later:** independent steps (no `after:` chain between them) could run in parallel once tick supports parallelism.
- **A stuck child keeps the parent waiting.** The parent stays in `4--split/` until every child is in `A--done/`. When one of its children is in `6-BUILD-BLOCKED/` or `9-MERGE-BLOCKED/`, the end-of-run "waiting for you" list also shows the parent, naming the stuck child, so a stalled job is visible from both ends.

## Next steps

1. Run tick on a few real items and tune `prompts/plan.md` and `prompts/implement.md`.
2. ~~Decide on flags; add init-event check and `git status` tripwire.~~ Done (see Safety findings). `--bare` remains optional.
3. ~~Design the implement stage.~~ ~~Merge accepted work and clean up worktrees.~~ Done. Next: decide whether and when to push.
4. ~~Build job splitting.~~ Done. Next: try it on a real large job.

## Running tick

```sh
go build -o tick .   # Go 1.23+
./tick               # queue = current directory
./tick -dir ~/somewhere/else
./tick -budget 2     # max USD per implement run (default 5)
go test ./...        # frontmatter, init-event check, slugs
```
