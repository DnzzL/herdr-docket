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
The agent that turns a person's requests into tasks for one repo. It never
writes code.

**Worker**:
The agent working one task in its worktree. It reports with `status` and
`ready`.

**Reviewer**:
A read-only agent that reviews one round of a task's work with `finding`,
then ends with `verdict`.

**Finding**:
One problem a reviewer reports, at a level: blocker, major or minor.

**Round**:
One review. `rounds` is how many fix rounds a review may ask for, and
`must_fix` is the levels that send a task back.

**Proof**:
The worker's Markdown account of what changed and how it was checked. docket
keeps a copy outside the worktree.

**Needs you**:
A task waiting on the person: ready (accept it), failed, or its agent waiting
for a reply.

**Tick**:
Recovery: it fails tasks whose agent has ended and starts queued tasks in free
slots.
