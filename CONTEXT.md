# herdr-docket

Coding tasks handed to agents in Herdr, reviewed and proven before a person
accepts them. One CLI, `docket`, over one SQLite database per machine.

## Words

**Task**:
One change someone asked for, worked in its own git worktree and branch.
_Avoid_: item, ticket, card, issue

**State**:
Where a task stands: todo, queued, running, review, ready, done, failed,
cancelled. Only a `docket` command moves it, and each move is one transaction.
_Avoid_: status, phase, column

**Status**:
The worker's own line on what it is doing now (`docket status`). Display only.

**Start**:
What a new task does: manual (stays todo), next (queued ahead), auto (queued).

**Captain**:
The agent that turns a person's requests into tasks for one repo, in one herdr
space: each space on a repo has its own. It never writes code.

**Worker**:
The agent working one task in its worktree. It reports with `status` and
`ready`.

**Reviewer**:
A read-only agent that reviews one round of a task's work with `finding`,
then ends with `verdict`.

**Finding**:
One problem a reviewer reports, at a level: blocker, major or minor. It has
an id and a state (open, fixed, wontfix); a later round marks it.

**Round**:
One review. `rounds` is how many fix rounds a review may ask for, and
`must_fix` is the levels that send a task back.

**Proof**:
The worker's Markdown account of what changed and how it was checked. docket
keeps a copy outside the worktree.

**Needs you**:
A task waiting on the person, with its reason: `accept` (ready: green, good
news; also a running task whose pull request was merged), `newer` (its merged pull request lacks commits the branch holds: red), `closed` (a running or
ready task whose pull request was closed unmerged: red), `failed` (red), `idle` (running, but its worker has stopped for
`idle_after`: red), or `reply` (its agent waits for an answer: red; docket sees it when the
worker's status starts with "needs you:", the panel also from herdr).

**Tick**:
Recovery: it fails tasks whose agent has ended and starts queued tasks in free
slots.

**Autopilot**:
A repo's switch that wakes its captain on a schedule and on task events
(ready, done, failed), with a direction, the rules and the captain's own note.

**Wake**:
One delivery to the captain. It waits while the captain is busy.

**Merge**:
What happens to a ready task: ask (the person accepts), checks (it is accepted
once its pull request checks pass) or auto (it is accepted at once).
