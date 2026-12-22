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
One review. Review and fix loop until no finding at a `must_fix` level is
open; `rounds` caps the fix rounds. Past the cap the task is ready with its
findings, waits on the person, and is never merged on its own. A reviewer
cannot pass over an open `must_fix` finding.

**Proof**:
The worker's Markdown account of what changed and how it was checked. It opens
with "What you should now know": at most three bullets (a decision and the
alternative rejected, a domain term, a business rule) for the person to keep
in mind. docket keeps a copy outside the worktree.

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

**Automation**:
An inbound feed in the machine's config file only: a command whose stdout lists
work items (`<id><TAB><title>` per line), each new one a task of its repo marked
`source: automation:<name>/<id>`, manual by default. The `<name>` matches
`^[a-z0-9][a-z0-9_-]*$` and an `<id>` holds no `/` or TAB (both enforced at
config load / feed parsing), so that Source always names one item of one
automation. _Avoid_: integration, webhook, sync

**Replay**:
A task that re-runs a past task's work from its starting commit, to compare
agents and models on real past work: `docket replay <id>` pins a local branch
`docket/replay/<id>-<n>` at the commit the original started from (ADR 0013)
and adds the task on it, marked `bench_of: <id>`. A replay never pushes and
is never merged — `accept` refuses it, `cancel` ends it — and the original
task is never modified. `docket replays <id>` lists them side by side.
_Avoid_: benchmark, re-run, clone

**Tier**:
A display-only label on one model, like "premium" or "cheap, $15/MTok": from
`[agents.<name>.tiers]` when set by hand, else derived from the **Catalog**'s
output price per MTok when the agent has a `provider` (under $1 cheap, under $10
standard, else premium). `docket agents` and the panel print it next to the
model. It never picks a model — only a person does.
_Avoid_: price, cost class

**Catalog**:
The machine's cached copy of models.dev's `api.json` — `~/.local/share/docket/models.json`,
fetched at most once per 24h (`docket models --refresh` forces) through the
spawn choke point, offline: the cache of any age. `docket models` lists it; an
agent's `provider` (`[agents.<name>]`) selects its provider in it. Display
only: it never picks a model.
_Avoid_: model list, registry

**Model**:
What a task (`add --model`) or a role (`worker.model`) names for its agent,
passed only where the agent's command has `{model}`. An agent without
`{model}` — vibe, whose model is its own `~/.vibe` `active_model` — takes
none: supplying one is an error, never a silent drop, and per-model vibe
goes through one docket `[agents.<name>]` per vibe custom agent
(`~/.vibe/agents/<name>.toml`, `--agent <name>`). Same for **effort** with
`{effort}`. The refusal lives in `Config.Argv` itself — the one choke
point every caller goes through, spawn included — so even a task row stored
before the rule fails closed at launch; only inherited defaults are
dropped at the layer boundary, never a supplied value.
_Avoid_: LLM, weights

**Locale**:
Every subprocess docket spawns runs under `LC_ALL=C` (ADR 0012), whatever the
machine's locale: output docket matches on or parses (git/gh errors,
automation feeds) stays English. _Avoid_: translation, i18n

**Merge**:
What happens to a ready task: ask (the person accepts), checks (it is accepted
once its pull request checks pass) or auto (it is accepted at once).

**Watchdog**:
The liveness check in `tick` that flags a worker or reviewer session making no
progress. Progress is any observable change: a commit, a file edit, a status-update, an agent-state change, a child process started or finished in the
worktree. A **stall** is the absence of progress for `watchdog.stall_after`
with no child process running — a build or test suite in the worktree is never
a stall, and an inconclusive process scan (no /proc, no lsof) means maybe
children, never a stall. A **timeout** is wall-clock only: the session exceeded
`review.timeout` or `worker.timeout` — it fires even through progress and
latches until the session ends; a status update never resets the budget. Both
flag the task idle (`needs you: idle`, reviews included); neither accepts,
merges, fails or marks done. `watchdog.auto_restart` restarts a stalled review
only after a successful kill — the review runs again, nothing is accepted.
_Avoid_: heartbeat, health check, kill switch

**Gate**:
The pre-ready freshness check that runs when a worker says `ready`, before
the task enters review (ADR 0016). It verifies the worktree is clean, the
proof and shape name the current HEAD, the proof's referenced files exist,
and the branch diff holds no secrets; at accept it refuses when HEAD moved
after ready. Each check is a `docket settings` key under `[gate]`
(`gate.clean_tree`, `gate.head_tested`, `gate.proof_synced`,
`gate.refs_exist`, `gate.no_secrets`, `gate.no_amend`); `gate.on` is the
master switch. Every check defaults to on; a repo can tune or disable each.
The gate fails closed — it names the failed check and blocks the transition,
never auto-fixes or auto-commits. Git-dependent checks are skipped outside a
git repo; inside one, a git error, an unset base, or a base that is the
task's own branch fails the check, never skips it — `no_secrets` scans
merge-base..HEAD and needs the task's base branch to do it.
_Avoid_: lint, CI, pre-commit hook

**Notify**:
The one-line message docket sends the person through `notify.command` (a
shell command run with `$DOCKET_TITLE` and `$DOCKET_MSG` in its environment,
never in the command text). It fires when something needs the person: a task
becoming ready (`notify.ready`, on by default, its headline shaped by
`notify.ready_format` with `{id}`, `{title}` and `{repo}` replaced; with
`merge = auto` the transition auto-accepts instead and only an auto-merge
failure notifies; with open must-fix findings past the round cap the
must-fix message fires instead of the ready headline), a task failed, a
worker idle, a watchdog decision (including a skipped restart), a pull
request merged, newer or closed, an automation command failed. The person
can also fire one by hand with `docket notify "<one line>"`. A notify
failure is reported on stderr, never fatal; it never accepts, merges or
moves a task. _Avoid_: alert, push, webhook
