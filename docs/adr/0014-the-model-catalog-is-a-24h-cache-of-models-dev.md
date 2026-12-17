# 0014: The model catalog is a 24h cache of models.dev, fetched through spawn; tiers come from the output price

Status: accepted

## Context

Choosing a model (`add --model`, `worker.model`, `[agents.*].models`) was
evidence-free: a hand-maintained list, with prices and context windows tribal
knowledge. models.dev serves one catalog (`https://models.dev/api.json`, verified
live 2026-12-17: 330 providers; each model has id, name, reasoning options,
tool_call, limits/context and cost input/output per MTok). docket must not
depend on the network at runtime: agents, the panel and `tick` read models all
the time, and an offline machine must not lose them.

## Decision

- `internal/catalog` owns the catalog. The cache file is
  `$XDG_DATA_HOME/docket/models.json` (`~/.local/share/docket/models.json` by
  default, next to `tasks.db`): `{fetched_at, source, api}`. A cache younger
  than **24h** is read as is; older or missing, one fetch happens and is saved
  atomically. `--refresh` forces the fetch.
- The fetch goes through `act.Spawn` — the one subprocess choke point of ADR
  0012, so the child runs under `LC_ALL=C` — running `curl -fsSL --max-time 30`
  with a 30s context timeout, a whole-process-group kill and a WaitDelay (like
  `RunShell`, so a hanging child cannot hold the pipes). Unit tests never hit
  the network: they serve a fixture `api.json` from a loopback `httptest` server
  (`DOCKET_MODELS_URL` overrides the source) or use a closed one for offline.
- Offline semantics: a failed fetch falls back to the cache of any age (note
  on stderr, exit 0 in list mode); with no cache at all, "no cache yet" and a
  non-zero exit. `--refresh` with a failed fetch lists the cache when there is
  one but exits non-zero — the refresh did not happen. `docket agents` never
  fetches, only reads the cache: without one its output is unchanged.
- `docket models [--provider P | --agent A] [--json] [--refresh]` lists per
  provider (bare: the providers of the configured agents) each model's id, name,
  context window, input/output price per MTok, reasoning options and tool call;
  with `--agent A` the models in the agent's `models` list are marked `*`.
- A new optional machine-file key `[agents.<name>] provider` names the agent's
  models.dev provider (charset-validated at load; defaults: claude=anthropic,
  codex=openai, vibe=mistral; pi unset). Agents without a provider are skipped by
  the catalog.
- Tiers derive from the **output price per MTok**: under $1 `cheap`, under $10
  `standard`, else `premium`, displayed with the price (`opus (premium,
  $15/MTok)`) by `docket agents` and the panel. An agent model entry matches a
  catalog id exactly or as a dash-separated segment ("opus" matches
  "claude-opus-5-5"); the lexicographically greatest id wins among matches, so
  "-latest" and the newest version beat older ones. A hand-set
  `[agents.<name>.tiers]` entry overrides the derived one.
- Invariant: the catalog and tiers are display-only. Nothing picks a model
  automatically; only a person does. `docket agents --json` keeps its old
  fields and only adds (`provider`, derived `tiers` entries).

## Rejected

- Fetching with Go's net/http in-process: there would be no subprocess, so the
  LC_ALL=C choke point of ADR 0012 would not cover the fetch and its error
  text; the task asks for the same spawn() path.
- A hand-maintained model list in the repo: exactly the tribal knowledge this
  replaces, and it rots.
- Deriving tiers from input price or a blend: output price is what a task's
  tokens mostly cost on reasoning models; one number keeps the rule explainable.
- Refetching on every read when stale in `docket agents`: the panel calls it
  often; a read-only cache keeps it offline-safe and fast.
