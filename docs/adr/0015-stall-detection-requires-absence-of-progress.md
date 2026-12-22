# Stall detection requires absence of progress; child processes mean work

Worker and reviewer sessions stall for hours with no detection: an LLM call
returns tool calls that are never dispatched, a reviewer crashes silently, a
worker hangs on a locked resource. The existing `idle_after` only fires when
the agent reports itself idle — a stalled agent reports "working" while nothing
happens.

The watchdog flags a session when two conditions hold: no observable progress
for `watchdog.stall_after`, and no child process running in the worktree.

**Progress is any observable change, not wall-clock.** A signature of the
session's state — task state, agent state, git HEAD, git status, child process
count, task status — is computed each tick. Any change is progress and resets
the stall clock. Wall-clock alone (`idle_after`) misses stalls where the agent
claims to be working; progress-based detection catches them because nothing
changes.

**Child processes in the worktree mean work is happening.** A build, a test
suite, a dev server: processes whose working directory is the worktree. Their
presence suppresses the stall flag regardless of how long they run. This is
what separates a legitimately long verification from a stalled session — the
former has processes, the latter has none (the LLM returned, the tool calls
were never dispatched, nothing runs).

**Timeouts are wall-clock, flagged not killed.** `review.timeout` and
`worker.timeout` cap a session's total budget independently of progress. Past
the budget the task is flagged idle — surfaced to the person, never failed,
never killed. A long but progressing session trips the timeout; a stalled
session trips the stall detector first.

**The watchdog never accepts, merges, fails or marks done.** It flags
(`needs you: idle`) and optionally restarts a stalled review
(`watchdog.auto_restart`). Recovery is the person's call, or a fresh review
round — never an automatic accept.

## Considered options

- **Wall-clock only (extend `idle_after` to reviews).** Rejected: a stalled
  agent reports "working", so `idle_after` never fires. The 208-minute review
  stall happened exactly this way.
- **Kill the session on stall.** Rejected: a flagged session might be a slow
  LLM call or a long build with no visible output. Flagging surfaces the
  problem; killing destroys work. Recovery stays the person's call.
- **Detect stalls from the agent's self-reported state.** Rejected: the agent
  reports "working" during a stall — its self-report is the bug, not the
  signal. External observables (git, processes, status) don't lie.
- **Count child processes as progress in the signature.** Rejected: a long
  build keeps the same processes running for its duration; the signature
  wouldn't change and the build would be flagged. Child processes suppress the
  stall flag instead of feeding the signature.

## Consequences

- A single LLM call taking longer than `watchdog.stall_after` (default 15m)
  with no other activity is flagged. This is intentional: a 15-minute silent
  LLM call is abnormal and worth surfacing. The threshold is configurable.
- The panel shows "Worker idle" for a stalled review too (the `idle` need
  predates the watchdog and its label wasn't changed). Cosmetic; the red
  surface is correct.
- Tasks stored before the watchdog get their baseline on the first tick after
  upgrade; their session start is that tick, not their original start.
