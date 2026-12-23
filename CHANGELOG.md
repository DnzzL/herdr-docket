# Changelog

What changed for someone using the plugin. Dates are release dates.

## v2.0.0 — 2026-12-23

- **Model catalog (models.dev)**: `docket models [--provider P | --agent A] [--json] [--refresh]` lists a cached copy of [models.dev](https://models.dev)'s `api.json` — per provider, each model's id, name, context window, input/output price per MTok and reasoning options; with `--agent A`, the models in its `models` list are marked `*`. The cache is `~/.local/share/docket/models.json` (24h TTL, fetched once through the same LC_ALL=C spawn path as every subprocess, 30s timeout); offline it falls back to the cache of any age, or says "no cache yet" and fails when there is none, and `--refresh` exits non-zero when its fetch fails. A new optional `[agents.<name>] provider` key (models.dev provider id; defaults claude=anthropic, codex=openai, vibe=mistral) selects the agent's provider; agents without one are skipped. From the cached prices, `docket agents` derives each model's **tier** — output under $1/MTok `cheap`, under $10 `standard`, else `premium`, shown as `opus (premium, $25/MTok)` — and the panel shows it too; a hand-set `[agents.*.tiers]` still wins. Display only: nothing picks a model automatically, and `--json` only adds fields (`provider`, derived `tiers`).
- `docket agents [--repo DIR] [--json]` also shows each model's **tier** — an optional display-only label from `[agents.<name>.tiers]` (at most 24 chars, no newline; machine file only, never a `docket settings` key) — and this repo's **role defaults** (worker / review / captain, as agent·model·effort with the `worker.agent`-style keys that change them); `--json` keeps the old fields, adds `tiers`, and gains a `roles` object. `docket show <id>` prints `agent: A  model: M  effort: E` when the task has them. The panel's model dropdown shows the tier.
- `docket replay <id>` re-runs a past task from its starting commit (a local pin branch `docket/replay/<id>-<n>`, ADR 0013) so you can compare agents and models on real past work; it never pushes and `accept` refuses it. `docket replays <id>` lists the original and its replays: agent·model·effort, state, round, open findings.
- `docket captain --fresh` and the panel's Fresh button replace a captain whose chat grew too long: same brief and autopilot, an empty chat.
- `accept` stops what still runs in a task's worktree (a dev server recreated its folders) and removes the folder when no file is left; a file keeps it, reported.
- The panel shows a task's Shape open, above its proof. Settings say "Before the work" and "Before it says ready", and Fix rounds is a cap.
- Review loops until no `must_fix` finding is open, at most `review.rounds` fix rounds (default 5, was 1). A task left with open `must_fix` findings is never merged by `merge = "auto"` or `"checks"`: you are told it needs you. A reviewer's `verdict pass` over such a finding is refused.
- A proof opens with "What you should now know" (decision and rejected alternative, domain term, business rule). Workers read and update `CONTEXT.md` and `docs/adr/` when the repo has them; reviewers flag a drifting term or a decision without an ADR; a decision in a reject gets recorded.
- The panel shows a remote task's proof images (e.g. on devbox), not a line of text.
- A space owns its captain and its autopilot (ADR 0009): `docket captain|autopilot --space ID`, state keyed by (repo, space), adoption of the repo's live captain with its autopilot setting, `DOCKET_SPACE` for a captain's `note`. `docket captains [--json]` lists them by repo and space. `--repo` expands `~`.
- The panel is rebuilt around the focused space: its project (repo of its first terminal), a Captain button (Focus / Start / Retry with the reason), an Autopilot switch with its interval and direction, tasks grouped by what needs you, Settings "Applies to" Everywhere or this space. The list of repos' captains and the folder picker are gone.
- The panel's "After checks" also turns on `pr`, which it needs.
- `docket events --only STATE[,STATE]` prints only transitions into those states.
- `docket send` refuses a task that is ready or done; for ready, use `docket reject`.
- `make install` replaces the binary without overwriting it (macOS kills an overwritten one).
- `docket add --base BRANCH`: the task starts from, rebases on and is accepted
  into that branch. The captain proposes `--after` and a shared feature branch
  when tasks touch the same code or have an order.
- One captain per space: a second space on the same repo gets its own captain
  instead of the first space's. An existing captain goes to the first space
  that opens one.

- `accept.check`: a per-repo command run on a clean checkout of the rebased
  tip before accept merges, limited by `accept.check_timeout` (10m). A failure
  blocks the merge and goes back to the worker.
- **A rewrite.** docket now hands coding tasks to agents in their own git
  worktrees, has a second agent review them, and waits for you to accept the
  proof. Accepting merges the work. The Backlog.md and Basecamp queues, the
  herdr TUI plugin and the daemon are gone. v0.4.0 is the last version with
  them.
- A Tasks panel for herdr-app (`mod/docket`), with the proof rendered as Markdown.
- Any agent CLI through `[agents.<name>]` in `~/.config/docket/config.toml`.
- `docket --on <machine>` runs a command on another herdr machine.
- Autopilot: `docket autopilot on` wakes the repo's captain (`docket captain`)
  on a schedule and when a task becomes ready, done or failed.
- `merge = "ask" | "checks" | "auto"` and `pr = true` for a GitHub pull request
  per task.
- A `docket` layout with Files, Changes, Tasks, Proofs and Automations tabs.
- Settings from the panel (⚙) or `docket settings`: everywhere, or overridden
  per repo. Choosing an agent without a model uses that agent's own default.
- A task's Changes in the panel, everything or since the last review, and a
  link to its pull request. Ready tasks are a green group of their own; red
  is only for failed or waiting tasks.
- A change's shape (`.docket/shape.md`), drawn by the worker and checked by
  the reviewer, folded in the task's view.
- Accept heals what it can: it rebases on a base that moved on, sends
  conflicts back to the worker, and merges into a base that isn't checked out.
  It names your uncommitted files when they are in the way.
- `docket send <id> "<message>"` types into a task's worker terminal
  (`--reviewer`: its reviewer's), and errors if that terminal has finished.
- `docket add --after <id>[,<id>]`: the task starts once those are accepted.
- `docket ready` confirms the new state and round. `docket ls` names the repo,
  and says so when run outside one.
- `review.rules`: what every reviewer checks besides the task, in Settings.
- Restarting a failed task talks to its worker when it still runs, instead of
  failing on "name taken". Errors no longer quote a worker's whole brief.
- Workers screenshot visible changes before and after, never on production.
- Without a config file, worktrees now go to `~/.herdr/worktrees`, not a
  folder named `~` inside the repo.
- `docket cancel` removes the task's worktree, and its branch when nothing on
  it is unmerged.
- The Captain button opens the captain as the space's first tab.
- Mistral Vibe as an agent, a reasoning effort per role and per task, and
  agent and model lists in the panel.
- `[task] setup` and `finish` steps for every worker. Pull request text comes
  from the `pr` skill, and branches no longer mention docket.
- Liveness watchdog and review/worker timeouts (HD-12): a worker or reviewer
  that stops making progress is detected and surfaced instead of hanging
  silently.
- Pre-ready freshness gate (HD-13): a task cannot be marked ready unless its
  worktree is clean and its proof/shape are synced to HEAD. The gate scans the
  branch diff for secrets, fails closed on git errors, and records the decision
  in ADR 0016.
- Notify the person when a task is ready for acceptance (HD-14): a one-line
  notification fires through `notify.command` on every ready transition,
  configurable via `notify.ready` (on/off) and `notify.ready_format`
  (default `{id} ready to accept: {title} ({repo})`).
- Cross-platform default `notify.command` (HD-15): the built-in default is
  picked by OS at startup — osascript on darwin (byte-identical to before),
  notify-send with gdbus fallback on linux, no-op elsewhere. An explicit
  `[notify] command` in config still wins.
- Pi default models: mistral-5-flash and nano added to the pi agent's default
  model list.

## v0.4.0 — 2026-11-25

- **The plugin is `herdr-docket`, where it was `herdr-fleet`.** The id moves
  with it — `dnzzl.herdr-docket` — so the config dir, the state dir, and every
  command (`herdr-docket ...`) follow. Re-link or reinstall, and point any
  existing fleet setup at the new id.
- `herdr-docket install-skill` writes the bundled agent skill into a runtime's
  own skill location, so an agent learns the queue verbs — `note`,
  `done`/`fail`/`block`, `assign`, `create` — instead of you copying the file by
  hand.
- Reading `herdr`'s error envelope from the stream it actually writes: a failing
  `herdr` call used to surface as a parse error instead of the real message.

## v0.3.0 — 2026-09-13

- **Roles: a method two agents share.** `role: dev` in an agent's frontmatter
  names `roles/dev.md`, and a run is assembled from three layers, widest first —
  the fleet brief, the role, the persona. Two devs on two projects share one
  method instead of drifting apart. A `role:` naming a file that does not exist
  is an error, not silence: the agent does not load, and `agent list` says why.
- The prompt now states the queue's own status words for the task's project, so
  an agent that writes a board status by hand uses a word its own CLI accepts.
- Running an agent on `pi`, `opencode`, or another runtime is documented, with
  the model-id spelling each runtime expects.

## v0.2.0 — 2026-09-13

- **Budgets.** `runs_per_day` and `minutes_per_day` cap an agent over a rolling
  24 hours. A spent agent is like a busy one — its tasks stay open, nothing is
  written on them, and the rest of the queue keeps moving. Unset means
  unbounded. `agent list` shows the spend for any agent that has a budget.
- **A shared brief.** `FLEET.md` in the fleet dir, when present, is prepended to
  every persona — what is true of the whole fleet lives in one file instead of
  being repeated in each `AGENT.md`.
- **Several queues behind one port.** A `sources:` block names one queue per
  project, addressed by a prefixed id (`myapp/TASK-12`). Each project's queue has
  its own intake and its own default agent, and a source can work a project's own
  backlog rather than a central one.
- **`task assign <agent>`.** A run can hand its task to another agent instead of
  closing it: the task keeps its whole history in one place, and the fleet routes
  it on the next tick. A task re-routed after a clean run is read as handed on,
  not abandoned.

## v0.1.0 — 2026-09-12

The first release.

- A shared task queue worked by Herdr agents: a Backlog.md project as the queue,
  `AGENT.md` personas as the workers, and a daemon that routes every open task to
  the agent it names — agents in parallel, one run per checkout, in workspaces
  you can watch, join, or close. A `Done` run cleans up its own workspace.
- **Backends behind one port.** Backlog.md and Basecamp both satisfy
  `work.Source`; a conformance suite judges any new backend by behaviour, and
  nothing above the port knows which backend answered.
- **The fleet's words are its own.** Phase and verdict are the fleet's
  vocabulary, translated by each adapter; a priority is the backend's rank.
- The board — live search, an agents view, and `r` to run a task now.
