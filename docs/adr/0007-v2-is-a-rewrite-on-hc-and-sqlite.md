# v2 is a rewrite on herdr-core and SQLite, not a shepherdr fork

docket v2 drops the queue backends (Backlog.md, Basecamp) and the herdr TUI
plugin. It drives agents through herdr-core (`hc`) templates only, keeps task
state in one SQLite database per machine, and moves a task through its states
only when a `docket` command runs: no daemon. The review loop, proof and
accept flow follow shepherdr's design. None of its code is reused.

**Status:** accepted

## Considered options

- **Fork shepherdr and prune it.** Rejected. It has about 160k lines, and each
  feature is built three times (GPUI mod, web plugin, service). Agent support
  is hardcoded per harness (launch argv, hooks, transcript parsing), so Pi was
  lost in 3.x. It had 37 open issues in two days, most in the review loop.
- **Extend docket v1 in place.** Rejected. Its backend port, Basecamp and
  multi-queue code serve a model we are dropping, and it targets the herdr TUI
  rather than herdr-app and `hc`.
- **JSON file per repo for state.** Rejected. Workers and reviewers call the
  CLI at the same time, and concurrent writes to one JSON file corrupt it.
- **DuckDB for state.** Rejected. It allows only one read-write process at a
  time, but the CLI runs as many short-lived processes.
- **Backlog.md for state.** Rejected. Markdown files give no transactions
  across concurrent CLI calls.

## Consequences

- A harness is supported once an `hc` template exists for it. docket never
  reads agent transcripts. Agents report only through `docket status`,
  `ready`, `finding` and `verdict`.
- Each machine has its own database and nothing syncs between them. The
  herdr-app mod merges the machines' task lists with `exec(…, {on})`.
- Recovering from dead or stuck agents depends on `docket tick` running on a
  schedule (a herdr-automations entry).
- v1 users lose Backlog.md and Basecamp queues. v1 stays installable from its
  last tag.
