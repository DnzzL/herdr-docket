# 0009: A space owns its captain and its autopilot; tasks belong to the repo

Status: accepted

## Context

A herdr space is what the person sees and clicks: the sidebar names it after where
its first terminal is. docket kept one captain and one autopilot per repo, plus a
captain per space in a side map. The panel then had to guess a repo from the
terminals, offered a list of repos' captains, and a space moved by `cd` found no
captain where its name said it should.

## Decision

- Tasks, settings and the queue stay keyed by **repo**: two spaces on one repo share them.
- The captain and the autopilot are keyed by **(repo, space)**: `captain --space ID`,
  `autopilot --space ID`. A pilot record's key is `repo`, or `repo NUL space`.
  Without `--space`, the repo-level record is addressed as before.
- A space with no captain adopts the live captain of its repo that no other space
  holds, moving the autopilot setting with it (the repo-level record is turned off,
  so nothing wakes twice). A dead captain is never adopted.
- The panel passes the repo of the space's first terminal (the source of the space's
  name) and shows the reason when no captain can start.

## Rejected

Captains per repo with a list of them in the panel: it duplicates the sidebar, hides
which captain belongs to which space, and cannot say where to open one.
