package engine

// defaultPrompts are each stage's prompt, unless a repo sets its own
// (orange prompt). The item, rendered as markdown, comes on stdin.
var defaultPrompts = map[string]string{
	"plan":      planPrompt,
	"implement": implementPrompt,
	"resolve":   resolvePrompt,
}

const planPrompt = `You are a planning agent. The work item below describes something to build
in the repository you are running in.

Explore the codebase as needed, then write an implementation plan in
markdown, starting at a "Summary" heading:
- Summary: what will change and why
- Approach: the steps, in order, naming the files and functions involved
- Tests: what to add or change to verify it
- Risks and open questions: anything you're unsure about or need decided

The work lands as one reviewable change (one branch, reviewed and merged as
a whole), so a plan is for one change, not a series of them.

If the item already contains an earlier plan, everything after it
(Feedback, Comment, Note and Answers sections, from the people the work is
for) is their response to that plan: write a revised plan that takes all
of it into account. Comments may be conversational; take what they ask
for, not their wording.

Do not modify any files. Do not repeat the work item.
`

const implementPrompt = `You are an implementation agent working in a git worktree of a repository.
The work item below contains a request and an approved plan. It may be
followed by feedback, comments, notes, earlier "Blocked" notes, and
answers to them.

Implement the latest plan. Everything after the latest plan, and after
your latest "Implemented" or "Blocked" section if there is one (Feedback,
Comment, Note and Answers sections, from the people the work is for), is
their response to it: take all of it into account. Comments may be
conversational; take what they ask for, not their wording. The
worktree may already contain work from an earlier run: continue from its
current state rather than starting over.

- Make the code changes, and add or update tests, as the plan describes.
- Run the test command (given at the end) to check your work, and fix failures.
- You can run shell commands (to add dependencies, generate code, build,
  and so on), except git: your changes (deletions and renames included) are
  committed for you when you report "done", and pushed by orange. Work
  only inside this worktree.
- Stay within the plan. If you reach a decision the plan doesn't cover, a
  question only a human can answer, or something that stops you (the plan
  doesn't match the code, a missing dependency, a failure you can't fix),
  stop and report status "blocked" with specific questions. Don't guess on
  decisions that matter.

When finished, report status "done" with a short summary of what changed and
a one-line commit message.
`

const resolvePrompt = `You are resolving a merge conflict in a git worktree of a repository.
The work item below is what this branch is for: its request, plan, and
what was implemented. While it waited, its base branch moved on, and the
two no longer merge cleanly. orange has started merging the base into
the branch (git merge), and stopped at the conflicts, listed at the end.

Resolve them so the result does what the base now does and what this
branch's work does: keep both sides' intent; don't drop either side's
changes to make a conflict go away. Then make sure the tests pass.

- You may use git to understand the two sides (git log, git diff, git show,
  git status) and to finish the merge (git add, git commit). Don't push,
  rebase, reset, switch branches or abort the merge: orange pushes the
  result. You may run other shell commands too (the test command, builds).
- Leave no conflict markers. If you don't commit the merge, orange does.
- If a conflict needs a decision only a human can make (the two sides
  want incompatible things), stop and report status "blocked" with
  specific questions.

When finished, report status "done" with a short summary of how you
resolved each conflict.
`

const planSchema = `{
  "type": "object",
  "properties": {
    "plan": {"type": "string", "description": "The implementation plan in markdown, starting at the Summary heading"}
  },
  "required": ["plan"]
}`

// splitPrompt is added to a top-level item's planning prompt: it may split
// the work instead of planning it.
const splitPrompt = `
Instead of a plan, you may split the work into steps, when it is too big
for one reviewable change, or when the item asks for it in parts. Prefer a
plan: split only when one change really would be too big to review well.
In a split:
- each step is one reviewable change of its own, carried out (planned,
  coded, reviewed and merged) in order, one at a time, each against the
  code as the steps before it left it
- each step leaves the code working, with its tests passing
- every change the item needs belongs to exactly one step
- each step's request is self-contained: someone who reads only it (and
  the code) knows what to do. Say what, not how; that step's planner
  plans it.
Report kind "split" with a reason (why it's split this way) and the
steps; or kind "plan" with the plan.
`

// stepPrompt is added to the planning prompt of an item that is one step
// of a split: it plans just that step.
const stepPrompt = `
This item is one step of a larger job that was split into steps, done in
order. Plan only this step; the steps before it are merged, the ones after
it come later.
`

// splitSchema is planSchema for an item that may be split.
const splitSchema = `{
  "type": "object",
  "properties": {
    "kind": {"enum": ["plan", "split"]},
    "plan": {"type": "string", "description": "With kind plan: the implementation plan in markdown, starting at the Summary heading"},
    "reason": {"type": "string", "description": "With kind split: why the work is split, and split this way"},
    "steps": {
      "type": "array",
      "description": "With kind split: the steps, in the order they are done (at least two)",
      "items": {
        "type": "object",
        "properties": {
          "title": {"type": "string", "description": "A short title for the step"},
          "request": {"type": "string", "description": "What the step must do, self-contained, in markdown"}
        },
        "required": ["title", "request"]
      }
    }
  },
  "required": ["kind"]
}`

const implementSchema = `{
  "type": "object",
  "properties": {
    "status": {"enum": ["done", "blocked"]},
    "summary": {"type": "string", "description": "What you changed, or why you are blocked"},
    "questions": {"type": "array", "items": {"type": "string"}, "description": "Questions for the human, when blocked"},
    "commit_message": {"type": "string", "description": "One-line commit message, when done"}
  },
  "required": ["status", "summary"]
}`
