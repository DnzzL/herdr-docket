# Contributing

The scope is deliberately narrow: tasks, a review loop and a proof, driven
through one CLI on top of herdr-core. A web app, a chat, voice, or reading
agent transcripts belong elsewhere. Open an issue before a large PR.

## What is most wanted

- **Harnesses tested in the wild.** Any interactive CLI works through
  `[agents.<name>]`, and only `claude` runs daily. Reports on pi, codex,
  opencode and others are worth more than patches.

## Working on it

```bash
go build -o ~/.local/bin/docket ./cmd/docket && go test -race ./...
go vet ./... && gofmt -l .          # both must be clean; CI enforces them
herdr-app check mod/docket          # after any change to the panel
```

Tests go through the CLI, with a fake `hc` on the PATH and real git repos
(`internal/cli/*_test.go`). Prove a new test can fail before trusting it.
