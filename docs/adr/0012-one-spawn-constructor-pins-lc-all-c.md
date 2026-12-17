# 0012: Every subprocess docket spawns goes through one constructor that pins LC_ALL=C

Status: accepted

## Context

This machine (and others) runs a French locale (`LANG=fr_FR.UTF-8`), and git
and gh translate their output. act matches on some of it — "checked out"
in `fastForward`, "no checks reported" in `Checks` — and parses some of it
(an automation command's `id<TAB>title` lines, whose error text lands in
events and notifies). HD-5 pinned `LC_ALL=C` in `run()` only, which left a
second path: `RunShell` (automation commands) and the other spawn sites
(`accept.check`, `notify.command`, `hc get`, `lsof`) ran under the parent
locale. In this environment that is not theoretical:
`TestAcceptNamesABaseCheckedOutInAnotherWorktree` fails on clean HEAD because
git answers in French and the "checked out" match misses.

## Decision

- `spawn(ctx, dir, name, args...)` in `internal/act/act.go` is the one way to
  build an `*exec.Cmd` in this package: `run`, `RunShell`, `runCheck`,
  `Notify`, `Agent` (`hc get`) and `lsofIn` (the `lsof` fallback of
  `processesIn`) all go through it. There is no other `exec.CommandContext`
  outside tests, so no caller can forget the locale — it fails closed.
- `spawn` sets `cmd.Env = append(os.Environ(), "LC_ALL=C")`. Go's exec keeps
  the last value of a duplicated key, so this wins over any parent
  `LC_ALL`/`LANG`. `Notify` appends `DOCKET_TITLE`/`DOCKET_MSG` on top.
- `internal/act/act_test.go` proves it: a table test runs every entry point
  under parent `LC_ALL` in `"", "C", "fr_FR.UTF-8", "de_DE.UTF-8"` (with
  `LANG=fr_FR.UTF-8`) and asserts the child saw `C`; removing the forcing
  line fails it. A fake translated git proves matched output stays English
  under a French parent.

## Rejected

- Pinning the locale only where output is matched (HD-5's `run()`-only fix):
  a second spawn path was exactly how the hole appeared; parsing
  (`parseFeed`) and error text into events/notifies are matches too.
- Setting the locale in the docket process itself (`os.Setenv` at startup):
  agents and shells docket starts would inherit it, but a child that resets
  its own locale would not be covered, and tests could not vary the parent.
- Relying on the caller's environment being C: this machine's is French.
