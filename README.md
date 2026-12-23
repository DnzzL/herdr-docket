# herdr-docket

**Hand coding tasks to agents in [Herdr](https://herdr.dev). They are reviewed and proven before you accept.**

Each task gets its own git worktree and its own agent (Claude Code, pi, Codex,
or any CLI you configure). A second agent reviews the work. You read a proof
in Markdown and its diff, then press Accept, which merges it. A Tasks panel in
herdr-app shows everything, and any conversation is one click away.

A task's Changes list each file against the base branch, folded, with
lockfiles marked generated. After a fix round, "Since last review" shows only
what the worker changed since the previous ready. When a change spans several files, the
worker also draws its shape (`.docket/shape.md`: a call, component or file
tree, as a diff), shown open above the proof; the reviewer checks it against
the diff.

A proof opens with "What you should now know": at most three bullets, the
decision taken and the alternative rejected, a new domain term, a business
rule touched. When the repo has `CONTEXT.md` or `docs/adr/`, the worker reads
them and records new terms and decisions there, and the reviewer flags a term
that drifts or a decision without an ADR. A decision you give in a reject is
recorded the same way.

```text
todo ──start──▶ queued ──free slot──▶ running ──ready──▶ review ──pass──▶ ready ──accept──▶ done
 (idea)                                  ▲                 │ fail                  │ reject
                                         └─────────────────┴───────────────────────┘
running/review ──agent ended (tick)──▶ failed ──start──▶ queued        any ──cancel──▶ cancelled
```

[![License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/go-1.26-00ADD8.svg)](https://go.dev)

## How it works

- **One CLI, `docket`.** You, the captain, workers, reviewers and the panel all
  use it. Each command changes a task in one SQLite transaction, then acts:
  it creates the worktree, starts or messages an agent, merges, or notifies.
  Nothing runs in the background.
- **Agents through herdr-core.** Agents run in `hc` terminals that are hidden
  until you open them. An agent reports only by calling `docket`, so docket
  never reads a transcript and any harness works.
- **One database per machine** (`~/.local/share/docket/tasks.db`). A task
  lives on the machine that has its repo. `docket --on devbox …` runs a
  command there.

## Install

```bash
go install github.com/DnzzL/herdr-docket/cmd/docket@latest   # or, from a clone: make install   (PREFIX=… to move it)
for m in docket docket-artifacts docket-graph docket-tabs; do ln -s "$PWD/mod/$m" ~/.config/herdr-app/mods/$m; done
ln -s "$PWD/layouts/docket.json" ~/.config/herdr-app/layouts/docket.json
herdr-app do layout.switch '{"name":"docket"}'   # Tasks · Proofs · Changes · Files · Graph · Automations on the right
```

The `docket` layout is herdr's `main` with a right-hand panel and six tabs, in
the order you accept a task: **Tasks** (the queue, with a small badge per task
when it has the metadata: `auto:<name>` for an automation's inbound task,
`replay of <id>` for one re-run from another, the `agent·model` that worked
it), **Proofs** (the evidence you read before accepting), **Changes** (the diff),
**Files** (the file tree), **Graph** and **Automations**. Proofs lists every
task's proof, newest first. Graph draws the `--after` links as one left-to-right chain
per repo, coloured by state; it shows chains with an unfinished task (a toggle
shows all), and a click opens the task's conversation. Automations is the `automations` mod from
herdr-automations, for prompts on a cron; its tab stays empty without it. Instead of the layout, you can open `docket`, `docket-artifacts` and `docket-graph`
from the command palette.

Each machine that runs tasks needs `docket` on its PATH, `hc` and `git`.

**Claude Code** asks whether to trust each new folder. Trust the worktrees
folder (`~/.herdr/worktrees`) once, and workers start without stopping on that
question.

## Use it

```bash
docket add "Cache the portal lists" --prompt "5 min TTL, with a test" --start auto
docket add "Use it in the portal" --start auto --after FP-12,FP-13   # starts once both are done
docket add "Portal API" --base feat/portal   # branch from, rebase on and accept into feat/portal (must exist)
docket add "Big refactor" --agent vibe-opus    # any [agents.<name>]; --model/--effort only for agents
                                # whose command has {model}/{effort} — others refuse them loudly
                                # (vibe's model is its own active_model; per-model vibe: one
                                # [agents.vibe-<name>] per ~/.vibe/agents/<name>.toml, see Config)
docket ls                       # this repo's tasks, under a "repo DIR" line (--all: every repo)
                                # outside git, with no tasks there: "no repo here: use --repo DIR or --all"
                                # "[needs you: accept|closed|newer|failed|idle|reply]" ends a line that waits on you
                                # an automation's task also shows "[source: automation:<name>/<id>]"
docket show FP-12               # state, status, findings, proof; "agent: A  model: M  effort: E" when the task
                                # has them (a "source:" line when it came from an automation)
docket automations              # the [automations] feeds of the config file, and the tasks each created (--repo DIR, --json)
docket accept FP-12             # merge into the base branch, remove the worktree
docket reject FP-12 "also handle the empty list"
docket start FP-13 --next       # a todo or failed task, ahead of the queue
docket send FP-12 "use the v2 endpoint"   # type into its worker's terminal (--reviewer: its reviewer's); refused on ready/done: use reject
docket cancel FP-14             # stops its agents, removes its worktree (kept if it has uncommitted changes)
docket replay FP-12 [--agent A] [--model M] [--effort E] [--start manual] [--title T]
                                # re-run FP-12 from its starting commit, on a local pin branch; never pushed, never merged
docket replays FP-12 [--json]   # FP-12 and its replays: agent·model·effort, state, round, open findings, created
docket agents [--repo DIR] [--json]
                                # the agents, their models (with their tier) and efforts, their provider,
                                # then this repo's role defaults and the setting keys that change them:
                                #   claude   models: opus (premium, $25/MTok), sonnet, haiku, fable  effort: yes  provider: anthropic
                                #   vibe     models:   effort: no  provider: mistral
                                #   roles for /home/thomas/Projects/portal:
                                #     worker   claude·sonnet·medium  (worker.agent, worker.model, worker.effort)
                                #     review   claude·opus·high     (review.agent, review.model, review.effort)
                                #     captain  claude·sonnet·low    (captain.agent, captain.model, captain.effort)
docket models [--provider P | --agent A] [--json] [--refresh]
                                # the cached models.dev catalog (see "Model catalog" below): per provider,
                                # each model's id, name, context window, input/output price per MTok and
                                # reasoning options; with --agent A, the models in its `models` list are
                                # marked with *
```

A task added with `--after` is not started (`auto` and `next` included) until
every task it lists is accepted. `ls` and `show` say `waiting on FP-12`. If a
dependency is cancelled or sent back, the task keeps waiting, and `cancel` and
`reject` name the tasks left waiting. To leave a wait on a cancelled task,
cancel the waiting one and add it again without `--after`. A cancelled task
can't be a new dependency. Dependencies are tasks of the same repo.

`--base BRANCH` makes a task start from a local branch other than the one
checked out, and `accept` (and its rebase) merge into it. Use it with `--after`
to stack tasks on a shared feature branch; merging that branch is up to you.
With `pr = true`, docket pushes the base to origin if it isn't there yet. Without
`pr`, accept can't move a base that is checked out in another worktree: it
says so, and you switch that worktree away first.
The captain proposes both up front when 2+ tasks touch the same code or an
order is imposed, and asks you before it stacks.

Or ask the captain. A herdr **space** owns its captain and its autopilot
([ADR 0009](docs/adr/0009-a-space-owns-its-captain-and-autopilot.md)); tasks
belong to the repo, so two spaces on one repo share them. The panel's head shows
the space's project (the repo of its first terminal, the place herdr names the
space after, so the sidebar and docket agree), a **Captain** button (Focus when
one runs, Start otherwise, Retry with the reason on screen when it cannot start),
a **Fresh** button when one runs (a new captain replaces it: same brief and
autopilot, an empty chat; `docket captain --fresh`)
and an **Autopilot** switch with one line saying what it does; "edit" opens the
interval and the direction. A space with no captain adopts the live captain of
its repo that no other space holds, autopilot setting included (the repo-level
one goes off, so nothing wakes twice). `docket captain --repo DIR --space ID`
starts or finds it and prints its terminal; `docket autopilot --space ID`
addresses its autopilot; `docket captains [--json]` lists every captain by repo
and space. Without `--space` you get the repo-level one, as before. The captain turns what you ask
for into tasks and never writes code itself.

The project is where you are; the space's folder is only a default. `docket
captain` and `docket autopilot` take `--hint DIR` (the cwd of each terminal of
the space) and `--focus DIR` (the focused tab's), which the panel passes. Each
cwd maps to its repo root (a worktree → its main repo), `~` dropped; a folder
outside git counts as a root itself. In order: the focused tab's root; else the
space's terminals, one root wins and several are refused, listed ("focus the tab
of the one you want"); else the space folder if it is not `~`; else "cd into the
project in a tab of this space, then retry". Nothing starts and no state is
written on an error. A captain never runs in `~`. A wake uses the repo its pilot
is keyed to.

What workers and reviewers call (docket sets `DOCKET_TASK` and `DOCKET_ROLE`
for them):

```bash
docket status "writing the tests"            # worker: shown in the panel
docket ready --proof .docket/proof.md        # worker: done; prints "FP-12 registered: review, round 1"
docket finding major "cache never expires"   # reviewer: blocker | major | minor
docket resolve F1 fixed "cache.go:12 sets a TTL"  # reviewer: an earlier round's finding
docket verdict fail                          # reviewer: ends the review
```

Each finding has an id (`F1`) and a state: open, fixed or wontfix. A later
round's reviewer is given the open findings and must mark each with `resolve`
and its evidence before `verdict` is accepted. `docket show` lists the open
findings; `--all` lists every one. A failing review sends the task back to its
worker only when that round found an open `must_fix` finding and a fix round is
left. docket then types the round's findings into the worker's terminal itself
(the same way `reject` sends your feedback), starting a new worker in the same
worktree if the old one ended. That is the only path: the task is `running`
again, with no human step. Otherwise the task goes to you with its findings.

A task's `status` always describes its current state: each move rewrites it
(`in review, round 1`, `fixing review round 1`, `sent back: …`), and only the
worker's `docket status` replaces it while the task runs. Exit codes: `2` means the command doesn't apply to the task's
state, `64` means bad usage.

## Events

Every state change is one line in the repo's event stream, which the captain
can tail with a Monitor:

```bash
docket events [--repo DIR]             # every transition so far
docket events [--repo DIR] --follow    # only the ones to come, until stopped
docket events --follow --only ready,failed,idle,done,pr-merged,pr-closed,pr-newer   # just those targets (a Monitor stays quiet on running/review)
# 2026-11-30T10:02:11Z FP-3 review→running r1 2 must-fix findings sent to the worker
```

A line is: time, task, `from→to`, review round, reason. `to` is a state, or
`idle` when a running task's worker has stopped, `pr-merged`, `pr-newer` or
`pr-closed` when its pull request was settled elsewhere (see below), or
`automation` when an [automations] command failed (no task: the reason names
the automation and the error).

## Keep it moving: `tick`

`docket tick` runs every minute in docket's own terminal, `docket`. docket
starts it the first time it starts an agent, and herdr-core keeps it running.
Agents are its children: herdr-app only gives a pane (Open conversation, the
Captain tab) to a terminal that has a parent. Each run, `tick`:

- fails tasks whose agent has ended, and starts queued tasks in free slots;
- runs each configured `[automations.<name>]` whose repo is on this machine:
  its command lists work items and each new one becomes a task of its repo,
  manual by default (see Automations below);
- flags a running task whose worker has been idle (`hc` says idle or done) for
  `idle_after`: `ls` and `show` say "needs you: idle", an event and a
  notification go out, and the captain's autopilot is woken. The worker
  speaking or working again clears it;
- a worker stuck on a decision sets its status to "needs you: <question and
  options>": `ls` and `show` say "needs you: reply" until its next status;
- flags a running or ready task whose pull request (read with `gh`) was merged
  or closed by someone else: "needs you: accept" or "needs you: closed", and
  an event `pr-merged` or `pr-closed`; a merged one whose branch holds more
  says `newer` and `accept` refuses, deleting nothing. It never accepts or cancels; a repo
  `gh` can't read is skipped;
- merges ready tasks whose pull request checks passed, when `merge = "checks"`,
  and sends back those whose checks failed;
- wakes the captain of each repo whose autopilot is on.

When herdr-core can't be asked, `tick` reports an error and changes nothing.

## Accept

Accepting brings the base branch to the task's work and removes its worktree.
If the base moved on, docket replays the work on it first (a rebase); if that
conflicts, the task goes back to its worker to rebase and resolve. A base that
isn't checked out moves without touching your checkout. Uncommitted changes in
your checkout are never touched: when the merge would overwrite some, accept
names them and stops. If review is on and the base moved since the reviewer's
last round, accept says so.

To re-check the merged result, give the repo a command: `docket settings set
accept.check "go test ./..." --repo DIR` (none by default). It runs on a clean
checkout of the rebased, committed tip, before the merge: uncommitted and
untracked files in the worktree are not there (so neither are `node_modules`
or `.env`: have the command install what it needs). A non-zero exit, or more
than `accept.check_timeout` (default `10m`), blocks the accept, prints the
end of the output and sends it to the worker like a rejection. The timeout
kills the command's whole process group. If the base (another accept) or the
branch moved while the check ran, accept replays the rebase and the check once
more, then stops with a message to accept again.

## Merge: ask, checks or auto

`merge` in the config decides what happens when a task is ready:

- `ask` (the default): you accept it.
- `auto`: docket accepts it at once. If the merge fails, the task stays ready
  and you are notified.
- `checks`: needs `pr = true`. docket accepts the task once its pull request
  checks pass, and sends it back to its worker when they fail.

With `pr = true`, docket pushes the task's branch and opens its pull request
the first time the task is ready, and pushes again each time after that. The
worker writes the pull request's text in `.docket/pr.md`: a Conventional
Commit title, then a body that follows the `pr` skill. Accepting the task
squash-merges the pull request on GitHub. Branches are named like
`fp-12-cache-portal-lists`, and nothing in a branch or pull request mentions
docket.

## Comparing agents and models with replay

```bash
docket replay FP-12 --agent codex --model o3 --effort high   # another agent on the same work
docket replays FP-12                                         # the evidence: one line per run
```

`docket replay <id>` re-runs a past task from its starting point, so you can
compare agents and models on real past work (inspired by the Open Factory
Spec benchmarks, but deliberately thin: no suites, no scorers, no
configurations matrix). It pins a local branch `docket/replay/<id>-<n>` at
the commit the original started from — the merge base of its branch and its
base while the branch still exists, else its recorded base head, else the
base tip now ([ADR 0013](docs/adr/0013-a-replay-pins-the-commit-the-original-started-from.md)) —
and adds a task on that pin: `bench_of` set to the original, the original's
prompt, a "replay: …" title, and the agent/model/effort from the flags else
the config's worker defaults. `--start` is manual by default. The original
task is never modified.

A replay never pushes (pr is off for it, whatever the repo's config) and is
never merged: `docket accept` on one exits 2 — "<id> is a replay of
<bench_of>, it is never merged; cancel it when you are done comparing" — and
the pin branch stays local. `docket cancel` works as usual. `docket replays
<id>` lists the original and every replay of it, one per line: id,
agent·model·effort, state, round, open-findings count, created. `ls` marks a
replay ("replay of FP-12"), and `show` prints its `bench_of` and its
agent/model/effort line.

## Model catalog (models.dev)

Choosing a model can be evidence-based instead of a hand-maintained list:
[models.dev](https://models.dev) publishes one catalog (`api.json`, 330+
providers) with each model's context window, input/output price per MTok and
reasoning options. docket caches it once and reads the cache — it never needs
the network at runtime:

```bash
docket models --refresh                # fetch https://models.dev/api.json into the cache, once
docket models                         # the providers of your configured agents, their models
docket models --provider mistral      # one provider
docket models --agent vibe            # vibe's provider; models in [agents.vibe] models are marked *
docket models --agent vibe --json     # the same as data
```

- **Cache**: `$XDG_DATA_HOME/docket/models.json` (`~/.local/share/docket/models.json`
  by default), next to `tasks.db`, holding `fetched_at`, the source URL and the
  api.json. A cache younger than **24h** is read as is; older (or missing), a
  read fetches once — `curl` through the same spawn choke point as every
  subprocess (LC_ALL=C), with a 30s timeout — and saves it. `DOCKET_MODELS_URL`
  overrides the source URL.
- **Offline**: a failed fetch falls back to the cache of any age (a note on
  stderr, exit 0); with no cache at all the command says "no cache yet" and
  exits non-zero. `--refresh` always fetches and exits non-zero when the
  fetch fails (it still lists the cache, when there is one).
- **`provider` per agent**: `[agents.<name>] provider = "mistral"` (a models.dev
  provider id) makes `docket models --agent <name>` list that provider and
  `docket agents` label the agent's models from its prices. Agents without a
  provider are skipped. The defaults set it where the vendor is fixed:
  `claude` → `anthropic`, `codex` → `openai`, `vibe` → `mistral`; `pi` is
  multi-provider, set it yourself. The key is machine-file only, like
  `[agents.*]` itself.
- **Tiers from price**: `docket agents` (and the panel, through `--json`)
  labels each of the agent's models with a tier derived from the catalog's
  **output price per MTok**: under **$1** → `cheap`, under **$10** → `standard`,
  else `premium`, shown with its price, like `opus (premium, $25/MTok)`. A
  hand-set `[agents.<name>.tiers]` entry still wins. An agent model entry
  matches a catalog id exactly, or as a dash-separated segment of it ("opus"
  matches "claude-opus-5-5"); when several match, the lexicographically
  greatest id wins, so "-latest" and the newest version beat older ones.
- **Display only**: a tier (hand-set or derived) never picks a model — only a
  person does. `docket agents` reads the cache but never fetches; without a
  cache its output is unchanged.

## Autopilot

```bash
docket autopilot on --every 60m --direction "Ship the login fixes, then stop"
docket autopilot                 # on/off, direction, last wake, the captain's note
docket autopilot off
```

The panel has the same switch and direction under "This space". While
autopilot is on, docket wakes the repo's captain when its schedule comes due
and whenever a task becomes ready, done or failed. A captain that is busy gets
the wake once it is idle, and one that has ended is started again. Each wake
gives the captain:

- the direction;
- the state of the queue and what waits on you;
- its own last note (`docket autopilot note "…"`);
- the rules, from `[autopilot] rules` in the config.

By default, the captain decides on its own and never asks you during a wake.
On each wake it:

1. unblocks workers;
2. reviews ready work and sends defective work back;
3. starts queued tasks;
4. adds at most 2 tasks worth doing, and none while 3 wait on you;
5. notes its progress.

For anything that needs your authority (money, deploys, pushes to main,
messages to others, deleting data, secrets), it does not act. It runs
`docket notify "…"` and carries on with other work.

When the direction names a stopping goal, the captain turns autopilot off once
the goal is met. Ideas on a schedule work the same way: a direction like
"propose 3 ideas as tasks" adds tasks that wait for you to start them.

## Automations

An **automation** brings inbound work in, inspired by the Open Factory Spec
but local and safe. It lives in the machine's config file only —
`$DOCKET_CONFIG` / `~/.config/docket/config.toml` — never in `docket settings`
and never in a repo: `[automations.<name>]` names a `repo` and a `command`.

On every `tick`, each automation whose canonical repo exists on this machine
runs `command` through `sh -c` in that repo, capped at 60s (the whole process
group is killed on timeout). Its stdout lists work items, one `<id><TAB><title>`
per line; blank and malformed lines are skipped — a line is malformed when it
does not hold exactly one TAB, when the id or the title is empty, or when the
id contains `/` or TAB. The automation's `<name>` must match
`^[a-z0-9][a-z0-9_-]*$` (config load rejects anything else), so with no `/` in a
name or an id the Source `automation:<name>/<id>` holds exactly one `/` and can
never name two different items. Each item that no task of
that repo bears yet becomes a task through the same path `docket add` uses:
the item's title, the automation's `prompt` with `{id}` and `{title}`
replaced, `start`/`agent`/`model` as configured, and the review defaults of
the repo's settings. `ls` and `show` print its origin as
`source: automation:<name>/<id>`, and dedupe is by that Source, so a later tick
adds nothing again.

New tasks are `manual` by default: nothing runs without a person. `start =
"next"` or `"auto"` is an explicit opt-in per automation; there is no
auto-accept and no merge. A command that fails (non-zero exit or timeout)
records an event (`docket events --only automation`) and sends a notify, and
tick continues with the other automations. An automation whose repo is not
on this machine is skipped.

```bash
docket automations [--repo DIR] [--json]   # the feeds, and the tasks each created
```

## Settings

The panel's ⚙ button opens the settings for every repo. "Only <repo>" switches
to the repo of the space you're in: each setting there says whether it comes
from Everywhere or is set for this repo, with Reset. Each role block also shows
its agent's provider and a Models disclosure listing that provider's cached
models.dev catalog (context, prices, reasoning, price-derived tier; a click on
a model sets the role's model). `docket settings` does the same from a shell:

```bash
docket settings                              # what applies here, and where each value comes from
docket settings set review.rounds 2          # this repo (--repo DIR), or --everywhere
docket settings unset review.rounds
```

Values set this way are kept in docket's database and override the config
file. From weakest to strongest: default, file, everywhere, the file's
`[repos."…"]` table, then this repo. A value is checked like the file before it
is kept. Agent commands, providers and model tiers (`[agents.*]`,
`[agents.*.provider]`, `[agents.*.tiers]`) and `notify` stay in the file only.

## Config: `~/.config/docket/config.toml`

All keys are optional. These are the defaults (`notify.command` is picked by
OS — see its entry below):

```toml
max_running = 4                    # tasks at once, per repo
worktrees = "~/.herdr/worktrees"
idle_after = "10m"                 # an idle worker on a running task needs you after this
pr = false                         # a GitHub pull request per task
merge = "ask"                      # ask | checks (needs pr) | auto

[worker]                           # the right model for the job keeps costs down
agent = "claude"
model = "sonnet"                   # empty: the agent's own default. Setting an agent
                                   # without a model also means the agent's own default.
                                   # A model or effort the agent's command has no
                                   # {model}/{effort} for is rejected, not dropped
effort = "medium"                  # low | medium | high | xhigh | max, for agents with {effort}

[task]                             # added to every worker's brief
setup = ""                         # e.g. "devenv shell if present, else install packages; copy .env from the main folder"
finish = ""                        # e.g. "run just check"

[accept]
check = ""                         # e.g. "go test ./...": run on the rebased tip before accept merges
check_timeout = "10m"

[review]
on = true
rounds = 5                         # review and fix until no must_fix finding is open, at most this many fix rounds;
                                   # past it the task waits on you and is never merged on its own
must_fix = ["blocker", "major"]
agent = "claude"
model = "opus"
effort = "high"
rules = ""                         # what every reviewer checks too, e.g. "UI changes have before/after screenshots"

[captain]
agent = "claude"
model = "sonnet"
effort = "low"

[autopilot]
every = "60m"
# rules = """…"""                  # what the captain keeps to on every wake

# Any harness: its interactive command, the brief appended last. An empty
# {model} or {effort} drops its argument and the flag before it; a non-empty
# one on an agent without the placeholder is refused, never silently dropped:
#   docket add "x" --agent vibe --model foo
# fails with "agent vibe takes no model flag; its model is its own default
# (vibe: the active_model of its ~/.vibe config)". `models` are the panel's choices.
# `provider` is the models.dev provider id: `docket models --agent <name>` lists
# its catalog and `docket agents` derives the models' tiers from its prices
# (see "Model catalog"); without it the agent is skipped by the catalog.
[agents.claude]
command = ["claude", "--model", "{model}", "--effort", "{effort}"]
models = ["opus", "sonnet", "haiku", "fable"]
provider = "anthropic"             # optional, machine file only
[agents.claude.tiers]             # optional, display only: `docket agents` and the panel print
opus = "premium"                   # "opus (premium)". At most 24 chars, no newline — invalid values
haiku = "cheap"                    # are rejected at load. A hand-set tier wins over the price-derived
                                   # one; a tier never picks a model; only you do.
                                   # Machine file only, like [agents.*] itself.
[agents.pi]
command = ["pi", "--model", "{model}", "--thinking", "{effort}"]
# provider = "…"                  # pi is multi-provider: set the one you use
[agents.codex]
command = ["codex", "--no-daemon", "--model", "{model}", "-c", "model_reasoning_effort={effort}"]
provider = "openai"
[agents.vibe]                      # Mistral Vibe: its model is its own config's active_model
command = ["vibe", "--trust", "--agent", "auto-approve"]
provider = "mistral"
# Per-model vibe: the vibe CLI has no --model flag, so one vibe custom agent
# (~/.vibe/agents/<name>.toml, each with its own model) maps to one docket
# agent, picked with --agent <name>:
# [agents.vibe-opus]               # ~/.vibe/agents/opus.toml sets model = "opus-4-5"
# command = ["vibe", "--trust", "--agent", "opus"]

[notify]                           # $DOCKET_TITLE and $DOCKET_MSG are set
# Default picked by OS at startup; shown here is the macOS one. Linux gets
# notify-send (with gdbus over the session D-Bus as fallback); other platforms
# get no command (notify is a no-op). Override with your own:
command = '''osascript -e 'display notification (system attribute "DOCKET_MSG") with title (system attribute "DOCKET_TITLE")' '''
# phone: command = 'curl -s -d "$DOCKET_TITLE: $DOCKET_MSG" ntfy.sh/<your-topic>'

# Inbound work, in the machine file only (never via docket settings, never
# from a repo): on every tick, command runs in repo and lists work items, one
# "<id><TAB><title>" per line on stdout (an id must not be empty or contain / or
# TAB); each item no task has yet becomes a task of that repo, shown as
# "source: automation:<name>/<id>" in ls/show. <name> must match
# ^[a-z0-9][a-z0-9_-]*$, so that Source stays unambiguous.
[automations.factory]
repo    = "~/Projets/herdr-docket"   # required; ~ expanded, canonicalized like a [repos] key
command = "gh issue list --label factory-ready --json number,title --jq '.[] | \\(.number)\\t\\(.title)'"
                                     # (\\ and \\t are TOML escapes: the shell sees \( and \t, jq makes the TAB)
prompt  = "Work on #{id}: {title}"  # the task's prompt; {id} and {title} are replaced per item
start   = "manual"                  # manual (default) | next | auto
agent   = ""                        # optional, validated like docket add --agent
model   = ""                        # optional

[repos."~/Projects/portal"]        # overrides for one repo
max_running = 2
review.rounds = 2
```

`DOCKET_DB` and `DOCKET_CONFIG` point at another database or config.

## Check the panel without touching your window

`scripts/panel-shot.sh [out.png] [--live]` renders `mod/docket` in a throwaway
herdr-app and saves a screenshot. It sets `HERDR_APP_HOME`, `XDG_STATE_HOME`,
`XDG_DATA_HOME` and `DOCKET_DB` to a temp folder, so the app, its herdr-core,
its spaces and its task database are separate from yours. It opens a second
window for about ten seconds and removes everything after. The panel runs
this worktree's `docket` (built into the temp folder and passed as
`DOCKET_BIN`, which `mod/docket` honours), not the installed one. Default data:
fixture tasks; `--live` reads a copy of your task list. Workers get a brief
rule to use it for any panel change.

Two output paths make a before/after pair: `scripts/panel-shot.sh before.png
after.png` runs the before shot with the pristine binary (`PS_SHIM=none`) and
the after shot with the fixture shim (`PS_SHIM=fixture`), and each run prints
its shim mode, so the pair cannot be identical unless the change is not
visible in the panel (then the proof says Not proven).

`HERDR_APP_HOME` alone is not enough: the app then shares your herdr-core, so
you see your spaces and a `tab.new` lands in your window. `XDG_STATE_HOME`
moves the core's state too.

## Known gaps

- With `pr = true` the merge happens on GitHub: `accept.check` doesn't run.
  Rely on the pull request's own checks.
- Clicks in the panels are not covered by tests. Their rendering was checked
  by hand, and every button calls a `docket` command that is tested. The
  layout's Automations tab was not opened.
- A real GitHub pull request (`pr = true`) has not run yet; that path was
  checked against a fake `gh`. Real AI reviewers and real autopilot wakes
  have run (tasks HD-1..HD-7, 2026-12-17).
- `scripts/panel-shot.sh` fixtures are `todo` and `cancelled` tasks plus one `todo`
  replay from an automation (carrying source, bench_of and agent/model, so its
  badges show — but only in shim mode `fixture`, the after run of a pair; a
  before run with `PS_SHIM=none` uses the pristine binary and shows no badge):
  no running or review row is rendered by it (`PS_STATE=proof`
  adds a ready task, open, with an image in its proof; `PS_STATE=prefs` opens the
  settings screen with the worker's model dropdown open). The panel is shown in
  the `docket` layout without the Automations tab. The throwaway app isolates
  `XDG_RUNTIME_DIR` too, so it gets its own herdr-core on Linux as well.
- A proof's images (`![](file)` next to `proof.md`) show in the panel, a remote task's included (read over `exec --on` as base64); a `![Before…]` picture followed by an `![After…]` one (alt text, or `avant`/`après`) sit side by side, captioned. PNGs are sized from their header, other formats fill the width. They are staged: copied to `~/.config/herdr-app/data/docket-proofs/[<machine>/]<id>/` (never cleaned).
- A cancelled task with unmerged commits keeps its branch, and a failed task
  keeps its worktree until it is cancelled. Resetting the database restarts
  task ids: a new task with an old one's id and title reuses that kept
  branch and worktree.
- The settings screen on Everywhere doesn't say which repos set their own.
- Only `claude` has run end to end. `pi` started and received its brief, but
  its only provider was out of quota.

## License

MIT
