# Transitions go to a capped event stream in the database

The captain learned a task changed by reading terminals. docket now appends one
row per state change to an `events` table (task, from, to, round, reason, per
repo), and `docket events [--follow]` prints it, so a Monitor can tail it. The
stream keeps each repo's last 500 events: it is for following, not a history.

**Rejected: only calling `notify.command`.** It reaches the person, not the
captain, it has no replay, and it needs a configured command. `notify` stays
for the person; the stream is for the captain.

**Rejected: a log file per repo.** Writers are many short-lived processes; the
database already serialises them in one transaction and holds the tasks.

**`running→idle` is a pseudo-transition:** `tick` records it when a running
task's worker has been idle for `idle_after`. It has no state of its own: the
task stays `running`.

**Status:** accepted
