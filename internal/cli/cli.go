// Package cli is docket's command line: the one seam people, captains,
// workers, reviewers and the herdr-app mod all use.
//
// Each command runs in one database transaction, then fills free slots from
// the queue. Step 1: state only, no agents are launched yet.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/DnzzL/herdr-docket/internal/store"
	"github.com/DnzzL/herdr-docket/internal/task"
)

// Exit codes.
const (
	exitOK         = 0
	exitError      = 1
	exitTransition = 2 // the command does not apply to the task's state
	exitUsage      = 64
)

// Defaults until the config file lands.
const (
	maxRunning = 4
	rounds     = 1
)

var defaultMustFix = []task.Level{task.Blocker, task.Major}

var errUsage = errors.New("usage")

func usagef(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errUsage}, a...)...)
}

const usage = `docket - tasks worked by coding agents in herdr

  add "<title>" [--prompt P] [--start manual|next|auto] [--agent A] [--model M]
                [--review on|off] [--repo DIR] [--on MACHINE]
  start <id> [--next]
  ls [--repo DIR | --all] [--state S] [--json]
  show <id> [--json]
  accept <id> | reject <id> "<feedback>" | cancel <id>
  tick

  agents ($DOCKET_TASK, $DOCKET_ROLE):
  status "<msg>" | ready --proof FILE.md            (worker)
  finding blocker|major|minor "<text>" | verdict pass|fail   (reviewer)
`

// Run runs one docket command and returns its exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	err := run(ctx, args, getenv, stdout)
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, errUsage):
		fmt.Fprintf(stderr, "docket: %v\n\n%s", err, usage)
		return exitUsage
	case errors.Is(err, task.ErrTransition):
		fmt.Fprintf(stderr, "docket: %v\n", err)
		return exitTransition
	default:
		fmt.Fprintf(stderr, "docket: %v\n", err)
		return exitError
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 {
		return usagef("no command")
	}
	path, err := dbPath(getenv)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer st.Close()
	c := &cmd{st: st, getenv: getenv, out: stdout}

	name, rest := args[0], args[1:]
	switch name {
	case "add":
		return c.add(ctx, rest)
	case "start":
		return c.start(ctx, rest)
	case "ls":
		return c.ls(ctx, rest)
	case "show":
		return c.show(ctx, rest)
	case "status":
		return c.status(ctx, rest)
	case "ready":
		return c.ready(ctx, rest)
	case "finding":
		return c.finding(ctx, rest)
	case "verdict":
		return c.verdict(ctx, rest)
	case "accept":
		return c.byID(ctx, rest, "accept", task.Task.Accept)
	case "reject":
		return c.reject(ctx, rest)
	case "cancel":
		return c.byID(ctx, rest, "cancel", task.Task.Cancel)
	case "tick":
		return c.tick(ctx, rest)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	return usagef("unknown command %q", name)
}

func dbPath(getenv func(string) string) (string, error) {
	if p := getenv("DOCKET_DB"); p != "" {
		return p, nil
	}
	dir := getenv("XDG_DATA_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "share")
	}
	dir = filepath.Join(dir, "docket")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return filepath.Join(dir, "tasks.db"), nil
}

type cmd struct {
	st     *store.Store
	getenv func(string) string
	out    io.Writer
}

// parse parses flags wherever they sit among the positional arguments and
// checks the positional count.
func parse(fs *flag.FlagSet, args []string, want int, names string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, usagef("%s: %v", fs.Name(), err)
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	if len(pos) != want {
		return nil, usagef("%s wants %s", fs.Name(), names)
	}
	return pos, nil
}

// mutate applies change to one task, then fills free slots, in one transaction.
func (c *cmd) mutate(ctx context.Context, id string, change func(task.Task) (task.Task, error)) (task.Task, error) {
	var out task.Task
	err := c.st.Do(ctx, func(x *store.Tx) error {
		t, err := x.Get(id)
		if err != nil {
			return err
		}
		if out, err = change(t); err != nil {
			return err
		}
		if err := x.Put(out); err != nil {
			return err
		}
		return fill(x, out.Repo)
	})
	return out, err
}

// fill starts queued tasks of repo while it has free slots.
func fill(x *store.Tx, repo string) error {
	tasks, err := x.List(repo)
	if err != nil {
		return err
	}
	for _, t := range task.ToStart(tasks, maxRunning) {
		t, err := t.Begin()
		if err != nil {
			return err
		}
		if err := x.Put(t); err != nil {
			return err
		}
	}
	return nil
}

func (c *cmd) add(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	prompt := fs.String("prompt", "", "")
	start := fs.String("start", string(task.Manual), "")
	agent := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	review := fs.String("review", "on", "")
	repo := fs.String("repo", "", "")
	machine := fs.String("on", "", "")
	pos, err := parse(fs, args, 1, `"<title>"`)
	if err != nil {
		return err
	}
	title := strings.TrimSpace(pos[0])
	if title == "" {
		return usagef("add: empty title")
	}
	s := task.Start(*start)
	if !s.Valid() {
		return usagef("add: --start is manual, next or auto, not %q", *start)
	}
	if *review != "on" && *review != "off" {
		return usagef("add: --review is on or off, not %q", *review)
	}
	dir, err := repoDir(*repo)
	if err != nil {
		return err
	}
	t := task.Task{
		Repo: dir, Machine: *machine, Title: title, Prompt: *prompt,
		State: task.Todo, Start: s, Agent: *agent, Model: *model,
		Review: *review == "on", Rounds: rounds, MustFix: defaultMustFix,
	}
	if s != task.Manual {
		t.State = task.Queued
	}
	err = c.st.Do(ctx, func(x *store.Tx) error {
		if t, err = x.Add(task.Prefix(filepath.Base(dir)), t); err != nil {
			return err
		}
		return fill(x, dir)
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, t.ID)
	return nil
}

func repoDir(dir string) (string, error) {
	if dir == "" {
		return os.Getwd()
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return "", usagef("--repo %s is not a folder", dir)
	}
	return abs, nil
}

func (c *cmd) start(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	next := fs.Bool("next", false, "")
	pos, err := parse(fs, args, 1, "<id>")
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, pos[0], func(t task.Task) (task.Task, error) { return t.Queue(*next) })
	return err
}

func (c *cmd) byID(ctx context.Context, args []string, name string, change func(task.Task) (task.Task, error)) error {
	pos, err := parse(flag.NewFlagSet(name, flag.ContinueOnError), args, 1, "<id>")
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, pos[0], change)
	return err
}

func (c *cmd) reject(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("reject", flag.ContinueOnError), args, 2, `<id> "<feedback>"`)
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, pos[0], func(t task.Task) (task.Task, error) { return t.Reject(pos[1]) })
	return err
}

// agent returns the task id of the calling agent, checking it holds role.
func (c *cmd) agent(role string) (string, error) {
	id, got := c.getenv("DOCKET_TASK"), c.getenv("DOCKET_ROLE")
	if id == "" || got != role {
		return "", fmt.Errorf("only a %s agent can do this (DOCKET_TASK and DOCKET_ROLE=%s)", role, role)
	}
	return id, nil
}

func (c *cmd) status(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("status", flag.ContinueOnError), args, 1, `"<msg>"`)
	if err != nil {
		return err
	}
	id, err := c.agent("worker")
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, id, func(t task.Task) (task.Task, error) { return t.SetStatus(pos[0]) })
	return err
}

func (c *cmd) ready(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ready", flag.ContinueOnError)
	proof := fs.String("proof", "", "")
	if _, err := parse(fs, args, 0, "only --proof FILE.md"); err != nil {
		return err
	}
	id, err := c.agent("worker")
	if err != nil {
		return err
	}
	if *proof == "" {
		return usagef("ready: --proof FILE.md is required")
	}
	p, err := filepath.Abs(*proof)
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); err != nil {
		return fmt.Errorf("ready: proof %s: %v", *proof, err)
	}
	_, err = c.mutate(ctx, id, func(t task.Task) (task.Task, error) { return t.Finish(p) })
	return err
}

func (c *cmd) finding(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("finding", flag.ContinueOnError), args, 2, `blocker|major|minor "<text>"`)
	if err != nil {
		return err
	}
	l := task.Level(pos[0])
	if !l.Valid() {
		return usagef("finding: level is blocker, major or minor, not %q", pos[0])
	}
	id, err := c.agent("reviewer")
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, id, func(t task.Task) (task.Task, error) { return t.AddFinding(l, pos[1]) })
	return err
}

func (c *cmd) verdict(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("verdict", flag.ContinueOnError), args, 1, "pass|fail")
	if err != nil {
		return err
	}
	if pos[0] != "pass" && pos[0] != "fail" {
		return usagef("verdict is pass or fail, not %q", pos[0])
	}
	id, err := c.agent("reviewer")
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, id, func(t task.Task) (task.Task, error) { return t.Verdict(pos[0] == "pass") })
	return err
}

func (c *cmd) tick(ctx context.Context, args []string) error {
	if _, err := parse(flag.NewFlagSet("tick", flag.ContinueOnError), args, 0, "no arguments"); err != nil {
		return err
	}
	return c.st.Do(ctx, func(x *store.Tx) error {
		tasks, err := x.List("")
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, t := range tasks {
			if !seen[t.Repo] {
				seen[t.Repo] = true
				if err := fill(x, t.Repo); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// view is a task as docket prints it: the stored task plus derived fields.
type view struct {
	task.Task
	NeedsYou *string `json:"needs_you"`
}

func viewOf(t task.Task) view {
	v := view{Task: t}
	if n := t.NeedsYou(); n != "" {
		v.NeedsYou = &n
	}
	return v
}

func (c *cmd) show(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args, 1, "<id>")
	if err != nil {
		return err
	}
	var t task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) error { t, err = x.Get(pos[0]); return err }); err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(viewOf(t))
	}
	fmt.Fprintf(c.out, "%s  %s  %s\n", t.ID, t.State, t.Title)
	if n := t.NeedsYou(); n != "" {
		fmt.Fprintf(c.out, "needs you: %s\n", n)
	}
	for _, kv := range [][2]string{{"status", t.Status}, {"proof", t.Proof}, {"prompt", t.Prompt}} {
		if kv[1] != "" {
			fmt.Fprintf(c.out, "%s: %s\n", kv[0], kv[1])
		}
	}
	for _, f := range t.Findings {
		fmt.Fprintf(c.out, "finding r%d %s: %s\n", f.Round, f.Level, f.Text)
	}
	for _, f := range t.Feedback {
		fmt.Fprintf(c.out, "feedback: %s\n", f)
	}
	return nil
}

func (c *cmd) ls(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	all := fs.Bool("all", false, "")
	state := fs.String("state", "", "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args, 0, "no positional arguments"); err != nil {
		return err
	}
	dir := ""
	if !*all {
		var err error
		if dir, err = repoDir(*repo); err != nil {
			return err
		}
	}
	var tasks []task.Task
	err := c.st.Do(ctx, func(x *store.Tx) error {
		var err error
		tasks, err = x.List(dir)
		return err
	})
	if err != nil {
		return err
	}
	views := []view{}
	for _, t := range tasks {
		if *state == "" || string(t.State) == *state {
			views = append(views, viewOf(t))
		}
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(views)
	}
	for _, v := range views {
		fmt.Fprintf(c.out, "%-8s %-9s %s\n", v.ID, v.State, v.Title)
	}
	return nil
}
