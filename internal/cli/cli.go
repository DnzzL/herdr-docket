// Package cli is docket's command line: the one seam people, captains,
// workers, reviewers and the herdr-app mod all use.
//
// Each command changes state in one database transaction (filling free slots
// from the queue), then acts on what changed: worktrees, agents, merges,
// notifications. What an action reports is saved in a second transaction; an
// action that fails fails its task.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DnzzL/herdr-docket/internal/act"
	"github.com/DnzzL/herdr-docket/internal/catalog"
	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/gate"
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

var errUsage = errors.New("usage")

func usagef(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errUsage}, a...)...)
}

const usage = `docket - tasks worked by coding agents in herdr

  add "<title>" [--prompt P] [--start manual|next|auto] [--agent A] [--model M] [--effort E]
                [--review on|off] [--after ID[,ID]] [--base BRANCH] [--repo DIR]
  start <id> [--next]
  ls [--repo DIR | --all] [--state S] [--json]
  show <id> [--all] [--json]                           findings: open ones, or --all
  send <id> "<message>" [--reviewer]                   type into the task's worker (or reviewer) terminal
  accept <id> | reject <id> "<feedback>" | cancel <id>
  replay <id> [--agent A] [--model M] [--effort E] [--start manual] [--title T]
                re-run a past task from its starting commit, on a local pin branch
                (docket/replay/<id>-<n>): never pushed, never merged; cancel it when done
  replays <id> [--json]                                   the original and its replays: agent·model·effort, state, round, open findings, created
  tick
  captain [--repo DIR] [--space ID]                    a space owns its captain; it adopts its repo's live one
  captains [--json]                                    every captain by repo and space: state, autopilot
  autopilot [on|off] [--repo DIR] [--space ID] [--every 60m] [--direction "…"] [--json]
  autopilot note "<progress>"                          (captain)
  settings [set <key> <value> | unset <key>] [--repo DIR | --everywhere] [--json]
  agents [--repo DIR] [--json]                        the agents, their models (and tiers), efforts, provider, and this repo's role defaults
  models [--provider P | --agent A] [--json] [--refresh]
                                                       the cached models.dev catalog: models with context, $/MTok prices, reasoning;
                                                       --refresh fetches it (cache <data dir>/models.json, 24h TTL, offline: the cache)
  automations [--repo DIR] [--json]                    the [automations] feeds of the config file, and the tasks each created
  events [--repo DIR] [--follow] [--only STATE[,STATE]]  one line per transition; --follow: only new ones, until stopped;
                                                       --only: just those targets (queued running review ready done failed cancelled idle pr-merged pr-newer pr-closed automation)
  notify "<one line>" [--repo DIR]                     tell the person, through notify.command
  --on MACHINE <command>   run the command on another herdr machine

  agents ($DOCKET_TASK, $DOCKET_ROLE):
  status "<msg>" | ready --proof FILE.md            (worker; ready confirms the new state)
  finding blocker|major|minor "<text>" | verdict pass|fail   (reviewer)
  resolve F<n> open|fixed|wontfix "<evidence>"                (reviewer: earlier rounds' findings)
`

// Run runs one docket command and returns its exit code.
func Run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if machine, rest, ok := takeOn(args); ok {
		return proxy(ctx, machine, rest, stdout, stderr)
	}
	err := run(ctx, args, getenv, stdout, stderr)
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

// takeOn removes "--on MACHINE" from args.
func takeOn(args []string) (string, []string, bool) {
	for i, a := range args {
		if a == "--on" && i+1 < len(args) {
			return args[i+1], append(append([]string{}, args[:i]...), args[i+2:]...), true
		}
		if m, ok := strings.CutPrefix(a, "--on="); ok {
			return m, append(append([]string{}, args[:i]...), args[i+1:]...), true
		}
	}
	return "", args, false
}

// proxy runs docket on another machine: its tasks live in that machine's
// database, next to its repos.
func proxy(ctx context.Context, machine string, args []string, stdout, stderr io.Writer) int {
	cmd := exec.CommandContext(ctx, "hc", append([]string{"exec", "--on", machine, "--", "docket"}, args...)...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode()
	}
	if err != nil {
		fmt.Fprintf(stderr, "docket: --on %s: %v\n", machine, err)
		return exitError
	}
	return exitOK
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usagef("no command")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cfgPath := config.Path(getenv, home)
	cfg, err := config.Load(cfgPath, home)
	if err != nil {
		return err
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
	var over map[string]map[string]string
	if err := st.Do(ctx, func(x *store.Tx) (err error) { over, err = x.Settings(); return err }); err != nil {
		return err
	}
	if cfg, err = cfg.WithSettings(over); err != nil {
		if args[0] != "settings" {
			return fmt.Errorf("%v (fix it with docket settings)", err)
		}
		fmt.Fprintf(stderr, "docket: %v\n", err) // settings must still work, to fix it
	}
	bin := getenv("DOCKET_BIN")
	if bin == "" {
		if bin, err = os.Executable(); err != nil {
			return err
		}
	}
	env := []string{"DOCKET_DB=" + path}
	if getenv("DOCKET_CONFIG") != "" {
		env = append(env, "DOCKET_CONFIG="+cfgPath)
	}
	if getenv("DOCKET_BIN") != "" {
		env = append(env, "DOCKET_BIN="+bin)
	}
	c := &cmd{st: st, cfg: cfg, getenv: getenv, out: stdout, warn: stderr,
		bin: bin, env: env, data: filepath.Dir(path)}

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
	case "resolve":
		return c.resolve(ctx, rest)
	case "verdict":
		return c.verdict(ctx, rest)
	case "send":
		return c.send(ctx, rest)
	case "accept":
		return c.accept(ctx, rest)
	case "reject":
		return c.reject(ctx, rest)
	case "cancel":
		return c.cancel(ctx, rest)
	case "replay":
		return c.replay(ctx, rest)
	case "replays":
		return c.replays(ctx, rest)
	case "tick":
		return c.tick(ctx, rest)
	case "captain":
		return c.captain(ctx, rest)
	case "captains":
		return c.captains(ctx, rest)
	case "autopilot":
		return c.autopilot(ctx, rest)
	case "settings":
		return c.settings(ctx, rest)
	case "agents":
		return c.agents(ctx, rest)
	case "models":
		return c.models(ctx, rest)
	case "automations":
		return c.automations(ctx, rest)
	case "notify":
		return c.notifyCmd(ctx, rest)
	case "events":
		return c.events(ctx, rest)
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
	cfg    config.Config
	getenv func(string) string
	out    io.Writer
	warn   io.Writer
	bin    string   // docket, as agents call it
	env    []string // what agents need to reach this database and config
	data   string
}

func (c *cmd) actFor(repo string) (act.Act, error) {
	cfg, err := c.cfg.For(repo)
	return act.Act{Cfg: cfg, Docket: c.bin, Env: c.env, Data: c.data}, err
}

// change is one task's state before and after a transaction.
type change struct{ old, new task.Task }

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

// mutate applies fn to one task and fills free slots in one transaction, then
// acts on every task that changed.
func (c *cmd) mutate(ctx context.Context, id string, fn func(task.Task) (task.Task, error)) (task.Task, error) {
	var out task.Task
	var changes []change
	err := c.st.Do(ctx, func(x *store.Tx) error {
		t, err := x.Get(id)
		if err != nil {
			return err
		}
		if out, err = fn(t); err != nil {
			return err
		}
		if err := x.Put(out); err != nil {
			return err
		}
		changes = append(changes, change{t, out})
		started, err := c.fill(x, out.Repo)
		changes = append(changes, started...)
		return err
	})
	if err != nil {
		return out, err
	}
	return out, c.apply(ctx, changes)
}

// fill starts queued tasks of repo while it has free slots.
func (c *cmd) fill(x *store.Tx, repo string) ([]change, error) {
	cfg, err := c.cfg.For(repo)
	if err != nil {
		return nil, err
	}
	tasks, err := x.List(repo)
	if err != nil {
		return nil, err
	}
	var out []change
	for _, t := range task.ToStart(tasks, cfg.MaxRunning) {
		n, err := t.Begin()
		if err != nil {
			return nil, err
		}
		if err := x.Put(n); err != nil {
			return nil, err
		}
		out = append(out, change{t, n})
	}
	return out, nil
}

// apply acts on each change. An action that fails fails its task; the errors
// are returned together once every change has been acted on.
//
// A review's reviewer is ended last of all: the verdict runs inside its
// terminal, so killing it kills the command that is still delivering the
// findings, saving the task and notifying.
func (c *cmd) apply(ctx context.Context, changes []change) error {
	var errs []error
	var retire []change
	defer func() {
		for _, ch := range retire {
			if a, err := c.actFor(ch.new.Repo); err == nil {
				_ = a.Kill(ctx, ch.old.Reviewer) // best effort: the verdict already ran
			}
		}
	}()
	for _, ch := range changes {
		if ch.old.State == task.Review && ch.new.State != task.Review {
			retire = append(retire, ch)
		}
		c.emit(ctx, ch)
		t, err := c.effect(ctx, ch)
		more, serr := c.save(ctx, t, err)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %v", t.ID, err))
		}
		errs = append(errs, serr, c.apply(ctx, more))
	}
	return errors.Join(errs...)
}

// emit appends the change to its repo's event stream when the state moved.
// A failure to record it is reported, never fatal: the move already happened.
func (c *cmd) emit(ctx context.Context, ch change) {
	if ch.old.State == ch.new.State {
		return
	}
	e := task.Event{Repo: ch.new.Repo, Task: ch.new.ID, From: string(ch.old.State),
		To: string(ch.new.State), Round: ch.new.Round, Reason: oneLine(reason(ch))}
	if err := c.st.Do(ctx, func(x *store.Tx) error { return x.AddEvent(e) }); err != nil {
		fmt.Fprintf(c.warn, "docket: %s: event: %v\n", e.Task, err)
	}
}

// reason is the one-line why of a transition.
func reason(ch change) string {
	t, n := ch.old, ch.new
	switch {
	case n.State == task.Failed:
		return n.Status
	case n.State == task.Done:
		return "accepted"
	case n.State == task.Cancelled:
		return "cancelled"
	case n.State == task.Queued:
		return "queued"
	case t.State == task.Queued && n.State == task.Running:
		return "worker started"
	case t.State == task.Running && n.State == task.Review:
		return "worker ready, review started"
	case t.State == task.Running && n.State == task.Ready:
		return "worker ready, no review"
	case t.State == task.Ready && n.State == task.Running:
		return "sent back: " + n.Feedback[len(n.Feedback)-1]
	}
	found, must := 0, 0
	for _, f := range n.Findings {
		if f.Round == n.Round {
			found++
			if slices.Contains(n.MustFix, f.Level) {
				must++
			}
		}
	}
	switch {
	case n.State == task.Running:
		return fmt.Sprintf("%d must-fix findings sent to the worker", must)
	case found == 0:
		return "review passed"
	}
	return fmt.Sprintf("review ended with %d findings left to you", found)
}

func (c *cmd) effect(ctx context.Context, ch change) (task.Task, error) {
	t, from, to := ch.new, ch.old.State, ch.new.State
	if from == to {
		return t, nil // a status or a finding: nothing to do in the world
	}
	a, err := c.actFor(t.Repo)
	if err != nil {
		return t, err
	}
	if to == task.Ready || to == task.Done || to == task.Failed {
		c.markWake(ctx, t.Repo, t.ID+" "+string(to))
	}
	if from == task.Running && (to == task.Review || to == task.Ready) {
		if t.Proof, err = a.KeepProof(t, t.Proof); err != nil {
			return t, err
		}
		if head := a.Head(ctx, t); head != "" {
			t.Heads = append(t.Heads, head)
		}
		t.BaseHead = a.BaseHead(ctx, t)
		if t, err = a.Publish(ctx, t); err != nil {
			return t, err
		}
	}
	switch {
	case from == task.Queued && to == task.Running:
		if t, err = a.Prepare(ctx, t); err != nil {
			return t, err
		}
		if t.Terminal != "" { // a restart: its worker may still be there, with its context
			return a.Tell(ctx, t, act.RestartNote(t, c.bin))
		}
		return a.StartWorker(ctx, t, "")
	case from == task.Review && to == task.Running:
		return a.Tell(ctx, t, act.FixNote(t, c.bin))
	case from == task.Ready && to == task.Running:
		return a.Tell(ctx, t, act.RejectNote(t, c.bin))
	case to == task.Review:
		return a.StartReviewer(ctx, t)
	case to == task.Ready && t.Blocking():
		n := 0
		for _, f := range t.OpenFindings() {
			if slices.Contains(t.MustFix, f.Level) {
				n++
			}
		}
		c.notify(ctx, a, t, fmt.Sprintf("needs you: %d must-fix finding%s left after %d review rounds", n, map[bool]string{true: "s"}[n > 1], t.Round))
	case to == task.Ready:
		if a.Cfg.Merge != "auto" {
			if a.Cfg.Notify.Ready {
				c.notifyReady(ctx, a, t)
			}
		} else if err := c.acceptTask(ctx, t); err != nil {
			c.notify(ctx, a, t, "auto-merge failed: "+err.Error())
		}
	case to == task.Done:
		_ = a.Kill(ctx, t.Terminal) // best effort: the task is over either way
	case to == task.Cancelled:
		_ = a.Kill(ctx, t.Terminal) // best effort: the task is over either way
		if err := a.Discard(ctx, t); err != nil {
			fmt.Fprintf(c.warn, "docket: %s: %v\n", t.ID, err)
		}
	case to == task.Failed:
		c.notify(ctx, a, t, "failed: "+t.Status)
	}
	return t, nil
}

func (c *cmd) notify(ctx context.Context, a act.Act, t task.Task, what string) {
	if err := a.Notify(ctx, t.ID+" "+what, t.Title); err != nil {
		fmt.Fprintf(c.warn, "docket: %s: %v\n", t.ID, err)
	}
}

// notifyReady tells the person a task became ready, through notify.command.
// The headline comes from notify.ready_format, with {id}, {title} and {repo}
// replaced; the task's title rides as $DOCKET_MSG. A failure is reported,
// not fatal.
func (c *cmd) notifyReady(ctx context.Context, a act.Act, t task.Task) {
	format := a.Cfg.Notify.ReadyFormat
	if format == "" {
		format = "{id} ready to accept: {title} ({repo})"
	}
	title := strings.NewReplacer("{id}", t.ID, "{title}", t.Title, "{repo}", t.Repo).Replace(format)
	if err := a.Notify(ctx, title, t.Title); err != nil {
		fmt.Fprintf(c.warn, "docket: %s: %v\n", t.ID, err)
	}
}

// save writes back what an action learned (terminals, worktree, proof), or
// fails the task when the action failed, and fills the slot that frees.
func (c *cmd) save(ctx context.Context, done task.Task, actErr error) ([]change, error) {
	var more []change
	err := c.st.Do(ctx, func(x *store.Tx) error {
		t, err := x.Get(done.ID)
		if err != nil {
			return err
		}
		t.Terminal, t.Reviewer, t.Proof = done.Terminal, done.Reviewer, done.Proof
		t.Worktree, t.Branch, t.Base, t.PR, t.Heads, t.BaseHead = done.Worktree, done.Branch, done.Base, done.PR, done.Heads, done.BaseHead
		old := t
		if actErr != nil {
			if f, ferr := t.Fail(actErr.Error()); ferr == nil {
				t = f
				more = append(more, change{old, t})
			}
		}
		if err := x.Put(t); err != nil {
			return err
		}
		if t.State == task.Failed {
			started, err := c.fill(x, t.Repo)
			more = append(more, started...)
			return err
		}
		return nil
	})
	return more, err
}

func (c *cmd) add(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	prompt := fs.String("prompt", "", "")
	start := fs.String("start", string(task.Manual), "")
	agent := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	review := fs.String("review", "", "")
	repo := fs.String("repo", "", "")
	after := fs.String("after", "", "")
	base := fs.String("base", "", "")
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
	if *review != "" && *review != "on" && *review != "off" {
		return usagef("add: --review is on or off, not %q", *review)
	}
	dir, err := repoDir(*repo)
	if err != nil {
		return err
	}
	dir = act.RepoRoot(ctx, dir)
	cfg, err := c.cfg.For(dir)
	if err != nil {
		return err
	}
	if *effort != "" && !slices.Contains(config.Efforts, *effort) {
		return usagef("add: --effort is one of %v, not %q", config.Efforts, *effort)
	}
	if *agent != "" {
		if _, err := cfg.Argv(*agent, "", ""); err != nil {
			return usagef("add: --agent %s: %v", *agent, err)
		}
	}
	who := *agent
	if who == "" {
		who = cfg.Worker.Agent
	}
	if err := cfg.Unused(who, *model, *effort); err != nil {
		return usagef("add: %v", err)
	}
	if *base != "" && !(act.Act{}).HasBranch(ctx, dir, *base) {
		return usagef("add: --base %s is not a branch of %s", *base, dir)
	}
	t := task.Task{
		Base: *base, Repo: dir, Title: title, Prompt: *prompt,
		State: task.Todo, Start: s, Agent: *agent, Model: *model, Effort: *effort,
		Review: cfg.Review.On, Rounds: cfg.Review.Rounds,
	}
	if *review != "" {
		t.Review = *review == "on"
	}
	for _, l := range cfg.Review.MustFix {
		t.MustFix = append(t.MustFix, task.Level(l))
	}
	if s != task.Manual {
		t.State = task.Queued
	}
	var started []change
	err = c.st.Do(ctx, func(x *store.Tx) error {
		for _, id := range strings.Split(*after, ",") {
			if id = strings.TrimSpace(id); id == "" || slices.Contains(t.After, id) {
				continue
			}
			d, err := x.Get(id)
			if err != nil {
				return fmt.Errorf("add: --after: %w", err)
			}
			if d.Repo != dir {
				return usagef("add: --after %s is a task of another repo", id)
			}
			if d.State == task.Cancelled {
				return usagef("add: --after %s is cancelled and would never finish", id)
			}
			t.After = append(t.After, id)
		}
		if t, err = x.Add(task.Prefix(filepath.Base(dir)), t); err != nil {
			return err
		}
		started, err = c.fill(x, dir)
		return err
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, t.ID)
	return c.apply(ctx, started)
}

func repoDir(dir string) (string, error) {
	if dir == "" {
		return os.Getwd()
	}
	// ~ and ~/x: the panel hands over what was typed, no shell expanded it.
	if home, err := os.UserHomeDir(); err == nil && (dir == "~" || strings.HasPrefix(dir, "~/")) {
		dir = filepath.Join(home, dir[1:])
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

// send types a message into a task's worker terminal, or its reviewer's.
func (c *cmd) send(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	toReviewer := fs.Bool("reviewer", false, "")
	pos, err := parse(fs, args, 2, `<id> "<message>"`)
	if err != nil {
		return err
	}
	var t task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { t, err = x.Get(pos[0]); return err }); err != nil {
		return err
	}
	switch t.State {
	case task.Ready: // nothing is running there: the worker would get a second, confusing instruction
		return fmt.Errorf(`%s is ready: a message changes nothing and the worker gets a second instruction. To change it, use: docket reject %s "<feedback>"`, t.ID, t.ID)
	case task.Done:
		return fmt.Errorf("%s is done: a message changes nothing", t.ID)
	}
	who, addr := "worker", t.Terminal
	if *toReviewer {
		who, addr = "reviewer", t.Reviewer
	}
	if addr == "" {
		return fmt.Errorf("%s has no %s terminal (state %s)", t.ID, who, t.State)
	}
	a, err := c.actFor(t.Repo)
	if err != nil {
		return err
	}
	if alive, err := a.Alive(ctx, addr); err != nil {
		return err
	} else if !alive {
		return fmt.Errorf("%s's %s terminal %s is finished", t.ID, who, addr)
	}
	if err := a.Send(ctx, addr, pos[1]); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "sent to %s's %s (%s)\n", t.ID, who, addr)
	return nil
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
	if _, err = c.mutate(ctx, pos[0], func(t task.Task) (task.Task, error) { return t.Reject(pos[1]) }); err != nil {
		return err
	}
	return c.sayWaiting(ctx, pos[0])
}

func (c *cmd) cancel(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("cancel", flag.ContinueOnError), args, 1, "<id>")
	if err != nil {
		return err
	}
	if _, err = c.mutate(ctx, pos[0], task.Task.Cancel); err != nil {
		return err
	}
	return c.sayWaiting(ctx, pos[0])
}

// sayWaiting tells which tasks still wait on id after it was cancelled or
// sent back: they keep waiting, never start without it.
func (c *cmd) sayWaiting(ctx context.Context, id string) error {
	var all []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) error {
		t, err := x.Get(id)
		if err != nil {
			return err
		}
		all, err = x.List(t.Repo)
		return err
	}); err != nil {
		return err
	}
	for _, t := range all {
		if (t.State == task.Todo || t.State == task.Queued) && slices.Contains(t.After, id) {
			text, cancelled := waitTextCancelled(t.WaitingOn(all), all)
			if cancelled {
				text += cancelledWayOut
			}
			fmt.Fprintf(c.out, "%s still %s\n", t.ID, text)
		}
	}
	return nil
}

// cancelledWayOut tells how to leave a wait on a cancelled dependency.
const cancelledWayOut = "; it never starts: cancel it and add it again without --after"

// waitText reads "waiting on FP-5", naming the state of a dependency that
// will not finish by itself.
func waitText(ids []string, all []task.Task) string {
	text, _ := waitTextCancelled(ids, all)
	return text
}

// waitTextCancelled is waitText, plus whether a dependency is cancelled.
func waitTextCancelled(ids []string, all []task.Task) (string, bool) {
	cancelled := false
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = id
		for _, d := range all {
			if d.ID == id && (d.State == task.Cancelled || d.State == task.Failed) {
				parts[i] += " (" + string(d.State) + ")"
				cancelled = cancelled || d.State == task.Cancelled
			}
		}
	}
	return "waiting on " + strings.Join(parts, ", "), cancelled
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
	// The pre-ready freshness gate: block the transition when a check fails.
	var t task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { t, err = x.Get(id); return err }); err != nil {
		return err
	}
	cfg, err := c.cfg.For(t.Repo)
	if err != nil {
		return err
	}
	a, err := c.actFor(t.Repo)
	if err != nil {
		return err
	}
	head := a.Head(ctx, t)
	tg := gate.Target{Worktree: t.Worktree, Proof: p, Head: head, Base: t.Base}
	if res := gate.Check(ctx, cfg, tg); !res.OK() {
		return fmt.Errorf("ready: freshness gate failed:\n%s", res.Error())
	}
	_, err = c.mutate(ctx, id, func(t task.Task) (task.Task, error) { return t.Finish(p) })
	if err != nil {
		return err
	}
	t = task.Task{} // read back: an auto-merge may have moved it on
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { t, err = x.Get(id); return err }); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%s registered: %s, round %d\n", t.ID, t.State, t.Round)
	return nil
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

func (c *cmd) resolve(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("resolve", flag.ContinueOnError), args, 3, `F<n> open|fixed|wontfix "<evidence>"`)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(pos[0]), "F"))
	if err != nil || n < 1 {
		return usagef("resolve: finding is F<n>, not %q", pos[0])
	}
	st := task.FindingState(pos[1])
	if !st.Valid() {
		return usagef("resolve: state is open, fixed or wontfix, not %q", pos[1])
	}
	if strings.TrimSpace(pos[2]) == "" {
		return usagef("resolve: the evidence is required")
	}
	id, err := c.agent("reviewer")
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, id, func(t task.Task) (task.Task, error) { return t.Resolve(n, st, pos[2]) })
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

// tick fails tasks whose agent has ended, then fills every repo's free slots,
// then runs each configured automation whose repo exists (new items become
// tasks of their repo), then wakes the due autopilots.
func (c *cmd) tick(ctx context.Context, args []string) error {
	if _, err := parse(flag.NewFlagSet("tick", flag.ContinueOnError), args, 0, "no arguments"); err != nil {
		return err
	}
	var tasks []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { tasks, err = x.List(""); return err }); err != nil {
		return err
	}
	var errs []error
	for _, t := range tasks {
		addr, who := t.Terminal, "worker"
		if t.State == task.Review {
			addr, who = t.Reviewer, "reviewer"
		}
		if !t.Active() {
			continue
		}
		a, err := c.actFor(t.Repo)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if addr != "" {
			alive, agent, err := a.Agent(ctx, addr)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %v (left as is)", t.ID, err))
				continue
			}
			if alive {
				if t.State == task.Running {
					errs = append(errs, c.watchIdle(ctx, a, t.ID, agent == "idle" || agent == "done"))
				}
				errs = append(errs, c.watchStall(ctx, a, t, agent))
				continue
			}
		}
		seen := t
		_, err = c.mutate(ctx, t.ID, func(now task.Task) (task.Task, error) {
			if now.State != seen.State || now.Terminal != seen.Terminal || now.Reviewer != seen.Reviewer {
				return now, errMoved // it moved on while we looked
			}
			return now.Fail("the " + who + " ended before finishing")
		})
		if err != nil && !errors.Is(err, errMoved) {
			errs = append(errs, err)
		}
	}
	errs = append(errs, c.watchPRs(ctx, tasks))
	errs = append(errs, c.checkPRs(ctx, tasks))
	repos := map[string]bool{}
	for _, t := range tasks {
		repos[t.Repo] = true
	}
	for repo := range repos {
		var started []change
		err := c.st.Do(ctx, func(x *store.Tx) (err error) { started, err = c.fill(x, repo); return err })
		errs = append(errs, err, c.apply(ctx, started))
	}
	errs = append(errs, c.runAutomations(ctx))
	errs = append(errs, c.wakePilots(ctx))
	return errors.Join(errs...)
}

// watchIdle tracks a running task's live worker: once it has sat idle for
// idle_after, the task needs the person ("idle") and an event says so. A
// worker that works again, or speaks, clears it.
func (c *cmd) watchIdle(ctx context.Context, a act.Act, id string, idle bool) error {
	after, err := time.ParseDuration(a.Cfg.IdleAfter)
	if err != nil {
		return err
	}
	var flagged *task.Task
	err = c.st.Do(ctx, func(x *store.Tx) error {
		t, err := x.Get(id)
		if err != nil || t.State != task.Running {
			return err
		}
		switch {
		case !idle && t.IdleSince == "", idle && t.Idle:
			return nil
		case !idle:
			t.Idle, t.IdleSince = false, ""
		case t.IdleSince == "":
			t.IdleSince = x.Now()
		}
		since, _ := time.Parse(time.RFC3339, t.IdleSince)
		if idle && !t.Idle && time.Since(since) >= after {
			t.Idle = true
			flagged = &t
			err = x.AddEvent(task.Event{Repo: t.Repo, Task: t.ID, From: string(t.State), To: "idle", Round: t.Round,
				Reason: fmt.Sprintf("worker idle since %s, the task is still running", t.IdleSince)})
			if err != nil {
				return err
			}
		}
		return x.Put(t)
	})
	if flagged != nil && err == nil {
		c.markWake(ctx, flagged.Repo, flagged.ID+" idle")
		c.notify(ctx, a, *flagged, "worker idle: "+flagged.Status)
	}
	return err
}

// watchDecision is the pure watchdog verdict for one tick: what to update on
// the task, whether to flag it idle, and whether to restart a stalled review.
type watchDecision struct {
	sessionStart string // new SessionStart; "" keeps the current value
	lastProgress string // new LastProgress; "" keeps the current value
	watchSig     string // new WatchSig; "" keeps the current value
	clearIdle    bool   // progress detected: clear a previous idle flag
	flag         bool   // flag the task idle (stall or timeout)
	reason       string // "stall" or "timeout"
	restart      bool   // auto-restart a stalled review session
}

// stallDecision is the watchdog's pure logic, table-tested. Progress is any
// change in the observable signature: a commit, a file edit, a status update,
// an agent state change, a child process started or finished. A stall requires
// absence of progress AND no child process in the worktree — a running build
// or test suite is never a stall. A timeout is wall-clock only: the session
// exceeded its budget (review.timeout or worker.timeout), flagged not killed,
// and it fires even while the session progresses — a budget is a budget.
// The watchdog never accepts, merges or marks done.
func stallDecision(t task.Task, sig string, hasChildren bool, cfg config.Config, now time.Time) watchDecision {
	var d watchDecision
	nowStr := now.UTC().Format(time.RFC3339)

	// First observation, or the task changed state since the last tick: a new
	// agent session begins, so reset the tracking. A mid-session reset (a
	// status update clears WatchSig) keeps SessionStart: the wall-clock budget
	// is per session, not per status update.
	oldState := ""
	if t.WatchSig != "" {
		oldState = strings.SplitN(t.WatchSig, "\x00", 2)[0]
	}
	stateChanged := t.WatchSig != "" && oldState != string(t.State)
	if t.WatchSig == "" || stateChanged {
		if stateChanged || t.SessionStart == "" {
			d.sessionStart = nowStr
		}
		d.lastProgress, d.watchSig = nowStr, sig
		return d
	}

	// Timeout is wall-clock only and independent of progress: a session past
	// its budget is flagged, not killed — even one making progress every
	// tick. The flag latches until the session ends: progress does not
	// un-exceed a budget, and re-flagging every tick would spam the person.
	sessionStart, errSS := time.Parse(time.RFC3339, t.SessionStart)
	if errSS == nil && now.Sub(sessionStart) >= timeoutFor(t, cfg) {
		if !t.Idle {
			d.flag = true
			d.reason = "timeout"
		}
		return d
	}

	// Signature changed: progress. Reset the stall clock, clear any idle flag.
	if sig != t.WatchSig {
		d.lastProgress, d.watchSig = nowStr, sig
		d.clearIdle = true
		return d
	}

	// No progress since the last tick. Check stall.
	stallAfter, _ := time.ParseDuration(cfg.Watchdog.StallAfter)
	lastProgress, errLP := time.Parse(time.RFC3339, t.LastProgress)
	if errLP != nil {
		// Timestamp missing (should not happen: it is set with WatchSig):
		// treat as just started, no stall.
		return d
	}
	if stalled := !hasChildren && now.Sub(lastProgress) >= stallAfter; stalled && !t.Idle {
		d.flag = true
		d.reason = "stall"
		d.restart = t.State == task.Review && cfg.Watchdog.AutoRestart
	}
	return d
}

// timeoutFor is the wall-clock budget of the task's current session:
// review.timeout in review, worker.timeout otherwise.
func timeoutFor(t task.Task, cfg config.Config) time.Duration {
	if t.State == task.Review {
		d, _ := time.ParseDuration(cfg.Review.Timeout)
		return d
	}
	d, _ := time.ParseDuration(cfg.WorkerTimeout)
	return d
}

// watchReason is the event text for a watchdog flag: a stall says how long
// nothing moved, a timeout how far the session is over its budget.
func watchReason(d watchDecision, t task.Task, cfg config.Config, now time.Time) string {
	if d.reason == "timeout" {
		sessionStart, _ := time.Parse(time.RFC3339, t.SessionStart)
		over := now.Sub(sessionStart) - timeoutFor(t, cfg)
		return fmt.Sprintf("watchdog: timeout, session %s over budget", over.Round(time.Second))
	}
	lastProgress, _ := time.Parse(time.RFC3339, t.LastProgress)
	return fmt.Sprintf("watchdog: stall, no progress for %s", now.Sub(lastProgress).Round(time.Second))
}

// watchStall tracks an active task's liveness: it flags the task idle when a
// stall (no progress, no child processes) exceeds watchdog.stall_after, or
// when the session exceeds review.timeout / worker.timeout. It never accepts,
// merges or marks done. With watchdog.auto_restart, a stalled review is
// restarted — the review runs again, nothing is accepted.
func (c *cmd) watchStall(ctx context.Context, a act.Act, t task.Task, agentState string) error {
	sig := a.ProgressSig(ctx, t, agentState)
	hasChildren := a.HasChildren(ctx, t.Worktree)
	now := time.Now()

	var flagged *task.Task
	var decision watchDecision
	err := c.st.Do(ctx, func(x *store.Tx) error {
		current, err := x.Get(t.ID)
		if err != nil || !current.Active() {
			return err
		}
		decision = stallDecision(current, sig, hasChildren, a.Cfg, now)
		if decision.sessionStart != "" {
			current.SessionStart = decision.sessionStart
		}
		if decision.lastProgress != "" {
			current.LastProgress = decision.lastProgress
		}
		if decision.watchSig != "" {
			current.WatchSig = decision.watchSig
		}
		if decision.clearIdle {
			current.Idle, current.IdleSince = false, ""
		}
		if decision.flag {
			current.Idle = true
			current.IdleSince = x.Now()
			flagged = &current
			err = x.AddEvent(task.Event{Repo: current.Repo, Task: current.ID, From: string(current.State), To: "idle", Round: current.Round,
				Reason: watchReason(decision, current, a.Cfg, now)})
			if err != nil {
				return err
			}
		}
		return x.Put(current)
	})
	if flagged != nil && err == nil {
		c.markWake(ctx, flagged.Repo, flagged.ID+" idle")
		c.notify(ctx, a, *flagged, "watchdog: "+decision.reason)
		if decision.restart {
			// Kill the stalled reviewer and start a fresh one — only when the
			// kill succeeded: a failed kill would leave the old reviewer
			// running next to the new one, two reviewers on one task. The task
			// stays flagged and the person is told; the skip is handled, so
			// the tick goes on. The review runs again; nothing is accepted,
			// merged or marked done.
			if kerr := a.Kill(ctx, flagged.Reviewer); kerr != nil {
				c.notify(ctx, a, *flagged, fmt.Sprintf("watchdog: restart skipped, old reviewer still running (kill: %v)", kerr))
				return nil
			}
			if nt, rerr := a.StartReviewer(ctx, *flagged); rerr == nil {
				c.mutate(ctx, flagged.ID, func(t task.Task) (task.Task, error) {
					t.Reviewer = nt.Reviewer
					t.Idle, t.IdleSince = false, ""
					t.SessionStart, t.LastProgress, t.WatchSig = "", "", ""
					return t, nil
				})
			}
		}
	}
	return err
}

// watchPRs flags a running or ready task whose pull request was merged or
// closed by someone else: the task needs the person ("accept" or "closed"),
// an event says so, once. It never accepts or cancels. A repo whose pull
// request can't be read (no gh, another forge) is skipped silently.
func (c *cmd) watchPRs(ctx context.Context, tasks []task.Task) error {
	var errs []error
	for i, t := range tasks {
		if (t.State != task.Running && t.State != task.Ready) || t.PR == "" {
			continue
		}
		a, err := c.actFor(t.Repo)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		pr, head, err := a.PRState(ctx, t)
		if err == nil && pr == "merged" && a.Unpublished(ctx, t, head) != "" {
			pr = "newer" // the merge didn't take everything the branch holds
		}
		if err != nil || (pr != "merged" && pr != "newer" && pr != "closed" && pr != "open") {
			continue
		}
		if pr == "open" {
			pr = ""
		}
		var flagged bool
		err = c.st.Do(ctx, func(x *store.Tx) error {
			now, err := x.Get(t.ID)
			if err != nil || now.State != t.State || now.PRState == pr {
				return err
			}
			now.PRState = pr
			tasks[i] = now
			if pr == "" {
				return x.Put(now)
			}
			flagged = true
			if err := x.AddEvent(task.Event{Repo: now.Repo, Task: now.ID, From: string(now.State), To: "pr-" + pr, Round: now.Round,
				Reason: "its pull request was " + strings.Replace(pr, "newer", "merged, the branch has newer commits", 1) + ", the task is still " + string(now.State)}); err != nil {
				return err
			}
			return x.Put(now)
		})
		errs = append(errs, err)
		if flagged && err == nil {
			c.markWake(ctx, t.Repo, t.ID+" pr "+pr)
			c.notify(ctx, a, tasks[i], "pull request "+pr)
		}
	}
	return errors.Join(errs...)
}

var errMoved = errors.New("task moved on")

// accept merges the task's branch, then marks it done.
func (c *cmd) accept(ctx context.Context, args []string) error {
	pos, err := parse(flag.NewFlagSet("accept", flag.ContinueOnError), args, 1, "<id>")
	if err != nil {
		return err
	}
	var t task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { t, err = x.Get(pos[0]); return err }); err != nil {
		return err
	}
	return c.acceptTask(ctx, t)
}

func (c *cmd) acceptTask(ctx context.Context, t task.Task) error {
	if _, err := t.Accept(); err != nil {
		return err
	}
	a, err := c.actFor(t.Repo)
	if err != nil {
		return err
	}
	// The pre-ready freshness gate, check 6: HEAD must be unchanged since ready.
	cfg, err := c.cfg.For(t.Repo)
	if err != nil {
		return err
	}
	if cfg.Gate.On && cfg.Gate.NoAmend && len(t.Heads) > 0 {
		readyHead := t.Heads[len(t.Heads)-1]
		if f := gate.CheckNoAmend(ctx, t.Worktree, readyHead); f != nil {
			return fmt.Errorf("%s: freshness gate failed: %s", t.ID, f.Error())
		}
	}
	moved := t.Review && t.BaseHead != "" && a.BaseHead(ctx, t) != t.BaseHead // since the reviewer's last round
	merge := a.Merge
	if t.PR != "" {
		merge = a.MergePR
	}
	var ce *act.CheckError
	err = merge(ctx, t)
	if moved {
		fmt.Fprintf(c.out, "%s: %s moved on since the last review\n", t.ID, t.Base)
	}
	if errors.As(err, &ce) {
		why := fmt.Sprintf("The check `%s` failed on your branch rebased on %s. Fix it, then say ready again.\n\n%s", ce.Cmd, t.Base, ce.Tail)
		if _, err := c.mutate(ctx, t.ID, func(t task.Task) (task.Task, error) { return t.Reject(why) }); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s: check failed, sent back to its worker\n%s\n", t.ID, ce.Tail)
		return nil
	}
	if errors.Is(err, act.ErrUnpublished) {
		return fmt.Errorf("%s %w. Open its conversation to settle those commits, or cancel", t.ID, err)
	}
	if errors.Is(err, act.ErrConflict) {
		why := fmt.Sprintf("Your branch conflicts with %s, which moved on: rebase on %s, resolve the conflicts, run the checks, then say ready again.", t.Base, t.Base)
		if _, err := c.mutate(ctx, t.ID, func(t task.Task) (task.Task, error) { return t.Reject(why) }); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s conflicts with %s: sent back to its worker to rebase\n", t.ID, t.Base)
		return nil
	}
	if err != nil {
		return err
	}
	_, err = c.mutate(ctx, t.ID, task.Task.Accept)
	return err
}

// checkPRs accepts ready tasks whose pull request checks passed and sends
// back those whose checks failed, in repos that merge on checks.
func (c *cmd) checkPRs(ctx context.Context, tasks []task.Task) error {
	var errs []error
	for _, t := range tasks {
		if t.State != task.Ready || t.PR == "" || t.Blocking() { // open must-fix findings: the person decides
			continue
		}
		a, err := c.actFor(t.Repo)
		if err != nil || a.Cfg.Merge != "checks" {
			errs = append(errs, err)
			continue
		}
		verdict, failed, err := a.Checks(ctx, t)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %v", t.ID, err))
		case verdict == "pass":
			errs = append(errs, c.acceptTask(ctx, t))
		case verdict == "fail":
			why := fmt.Sprintf("CI checks failed on the pull request: %s. Fix them.", strings.Join(failed, ", "))
			_, err := c.mutate(ctx, t.ID, func(t task.Task) (task.Task, error) { return t.Reject(why) })
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// view is a task as docket prints it: the stored task plus derived fields.
type view struct {
	task.Task
	NeedsYou  *string  `json:"needs_you"`
	WaitingOn []string `json:"waiting_on"` // ids of the unfinished tasks it waits for
}

// viewOf derives a task's view; all is every task of its repo.
func viewOf(t task.Task, all []task.Task) view {
	v := view{Task: t, WaitingOn: t.WaitingOn(all)}
	if n := t.NeedsYou(); n != "" {
		v.NeedsYou = &n
	}
	return v
}

func (c *cmd) show(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	all := fs.Bool("all", false, "")
	pos, err := parse(fs, args, 1, "<id>")
	if err != nil {
		return err
	}
	var t task.Task
	var tasks []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) error {
		if t, err = x.Get(pos[0]); err != nil {
			return err
		}
		tasks, err = x.List(t.Repo)
		return err
	}); err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(viewOf(t, tasks))
	}
	fmt.Fprintf(c.out, "%s  %s  %s\n", t.ID, t.State, t.Title)
	if n := t.NeedsYou(); n != "" {
		fmt.Fprintf(c.out, "needs you: %s\n", n)
	}
	if w := t.WaitingOn(tasks); len(w) > 0 {
		text, cancelled := waitTextCancelled(w, tasks)
		if cancelled {
			text += cancelledWayOut
		}
		fmt.Fprintln(c.out, text)
	}
	for _, kv := range [][2]string{{"source", t.Source}, {"bench_of", t.BenchOf}} {
		if kv[1] != "" {
			fmt.Fprintf(c.out, "%s: %s\n", kv[0], kv[1])
		}
	}
	if t.Agent != "" || t.Model != "" || t.Effort != "" {
		var parts []string
		for _, kv := range [][2]string{{"agent", t.Agent}, {"model", t.Model}, {"effort", t.Effort}} {
			if kv[1] != "" {
				parts = append(parts, kv[0]+": "+kv[1])
			}
		}
		fmt.Fprintln(c.out, strings.Join(parts, "  "))
	}
	for _, kv := range [][2]string{{"status", t.Status}, {"proof", t.Proof}, {"prompt", t.Prompt}} {
		if kv[1] != "" {
			fmt.Fprintf(c.out, "%s: %s\n", kv[0], kv[1])
		}
	}
	hidden := 0
	for _, f := range t.Findings {
		if f.State != task.FindingOpen && !*all {
			hidden++
			continue
		}
		fmt.Fprintf(c.out, "finding F%d r%d %s %s: %s\n", f.ID, f.Round, f.State, f.Level, f.Text)
		if f.Evidence != "" {
			fmt.Fprintf(c.out, "  evidence: %s\n", f.Evidence)
		}
	}
	if hidden > 0 {
		fmt.Fprintf(c.out, "(%d fixed or wontfix findings hidden: --all)\n", hidden)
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
	dir, hint := "", false // hint: not in git, so tasks only count if some live here
	if !*all {
		var err error
		if dir, err = repoDir(*repo); err != nil {
			return err
		}
		hint = *repo == "" && !*asJSON && !act.InGit(ctx, dir)
		dir = act.RepoRoot(ctx, dir)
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
			views = append(views, viewOf(t, tasks))
		}
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(views)
	}
	if hint && len(tasks) == 0 {
		fmt.Fprintln(c.out, "no repo here: use --repo DIR or --all")
		return nil
	}
	if !*all {
		fmt.Fprintf(c.out, "repo %s\n", dir)
	}
	for _, v := range views {
		fmt.Fprintf(c.out, "%-8s %-9s %s", v.ID, v.State, v.Title)
		if v.NeedsYou != nil {
			fmt.Fprintf(c.out, "  [needs you: %s]", *v.NeedsYou)
		}
		if v.Source != "" {
			fmt.Fprintf(c.out, "  [source: %s]", v.Source)
		}
		if v.IsReplay() {
			fmt.Fprintf(c.out, "  [replay of %s]", v.BenchOf)
		}
		if len(v.WaitingOn) > 0 {
			fmt.Fprintf(c.out, "  (%s)", waitText(v.WaitingOn, tasks))
		}
		fmt.Fprintln(c.out)
	}
	return nil
}

// agents lists the configured agents, the models the panel offers for each
// (with their tier when one is configured), whether each takes a reasoning
// effort, and the role defaults of the repo (--repo DIR, else here).
func (c *cmd) agents(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agents", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args, 0, "only --repo DIR and --json"); err != nil {
		return err
	}
	dir, err := repoDir(*repo)
	if err != nil {
		return err
	}
	dir = act.RepoRoot(ctx, dir)
	cfg, err := c.cfg.For(dir)
	if err != nil {
		return err
	}
	type agentView struct {
		Name     string            `json:"name"`
		Models   []string          `json:"models"`
		Model    bool              `json:"model"` // takes a model
		Efforts  []string          `json:"efforts"`
		Tiers    map[string]string `json:"tiers,omitempty"`    // model -> display-only label
		Provider string            `json:"provider,omitempty"` // models.dev provider id, for the catalog
	}
	type roleView struct {
		Agent  string            `json:"agent"`
		Model  string            `json:"model"`
		Effort string            `json:"effort"`
		Keys   map[string]string `json:"keys"` // field -> the setting key that changes it
	}
	names := make([]string, 0, len(c.cfg.Agents))
	for n := range c.cfg.Agents {
		names = append(names, n)
	}
	slices.Sort(names)
	// the cached catalog, when there is one: agents with a provider get a
	// price-derived tier per model. Read-only — docket agents never fetches,
	// and with no cache (or a corrupt one) the output is unchanged.
	cat, _ := catalog.LoadFile(catalog.CachePath(c.data))
	views := []agentView{}
	for _, n := range names {
		a := c.cfg.Agents[n]
		v := agentView{Name: n, Models: a.Models, Model: c.cfg.Takes(n, "{model}"), Efforts: []string{}, Provider: a.Provider, Tiers: map[string]string{}}
		if v.Models == nil {
			v.Models = []string{}
		}
		if c.cfg.Takes(n, "{effort}") {
			v.Efforts = config.Efforts
		}
		if a.Provider != "" && cat != nil {
			if p, ok := cat.Catalog[a.Provider]; ok {
				for _, m := range a.Models {
					if mm := p.Match(m); mm != nil {
						if label := catalog.TierLabel(*mm); label != "" {
							v.Tiers[m] = label // derived, display only
						}
					}
				}
			}
		}
		for m, t := range a.Tiers { // a hand-set tier wins over the derived one
			v.Tiers[m] = t
		}
		if len(v.Tiers) == 0 {
			v.Tiers = nil
		}
		views = append(views, v)
	}
	roles := []struct {
		name                 string
		agent, model, effort string
	}{
		{"worker", cfg.Worker.Agent, cfg.Worker.Model, cfg.Worker.Effort},
		{"review", cfg.Review.Agent, cfg.Review.Model, cfg.Review.Effort},
		{"captain", cfg.Captain.Agent, cfg.Captain.Model, cfg.Captain.Effort},
	}
	roleViews := map[string]roleView{}
	for _, r := range roles {
		roleViews[r.name] = roleView{Agent: r.agent, Model: r.model, Effort: r.effort,
			Keys: map[string]string{"agent": r.name + ".agent", "model": r.name + ".model", "effort": r.name + ".effort"}}
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(struct {
			Agents []agentView         `json:"agents"`
			Roles  map[string]roleView `json:"roles"`
		}{views, roleViews})
	}
	for _, v := range views {
		labeled := make([]string, len(v.Models))
		for i, m := range v.Models {
			if t := v.Tiers[m]; t != "" {
				labeled[i] = m + " (" + t + ")"
			} else {
				labeled[i] = m
			}
		}
		effort := "no"
		if len(v.Efforts) > 0 {
			effort = "yes"
		}
		line := fmt.Sprintf("%-8s models: %s  effort: %s", v.Name, strings.Join(labeled, ", "), effort)
		if v.Provider != "" {
			line += "  provider: " + v.Provider
		}
		fmt.Fprintln(c.out, line)
	}
	fmt.Fprintf(c.out, "roles for %s:\n", dir)
	for _, r := range roles {
		fmt.Fprintf(c.out, "  %-8s %s  (%s.agent, %s.model, %s.effort)\n",
			r.name, strings.Join([]string{r.agent, r.model, r.effort}, "·"), r.name, r.name, r.name)
	}
	return nil
}

// notifyCmd tells the person something through notify.command.
func (c *cmd) notifyCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("notify", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	pos, err := parse(fs, args, 1, `"<one line>"`)
	if err != nil {
		return err
	}
	dir := c.getenv("DOCKET_REPO")
	if dir == "" || *repo != "" {
		if dir, err = c.repoRoot(ctx, *repo); err != nil {
			return err
		}
	}
	a, err := c.actFor(dir)
	if err != nil {
		return err
	}
	return a.Notify(ctx, filepath.Base(dir)+": needs you", oneLine(pos[0]))
}

// eventTargets are the values an event's To takes: every state a task moves
// into, plus the "idle" and "pr-merged"/"pr-newer"/"pr-closed" pseudo-transitions that tick records,
// and "automation" for a failed [automations] command.
var eventTargets = []string{"queued", "running", "review", "ready", "done", "failed", "cancelled", "idle", "pr-merged", "pr-newer", "pr-closed", "automation"}

// events prints the repo's transitions, one line each: task, from → to, round,
// reason. With --follow it prints only the ones to come, until stopped.
func (c *cmd) events(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	follow := fs.Bool("follow", false, "")
	only := fs.String("only", "", "")
	if _, err := parse(fs, args, 0, "only --repo DIR, --follow and --only STATE[,STATE]"); err != nil {
		return err
	}
	var targets []string
	for _, s := range strings.Split(*only, ",") {
		if s == "" {
			continue
		}
		if !slices.Contains(eventTargets, s) {
			return usagef("events: --only %q: not a transition target (%s)", s, strings.Join(eventTargets, ", "))
		}
		targets = append(targets, s)
	}
	dir, err := c.repoRoot(ctx, *repo)
	if err != nil {
		return err
	}
	after := 0
	if *follow { // from now on: a Monitor must not replay history
		if err := c.st.Do(ctx, func(x *store.Tx) (err error) { after, err = x.LastEvent(dir); return err }); err != nil {
			return err
		}
	}
	for {
		var evs []task.Event
		if err := c.st.Do(ctx, func(x *store.Tx) (err error) { evs, err = x.Events(dir, after); return err }); err != nil {
			return err
		}
		for _, e := range evs {
			after = e.ID
			if len(targets) > 0 && !slices.Contains(targets, e.To) {
				continue
			}
			fmt.Fprintf(c.out, "%s %s %s→%s r%d %s\n", e.At, e.Task, e.From, e.To, e.Round, e.Reason)
		}
		if !*follow {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}
