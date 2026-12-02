package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DnzzL/herdr-docket/internal/act"
	"github.com/DnzzL/herdr-docket/internal/store"
	"github.com/DnzzL/herdr-docket/internal/task"
)

// pilotView is a repo's autopilot as docket prints it.
type pilotView struct {
	Repo string `json:"repo"`
	// Unresolved is why no repo could be picked from the terminals (the
	// captain and "on" refuse); Repo is then the folder asked for.
	Unresolved string `json:"unresolved,omitempty"`
	task.Pilot
}

// captain starts the repo's captain unless it runs, and prints its terminal.
func (c *cmd) captain(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("captain", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	space := fs.String("space", "", "")
	claim := fs.String("claim", "", "")
	var hints multi
	fs.Var(&hints, "hint", "")
	focus := fs.String("focus", "", "")
	if _, err := parse(fs, args, 0, "only --repo DIR, --space ID, --claim ID, --hint DIR and --focus DIR"); err != nil {
		return err
	}
	dir, err := c.repoRoot(ctx, *repo)
	if err != nil {
		return err
	}
	if dir, err = c.resolveRepo(ctx, dir, hints, *focus); err != nil {
		return err
	}
	addr, err := c.ensureCaptain(ctx, dir, *space, *claim)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, addr)
	return nil
}

// ensureCaptain returns the live captain of repo in herdr space, starting one
// if none runs. Each space keeps its own; no space ("") is the repo's captain.
// claim names the space the captain from before spaces runs in (the panel
// sees it): that space adopts it, if no space has it yet.
func (c *cmd) ensureCaptain(ctx context.Context, repo, space, claim string) (string, error) {
	a, err := c.actFor(repo)
	if err != nil {
		return "", err
	}
	var p task.Pilot
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { p, err = x.Pilot(repo); return err }); err != nil {
		return "", err
	}
	known := p.Captain
	if space != "" {
		if claim != "" && p.Captain != "" && p.Captains[claim] == "" && !slices.Contains(mapValues(p.Captains), p.Captain) {
			if err := c.recordCaptain(ctx, repo, claim, p.Captain, false); err != nil {
				return "", err
			}
			if p.Captains == nil {
				p.Captains = map[string]string{}
			}
			p.Captains[claim] = p.Captain
		}
		known = p.Captains[space]
	}
	if known != "" {
		alive, err := a.Alive(ctx, known)
		if err != nil {
			return "", err
		}
		if alive {
			return known, c.recordCaptain(ctx, repo, space, known, false)
		}
	}
	addr, err := a.StartCaptain(ctx, repo, space, task.Prefix(filepath.Base(repo)), "")
	if err != nil {
		return "", err
	}
	return addr, c.recordCaptain(ctx, repo, space, addr, true)
}

// recordCaptain remembers addr as the captain of space, and as the repo's own
// (the one autopilot wakes) when that is empty or, with no space, replaced.
func (c *cmd) recordCaptain(ctx context.Context, repo, space, addr string, started bool) error {
	return c.st.Do(ctx, func(x *store.Tx) error {
		p, err := x.Pilot(repo)
		if err != nil {
			return err
		}
		if space != "" {
			if p.Captains == nil {
				p.Captains = map[string]string{}
			}
			p.Captains[space] = addr
		}
		if p.Captain == "" || (space == "" && started) {
			p.Captain = addr
		}
		return x.PutPilot(repo, p)
	})
}

func mapValues(m map[string]string) []string {
	var v []string
	for _, x := range m {
		v = append(v, x)
	}
	return v
}

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// resolveRepo is the folder a captain runs in: the project is where the person
// is, the space folder (dir) only a default. In order:
//  1. the focused tab's terminal (focus), mapped to its repo root;
//  2. else the space's other terminals (hints): one distinct root wins, several
//     are refused, listed;
//  3. else dir, if usable (not ~);
//  4. else an error saying what to do.
//
// A root is a repo root (a worktree maps to its main repo), ~ dropped; a folder
// outside git that is not ~ is a root itself. Callers with no terminals (a wake,
// a pilot already keyed to a repo) pass none and get dir back.
func (c *cmd) resolveRepo(ctx context.Context, dir string, hints []string, focus string) (string, error) {
	home, _ := os.UserHomeDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	root := func(h string) string {
		h, err := repoDir(h)
		if err != nil {
			return ""
		}
		if r := act.RepoRoot(ctx, h); r != home {
			return r
		}
		return ""
	}
	if focus != "" {
		if r := root(focus); r != "" {
			return r, nil
		}
	}
	var found []string
	for _, h := range hints {
		if r := root(h); r != "" && !slices.Contains(found, r) {
			found = append(found, r)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		return "", fmt.Errorf("this space's terminals are in several projects (%s): focus the tab of the one you want, then retry", strings.Join(found, ", "))
	case dir != "" && dir != home:
		return dir, nil
	}
	return "", errors.New("this space's folder is ~, not a repo, and none of its terminals is in a project: cd into the project in a tab of this space, then retry")
}

func (c *cmd) repoRoot(ctx context.Context, repo string) (string, error) {
	dir, err := repoDir(repo)
	if err != nil {
		return "", err
	}
	return act.RepoRoot(ctx, dir), nil
}

// autopilot shows, switches or notes on a repo's autopilot.
func (c *cmd) autopilot(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("autopilot", flag.ContinueOnError)
	repo := fs.String("repo", "", "")
	var hints multi
	fs.Var(&hints, "hint", "")
	focus := fs.String("focus", "", "")
	every := fs.String("every", "", "")
	direction := fs.String("direction", "", "")
	asJSON := fs.Bool("json", false, "")
	fs.SetOutput(io.Discard)
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return usagef("autopilot: %v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	verb := ""
	if len(pos) > 0 {
		verb = pos[0]
	}
	if verb == "note" {
		if len(pos) != 2 {
			return usagef(`autopilot note "<progress>"`)
		}
		return c.pilotNote(ctx, pos[1])
	}
	if len(pos) > 1 || (verb != "" && verb != "on" && verb != "off") {
		return usagef("autopilot [on|off|note]")
	}
	if *every != "" {
		if d, err := time.ParseDuration(*every); err != nil || d <= 0 {
			return usagef("autopilot: --every %q is not a duration like 60m", *every)
		}
	}
	dir, err := c.repoRoot(ctx, *repo)
	if err != nil {
		return err
	}
	unresolved := ""
	if r, err := c.resolveRepo(ctx, dir, hints, *focus); err == nil {
		dir = r
	} else if verb == "on" {
		return err
	} else {
		unresolved = err.Error() // show and off still reach a pilot keyed to dir
	}
	var p task.Pilot
	err = c.st.Do(ctx, func(x *store.Tx) error {
		if p, err = x.Pilot(dir); err != nil {
			return err
		}
		switch verb {
		case "on":
			p.On = true
		case "off":
			p.On = false
		}
		if *every != "" {
			p.Every = *every
		}
		if *direction != "" {
			p.Direction = oneLine(*direction)
		}
		if verb == "" && *every == "" && *direction == "" {
			return nil
		}
		return x.PutPilot(dir, p)
	})
	if err != nil {
		return err
	}
	if p.Every == "" {
		cfg, err := c.cfg.For(dir)
		if err != nil {
			return err
		}
		p.Every = cfg.Autopilot.Every
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(pilotView{Repo: dir, Unresolved: unresolved, Pilot: p})
	}
	state := "off"
	if p.On {
		state = "on, every " + p.Every
	}
	fmt.Fprintf(c.out, "autopilot %s\n", state)
	for _, kv := range [][2]string{{"direction", p.Direction}, {"captain", p.Captain}, {"last wake", p.LastWake}, {"progress", p.Progress}} {
		if kv[1] != "" {
			fmt.Fprintf(c.out, "%s: %s\n", kv[0], kv[1])
		}
	}
	return nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (c *cmd) pilotNote(ctx context.Context, note string) error {
	repo := c.getenv("DOCKET_REPO")
	if repo == "" || c.getenv("DOCKET_ROLE") != "captain" {
		return fmt.Errorf("only a captain can note progress (DOCKET_REPO and DOCKET_ROLE=captain)")
	}
	return c.st.Do(ctx, func(x *store.Tx) error {
		p, err := x.Pilot(repo)
		if err != nil {
			return err
		}
		p.Progress = note
		return x.PutPilot(repo, p)
	})
}

// markWake records why repo's autopilot should wake, when it is on.
func (c *cmd) markWake(ctx context.Context, repo, why string) {
	err := c.st.Do(ctx, func(x *store.Tx) error {
		p, err := x.Pilot(repo)
		if err != nil || !p.On || slices.Contains(p.Pending, why) {
			return err
		}
		p.Pending = append(p.Pending, why)
		return x.PutPilot(repo, p)
	})
	if err != nil {
		fmt.Fprintf(c.warn, "docket: autopilot %s: %v\n", repo, err)
	}
}

// wakePilots wakes each autopilot that is due: on its schedule, or for the
// events it has pending. A busy captain gets the wake once it is idle.
func (c *cmd) wakePilots(ctx context.Context) error {
	var pilots map[string]task.Pilot
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { pilots, err = x.Pilots(); return err }); err != nil {
		return err
	}
	var errs []error
	for repo, p := range pilots {
		if err := c.wake(ctx, repo, p); err != nil {
			errs = append(errs, fmt.Errorf("autopilot %s: %v", repo, err))
		}
	}
	return errors.Join(errs...)
}

func (c *cmd) wake(ctx context.Context, repo string, p task.Pilot) error {
	if _, err := c.resolveRepo(ctx, repo, nil, ""); err != nil { // a stale pilot keyed to ~
		return err
	}
	cfg, err := c.cfg.For(repo)
	if err != nil {
		return err
	}
	every := p.Every
	if every == "" {
		every = cfg.Autopilot.Every
	}
	period, err := time.ParseDuration(every)
	if err != nil {
		return err
	}
	reasons := p.Pending
	if len(reasons) == 0 {
		last, err := time.Parse(time.RFC3339, p.LastWake)
		switch {
		case p.LastWake == "" || err != nil:
			reasons = []string{"autopilot on"}
		case time.Since(last) >= period:
			reasons = []string{"schedule"}
		default:
			return nil // not due
		}
	}
	a, err := c.actFor(repo)
	if err != nil {
		return err
	}
	var tasks []task.Task
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { tasks, err = x.List(repo); return err }); err != nil {
		return err
	}
	note := wakeNote(reasons, p, tasks, cfg.Autopilot.Rules)

	alive, busy := false, false
	if p.Captain != "" {
		if alive, busy, err = a.State(ctx, p.Captain); err != nil {
			return err
		}
	}
	captain := p.Captain
	switch {
	case alive && busy:
		return c.st.Do(ctx, func(x *store.Tx) error { // keep it for when it's idle
			q, err := x.Pilot(repo)
			if err != nil {
				return err
			}
			for _, r := range reasons {
				if !slices.Contains(q.Pending, r) {
					q.Pending = append(q.Pending, r)
				}
			}
			return x.PutPilot(repo, q)
		})
	case alive:
		if err := a.Send(ctx, captain, note); err != nil {
			return err
		}
	default:
		if captain, err = a.StartCaptain(ctx, repo, "", task.Prefix(filepath.Base(repo)), note); err != nil {
			return err
		}
	}
	return c.st.Do(ctx, func(x *store.Tx) error {
		q, err := x.Pilot(repo)
		if err != nil {
			return err
		}
		q.Captain = captain
		q.LastWake = x.Now()
		q.Pending = slices.DeleteFunc(q.Pending, func(r string) bool { return slices.Contains(reasons, r) })
		return x.PutPilot(repo, q)
	})
}

// wakeNote is what the captain reads on a wake.
func wakeNote(reasons []string, p task.Pilot, tasks []task.Task, rules string) string {
	count := map[task.State]int{}
	var waiting []string
	for _, t := range tasks {
		count[t.State]++
		if n := t.NeedsYou(); n != "" {
			waiting = append(waiting, t.ID+" "+string(t.State))
		}
	}
	dir := p.Direction
	if dir == "" {
		dir = "none set: work out what matters most from the project"
	}
	who := "nobody"
	if len(waiting) > 0 {
		who = strings.Join(waiting, ", ")
	}
	progress := p.Progress
	if progress == "" {
		progress = "none yet"
	}
	return fmt.Sprintf(`Autopilot wake: %s.
Direction: %s
Queue: %d running, %d in review, %d queued, %d to do.
Waiting on the person: %s.
Your last note: %s
Rules:
%s`, strings.Join(reasons, ", "), dir,
		count[task.Running], count[task.Review], count[task.Queued], count[task.Todo], who, progress, rules)
}

// captainRow is one repo's captain as `docket captains` prints it.
type captainRow struct {
	Repo      string            `json:"repo"`
	Captain   string            `json:"captain"`
	State     string            `json:"state"` // working, blocked, idle, dead, none, unknown
	Spaces    map[string]string `json:"spaces"`
	Autopilot bool              `json:"autopilot"`
}

// captains lists every repo that has tasks or a pilot, with the state of the
// captain autopilot wakes. It only reads: nothing is started.
func (c *cmd) captains(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("captains", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args, 0, "no positional arguments"); err != nil {
		return err
	}
	var tasks []task.Task
	var pilots map[string]task.Pilot
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) {
		if tasks, err = x.List(""); err != nil {
			return err
		}
		pilots, err = x.AllPilots()
		return err
	}); err != nil {
		return err
	}
	// One row per real folder: a symlinked path and its target are one repo.
	real := func(r string) string {
		if p, err := filepath.EvalSymlinks(r); err == nil {
			return p
		}
		return r
	}
	repos := map[string]string{} // real path → the path to show
	for _, t := range tasks {
		repos[real(t.Repo)] = t.Repo
	}
	pil := map[string]task.Pilot{}
	for r, p := range pilots {
		repos[real(r)], pil[real(r)] = r, p
	}
	rows := []captainRow{}
	for _, key := range slices.Sorted(maps.Keys(repos)) {
		repo, p := repos[key], pil[key]
		row := captainRow{Repo: repo, Captain: p.Captain, State: "none", Spaces: p.Captains, Autopilot: p.On}
		if p.Captain != "" {
			row.State = "unknown"
			if a, err := c.actFor(repo); err == nil {
				if alive, agent, err := a.Agent(ctx, p.Captain); err == nil {
					switch {
					case !alive:
						row.State = "dead"
					case agent == "working" || agent == "blocked":
						row.State = agent
					default:
						row.State = "idle"
					}
				}
			}
		}
		rows = append(rows, row)
	}
	if *asJSON {
		return json.NewEncoder(c.out).Encode(rows)
	}
	for _, r := range rows {
		fmt.Fprintf(c.out, "%-8s %-4s %s\n", r.State, r.Captain, r.Repo)
	}
	return nil
}
