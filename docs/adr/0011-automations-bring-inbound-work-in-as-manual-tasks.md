# 0011: Automations bring inbound work in as manual tasks, from the machine file only

Status: accepted

## Context

The Open Factory Spec (warpdotdev/open-factory-spec, `docs/automations.md`) lets
a configured command feed work items into an agent factory. docket wants the
inbound half, local and safe: a command lists external work items (GitHub
issues, a tracker, ...), and each new item should become a docket task — but
nothing may run without a person, and a repo must not switch work on for
every machine that clones it.

## Decision

- `[automations.<name>]` lives in the machine file only (`$DOCKET_CONFIG`,
  `~/.config/docket/config.toml`): it is not a `docket settings` key, never a
  `[repos."…"]` override, and docket never reads config from a repo. Unknown
  keys inside the table are rejected like anywhere else. `repo` is required
  and expanded/canonicalized like a `[repos."…"]` key; `command` is required;
  `start` is `manual` (default), `next` or `auto`; `agent`, when set, is
  validated like `docket add --agent`.
- On every `tick`, after the per-repo fill, each automation whose canonical
  repo exists runs `command` through `sh -c` in that repo, capped at 60s with
  the whole process group killed on timeout (the same shell helper pattern as
  `accept.check`). stdout is one `<id><TAB><title>` per line; blank and
  malformed lines are skipped. A line is malformed when it does not hold
  exactly one TAB, when the id or the title is empty, or when the id contains
  `/` or TAB — such a line never yields an item.
- The `<name>` of an `[automations.<name>]` key must match
  `^[a-z0-9][a-z0-9_-]*$` — the same rule the Open Factory Spec gives
  path-derived identities — and `validate()` rejects anything else at config
  load. With no `/` in a name or an id, the Source `automation:<name>/<id>`
  holds exactly one `/`, so the dedupe prefix `automation:<name>/` matches
  exactly one automation's tasks. (HD-6, finding F2 of HD-1: before this rule,
  `a` feeding id `b/1` and `a/b` feeding id `1` both built
  `automation:a/b/1`, one tick created a single task and `docket automations`
  counted it for both.)
- Each item with no task of that repo bearing
  `Source == "automation:<name>/<id>"` becomes a task through the same path
  `docket add` uses (review defaults from `cfg.For(repo)`), with `Source` set.
  Tasks are JSON blobs in the store, so there is no SQL migration: dedupe is a
  prefix scan of the repo's tasks, and old rows read `Source` as "" — a task a
  person added. A stored Source that cannot be parsed simply never matches,
  which is the safe direction.
- `start` defaults to `manual`: the new task stays todo. `next`/`auto` are an
  explicit opt-in per automation. There is no auto-accept and no merge.
- A failing command (non-zero exit or timeout) records an event (To
  `automation`, reason name + error) and a notify, and tick continues with
  the other automations and exits cleanly.
- `docket automations [--repo DIR] [--json]` lists the configured feeds and
  how many tasks each created; `ls` and `show` print a task's source.

## Rejected

- Settable through `docket settings` or per-repo tables: an automation is the
  machine's wiring (which repos exist here, which credentials `gh` has), and a
  stored value would silently do nothing on another machine.
- A repo-committed config: the command may read machine-local secrets, and a
  repo must not turn inbound work on for everyone who clones it.
- Auto-start by default: an inbound item is a claim about what matters; a
  person starts it.
- A SQL migration or a unique index for dedupe: tasks are JSON blobs, and the
  scan is over one repo's tasks once a minute.
- Letting `/` into a name or a feed id and matching Sources by parsing them:
  the prefix `automation:<name>/` is only exact because names and ids are
  charset-restricted; parsing stored Sources instead would trust old rows to
  be well-formed, and a row that is not just never matches — the fail-closed
  direction.
