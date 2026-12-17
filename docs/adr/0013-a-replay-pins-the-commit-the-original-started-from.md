# 0013: A replay pins the commit the original task started from, locally, and never merges

Status: accepted

## Context

To choose an agent or a model on evidence, the person needs the same work run
by different agents: the Open Factory Spec benchmarks pin tasks to exact
commit SHAs for this (warpdotdev/open-factory-spec, `docs/benchmarks.md`).
docket wants the thin version only: `docket replay <id>` re-runs a past
task's work from its starting point — no suites, no scorers, no
configurations matrix. The question is which commit "its starting point" is,
once the original's branch may be merged and deleted, and the base may have
moved on since.

## Decision

- `docket replay <id> [--agent A] [--model M] [--effort E] [--start manual] [--title T]`
  creates a new task with `BenchOf` (`bench_of` in the stored JSON) set to the
  original's id, the original's `Prompt`, title "replay: <original title>"
  unless `--title`, agent/model/effort from the flags else the config's worker
  defaults, start manual by default. The original task is never modified.
- The replay's base is a local pin branch `docket/replay/<id>-<n>`
  (`n` past the replays already recorded, bumped past any leftover branch of
  that name), created in the repo by `act.PinBranch` at the commit
  `act.ReplayStart` computes: the `git merge-base <branch> <base>` of the
  original's branch and its base while the branch still exists locally (base
  is the original's `Base`, or the repo's current branch when empty); else
  the original's recorded `BaseHead`; else the base tip now. So the pin is
  exactly where the original task's worktree was created, as long as its
  branch survives, and degrades to what the store last recorded when it
  doesn't.
- A replay never pushes and never merges: `act.Publish` skips it (pr is off
  for a replay whatever the repo's config, so the pin branch stays local),
  and `task.Accept` refuses it with a transition error (exit 2): "<id> is a
  replay of <bench_of>, it is never merged; cancel it when you are done
  comparing". `cancel` works as usual. Since the base is the pin, even a
  hypothetical merge could not touch the real base.
- `BenchOf` is a new field on the JSON-blob task, so there is no SQL
  migration: rows stored before it existed unmarshal to "", which reads as
  not a replay (the `Upgrade()` pattern). `docket replays <id> [--json]`
  lists the original and every task with `BenchOf == id`; `ls` marks a replay
  ("replay of <id>"); `show` prints `bench_of` and the agent/model/effort
  line. The panel already renders both badges from `ls --json`.

## Rejected

- Pinning at the original's branch tip or its first commit: the branch tip is
  the work being compared, not its starting point; the merge base is what
  the worktree was created from.
- Recording the start SHA on the original at start (`BaseHead`-like field
  set in `Prepare`): one more write on every task for a read that happens
  rarely, and it would still go stale when the base moves; merge-base is
  computed from live refs and needs no new field. `BaseHead` stays what it
  is (the base's commit at the last ready, for "moved since the review") and
  serves as the fallback.
- A worktree per replay at replay time: the pin is a branch, the task gets its
  own worktree from it when it starts, like any task.
- Letting accept merge a replay into its pin branch: a benchmark run must
  never move any branch a person might merge later; refusing accept (exit 2)
  is simpler and fails closed.
