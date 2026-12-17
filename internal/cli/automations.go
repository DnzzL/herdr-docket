package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DnzzL/herdr-docket/internal/act"
	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/store"
	"github.com/DnzzL/herdr-docket/internal/task"
)

// automationTimeout caps one automation's command on a tick.
const automationTimeout = 60 * time.Second

// automationSource is the Source of the tasks an automation creates:
// "automation:<name>/<id>". Names match ^[a-z0-9][a-z0-9_-]*$ (config
// validate) and ids hold no '/' or TAB (parseFeed), so the Source has exactly
// one '/' and no two automations can build the same one.
func automationSource(name, id string) string { return "automation:" + name + "/" + id }

// runAutomations runs every configured automation whose repo exists on this
// machine, in name order. Each command lists external work items; every item no
// task of that repo has yet becomes a task of the repo, through the same path
// docket add uses. A failing command is recorded (an event and a notify) and
// does not stop the others or the tick.
func (c *cmd) runAutomations(ctx context.Context) error {
	if len(c.cfg.Automations) == 0 {
		return nil
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(c.cfg.Automations)) {
		if err := c.runAutomation(ctx, name, c.cfg.Automations[name]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c *cmd) runAutomation(ctx context.Context, name string, a config.Automation) error {
	if fi, err := os.Stat(a.Repo); err != nil || !fi.IsDir() {
		return nil // its repo is not on this machine: nothing to do
	}
	cctx, cancel := context.WithTimeout(ctx, automationTimeout)
	defer cancel()
	out, err := act.RunShell(cctx, a.Repo, a.Command)
	if err != nil {
		c.failAutomation(ctx, name, a, err)
		return nil // recorded as an event and a notify; tick goes on
	}
	items := parseFeed(out)
	if len(items) == 0 {
		return nil
	}
	cfg, err := c.cfg.For(a.Repo)
	if err != nil {
		return err
	}
	var started []change
	err = c.st.Do(ctx, func(x *store.Tx) error {
		tasks, err := x.List(a.Repo)
		if err != nil {
			return err
		}
		have := map[string]bool{} // the automation's items already tasked
		for _, t := range tasks {
			// Names hold no '/' (config validate), so this prefix matches
			// exactly this automation's Sources; a stored Source that is
			// not "automation:<name>/<id>" simply never matches.
			if strings.HasPrefix(t.Source, "automation:"+name+"/") {
				have[t.Source] = true
			}
		}
		for _, it := range items {
			src := automationSource(name, it.id)
			if have[src] {
				continue
			}
			t := task.Task{
				Repo: a.Repo, Title: it.title, Prompt: feedPrompt(a.Prompt, it),
				State: task.Todo, Start: task.Start(a.Start), Agent: a.Agent, Model: a.Model,
				Review: cfg.Review.On, Rounds: cfg.Review.Rounds, Source: src,
			}
			for _, l := range cfg.Review.MustFix {
				t.MustFix = append(t.MustFix, task.Level(l))
			}
			if t.Start != task.Manual {
				t.State = task.Queued
			}
			if t, err = x.Add(task.Prefix(filepath.Base(a.Repo)), t); err != nil {
				return err
			}
			have[src] = true
		}
		started, err = c.fill(x, a.Repo)
		return err
	})
	if err != nil {
		return err
	}
	return c.apply(ctx, started)
}

// failAutomation records a failing automation command: an event to
// "automation" on its repo, with the name and the error, and a notify to the
// person. Both are reported on failure, never fatal.
func (c *cmd) failAutomation(ctx context.Context, name string, a config.Automation, err error) {
	reason := oneLine(name + ": " + err.Error())
	if e := c.st.Do(ctx, func(x *store.Tx) error {
		return x.AddEvent(task.Event{Repo: a.Repo, To: "automation", Reason: reason})
	}); e != nil {
		fmt.Fprintf(c.warn, "docket: automation %s: event: %v\n", name, e)
	}
	fmt.Fprintf(c.warn, "docket: automation %s: %s\n", name, reason)
	if ac, aerr := c.actFor(a.Repo); aerr == nil {
		if nerr := ac.Notify(ctx, "automation "+name, "command failed: "+reason); nerr != nil {
			fmt.Fprintf(c.warn, "docket: automation %s: %v\n", name, nerr)
		}
	}
}

// feedItem is one line of an automation command's stdout.
type feedItem struct{ id, title string }

// parseFeed reads an automation command's stdout: one item per line,
// "<id>\t<title>". Blank and malformed lines are skipped. A line is malformed
// when it does not hold exactly one TAB, when the id or the title is empty,
// or when the id contains '/' or TAB: the Source built from an item is
// "automation:<name>/<id>", and such an id would make it collide with another
// automation's, so the line never yields an item.
func parseFeed(out string) []feedItem {
	var items []feedItem
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 2 { // no TAB, or more than one: the id would hold a TAB
			continue
		}
		id, title := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
		if id == "" || title == "" || strings.ContainsAny(id, "/\t") {
			continue
		}
		items = append(items, feedItem{id: id, title: title})
	}
	return items
}

// feedPrompt is the automation's prompt with the item's {id} and {title}.
func feedPrompt(tmpl string, it feedItem) string {
	p := strings.ReplaceAll(tmpl, "{id}", it.id)
	return strings.ReplaceAll(p, "{title}", it.title)
}

// automationView is one configured automation as docket prints it.
type automationView struct {
	Name  string `json:"name"`
	Repo  string `json:"repo"`
	Start string `json:"start"`
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
	Tasks int    `json:"tasks"` // tasks whose Source starts with "automation:<name>/"
}

// automations lists the configured inbound automations and, per automation,
// how many tasks it created. It only reads.
func (c *cmd) automations(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("automations", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args, 0, "only --repo DIR and --json"); err != nil {
		return err
	}
	filter := ""
	if *repo != "" {
		dir, err := c.repoRoot(ctx, *repo)
		if err != nil {
			return err
		}
		filter = dir
	}
	var tasks []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { tasks, err = x.List(""); return err }); err != nil {
		return err
	}
	views := []automationView{}
	for _, name := range slices.Sorted(maps.Keys(c.cfg.Automations)) {
		a := c.cfg.Automations[name]
		if filter != "" && a.Repo != filter {
			continue
		}
		v := automationView{Name: name, Repo: a.Repo, Start: a.Start, Agent: a.Agent, Model: a.Model}
		prefix := "automation:" + name + "/" // exact per automation: names hold no '/'
		for _, t := range tasks {
			if strings.HasPrefix(t.Source, prefix) {
				v.Tasks++
			}
		}
		views = append(views, v)
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(views)
	}
	for _, v := range views {
		fmt.Fprintf(c.out, "%s  repo %s  start %s", v.Name, v.Repo, v.Start)
		if v.Agent != "" {
			fmt.Fprintf(c.out, "  agent %s", v.Agent)
		}
		if v.Model != "" {
			fmt.Fprintf(c.out, "  model %s", v.Model)
		}
		fmt.Fprintf(c.out, "  tasks %d\n", v.Tasks)
	}
	return nil
}
