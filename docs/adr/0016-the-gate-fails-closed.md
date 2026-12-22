# The gate fails closed before review

Review rounds were spent on proof that did not match the work: GO-20's proof
described an earlier HEAD, LPB-1's proof scripts did not reproduce, B2-1
reached ready with 42 bytes uncommitted and its worker tried to commit,
accept and push itself. A review round costs a reviewer session; a blocked
ready costs the worker one fix cycle.

The **Gate** is a set of freshness checks that run when a worker says
`docket ready`, before the task enters review, and one more at accept. It
lives in its own package, `internal/gate`, between `config` and `cli`: it
decides nothing about state, it returns named failures, and the caller
blocks the transition. Six checks: clean worktree, proof names HEAD, proof
and shape synced to HEAD, referenced files exist, no secrets in the branch
diff or the uncommitted changes, HEAD unchanged since ready.

**The gate fails closed.** A failed check blocks the transition with a
message naming the check and what to fix. It never auto-fixes, never
auto-commits, and never silently passes: inside a git repo, an unreadable git
state, an unset base, or a base that resolves to the task's own branch fails
`no_secrets` instead of skipping the scan. Only a worktree outside git skips
the git checks — there is no HEAD to compare.

**Every check defaults on, and a repo tunes them.** `docket settings` keys
under `[gate]` (`gate.on` master switch, one key per check) let a repo
disable what does not apply to it.

## Considered options

- **Advisory only: flag loudly, let ready proceed.** Rejected: the review
  round is still spent, and the flag arrives after the waste. Blocking costs
  the worker a fix cycle; the reviewer never sees stale proof.
- **Opt-in checks (default off).** Rejected: the repos that need the gate
  most never enable it, and the observed incidents happened on default
  settings (review finding F2).
- **Scan only the uncommitted diff for secrets.** Rejected: with a clean
  worktree that diff is empty, so committed secrets always passed (finding
  F1). The branch diff merge-base..HEAD is what review will read.
- **mtime-based proof freshness.** Rejected: `touch proof.md` passes without
  new content (finding F4). Proof and shape must name the HEAD commit.
- **Guess the base branch when none is recorded.** Rejected: the repo's
  checked-out branch can be the task branch itself, or "HEAD" on a detached
  checkout, silently voiding the scan (finding F7). An unset, unresolvable,
  or own-branch base fails the check with a message naming the remedy.
- **Auto-fix: commit the dirt, rewrite the proof.** Rejected: the gate never
  writes to the worktree; the worker fixes and says ready again.

## Consequences

- `ready` blocks with one line per failed check; the worker fixes and says
  ready again. `accept` refuses when HEAD moved since ready.
- `no_secrets` needs the task's base branch: `add --base` records it, and
  `act.Prepare` records the repo's checked-out branch when the flag was not
  given. A task whose base is unset, unresolvable, or its own branch cannot
  say ready while `gate.no_secrets` is on — the message says so.
- Existing repos without a `[gate]` section inherit all-on from the
  defaults; a repo that needs different behavior sets its keys once.
- The gate runs on git state, file existence and head comparison only: fast
  and deterministic, no network, no builds.
