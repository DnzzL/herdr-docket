package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DnzzL/herdr-docket/internal/act"
	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/store"
	"github.com/DnzzL/herdr-docket/internal/task"
)

// replay re-runs a past task from its starting point, so the person can
// compare agents and models on real past work. It pins a local branch
// docket/replay/<id>-<n> at the commit the original started from (the merge
// base of its branch and its base while the branch exists, else its last
// recorded base head, else the base tip now), then adds a task on that pin:
// BenchOf set, pr off (it never pushes), never merged (accept refuses it).
// The original task is never modified.
func (c *cmd) replay(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	agent := fs.String("agent", "", "")
	model := fs.String("model", "", "")
	effort := fs.String("effort", "", "")
	start := fs.String("start", string(task.Manual), "")
	title := fs.String("title", "", "")
	pos, err := parse(fs, args, 1, "<id>")
	if err != nil {
		return err
	}
	s := task.Start(*start)
	if !s.Valid() {
		return usagef("replay: --start is manual, next or auto, not %q", *start)
	}
	if *effort != "" && !slices.Contains(config.Efforts, *effort) {
		return usagef("replay: --effort is one of %v, not %q", config.Efforts, *effort)
	}
	var orig task.Task
	var tasks []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) {
		if orig, err = x.Get(pos[0]); err != nil {
			return err
		}
		tasks, err = x.List(orig.Repo)
		return err
	}); err != nil {
		return err
	}
	dir := orig.Repo
	cfg, err := c.cfg.For(dir)
	if err != nil {
		return err
	}
	if *agent != "" {
		if _, err := cfg.Argv(*agent, "", ""); err != nil {
			return usagef("replay: --agent %s: %v", *agent, err)
		}
	}
	forAgent := *agent
	if forAgent == "" {
		forAgent = cfg.Worker.Agent
	}
	if err := cfg.Unused(forAgent, *model, *effort); err != nil {
		return usagef("replay: %v", err)
	}
	if !act.InGit(ctx, dir) {
		return fmt.Errorf("replay: %s is not a git repo: a replay pins a commit", dir)
	}
	a, err := c.actFor(dir)
	if err != nil {
		return err
	}
	sha, err := a.ReplayStart(ctx, orig)
	if err != nil {
		return fmt.Errorf("replay: %s: %v", orig.ID, err)
	}
	// the pin branch, past the replays already recorded and any leftover one
	n := 1
	for _, t := range tasks {
		if t.BenchOf == orig.ID {
			n++
		}
	}
	pin := fmt.Sprintf("docket/replay/%s-%d", orig.ID, n)
	for a.HasBranch(ctx, dir, pin) {
		n++
		pin = fmt.Sprintf("docket/replay/%s-%d", orig.ID, n)
	}
	if err := a.PinBranch(ctx, dir, pin, sha); err != nil {
		return fmt.Errorf("replay: pin %s at %s: %v", pin, sha, err)
	}
	// agent/model/effort from the flags, else the config's worker defaults —
	// but only what the agent's command can take: Argv refuses the rest
	who := config.Role{Agent: *agent, Model: *model, Effort: *effort}
	if who.Agent == "" {
		who.Agent = cfg.Worker.Agent
	}
	if who.Model == "" && cfg.Takes(who.Agent, "{model}") {
		who.Model = cfg.Worker.Model
	}
	if who.Effort == "" && cfg.Takes(who.Agent, "{effort}") {
		who.Effort = cfg.Worker.Effort
	}
	t := task.Task{
		BenchOf: orig.ID,
		Repo:    dir, Title: "replay: " + orig.Title, Prompt: orig.Prompt,
		State: task.Todo, Start: s, Base: pin, // pr off: a replay never pushes
		Agent: who.Agent, Model: who.Model, Effort: who.Effort,
		Review: cfg.Review.On, Rounds: cfg.Review.Rounds,
	}
	if *title != "" {
		t.Title = *title
	}
	for _, l := range cfg.Review.MustFix {
		t.MustFix = append(t.MustFix, task.Level(l))
	}
	if s != task.Manual {
		t.State = task.Queued
	}
	var started []change
	err = c.st.Do(ctx, func(x *store.Tx) error {
		var err error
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

// replays lists the original task and every replay of it (BenchOf == id), one
// per line: id, agent·model·effort, state, round, open-findings count, created.
// It only reads.
func (c *cmd) replays(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("replays", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args, 1, "<id>")
	if err != nil {
		return err
	}
	var orig task.Task
	var tasks []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) {
		if orig, err = x.Get(pos[0]); err != nil {
			return err
		}
		tasks, err = x.List(orig.Repo)
		return err
	}); err != nil {
		return err
	}
	list := []task.Task{orig}
	for _, t := range tasks {
		if t.BenchOf == orig.ID {
			list = append(list, t)
		}
	}
	if *asJSON {
		views := make([]view, 0, len(list))
		for _, t := range list {
			views = append(views, viewOf(t, tasks))
		}
		return json.NewEncoder(c.out).Encode(views)
	}
	for _, t := range list {
		fmt.Fprintf(c.out, "%s  %s  %s  r%d  %d open  %s\n",
			t.ID, who(t), t.State, t.Round, len(t.OpenFindings()), t.Created)
	}
	return nil
}

// who is the task's agent·model·effort ("-" when none is set).
func who(t task.Task) string {
	if t.Agent == "" && t.Model == "" && t.Effort == "" {
		return "-"
	}
	return strings.Join([]string{t.Agent, t.Model, t.Effort}, "·")
}
