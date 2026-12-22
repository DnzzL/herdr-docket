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
	Repo  string `json:"repo"`
	Space string `json:"space,omitempty"`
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
	fresh := fs.Bool("fresh", false, "")
	if _, err := parse(fs, args, 0, "only --repo DIR, --space ID, --claim ID, --hint DIR, --focus DIR and --fresh"); err != nil {
		return err
	}
	dir, err := c.repoRoot(ctx, *repo)
	if err != nil {
		return err
	}
	if dir, err = c.resolveRepo(ctx, dir, hints, *focus); err != nil {
		return err
	}
	note := ""
	if *fresh {
		if err := c.retireCaptain(ctx, dir, *space); err != nil {
			return err
		}
		note = "You are a fresh captain: the previous one's chat is gone. The queue is in docket ls; ask the person what is pending."
	}
	addr, err := c.ensureCaptain(ctx, dir, *space, *claim, note)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, addr)
	return nil
}

// ensureCaptain returns the live captain of repo in herdr space, starting one
// if none runs. Each space owns its own (ADR 0009); no space ("") is the
// repo-level one. A space with none first adopts the live captain of its repo
// that no other space holds.
// retireCaptain ends the live captain of repo in space, if any, and forgets
// it, keeping the autopilot setting: the next ensureCaptain starts a fresh one.
func (c *cmd) retireCaptain(ctx context.Context, repo, space string) error {
	a, err := c.actFor(repo)
	if err != nil {
		return err
	}
	key := store.PilotKey(repo, space)
	var old string
	if err := c.st.Do(ctx, func(x *store.Tx) error {
		p, err := x.Pilot(key)
		if err != nil || p.Captain == "" {
			return err
		}
		old, p.Captain = p.Captain, ""
		return x.PutPilot(key, p)
	}); err != nil {
		return err
	}
	_ = a.Kill(ctx, old) // after the write: run from the captain itself, this ends the caller; best effort
	return nil
}

func (c *cmd) ensureCaptain(ctx context.Context, repo, space, claim, note string) (string, error) {
	a, err := c.actFor(repo)
	if err != nil {
		return "", err
	}
	key := store.PilotKey(repo, space)
	var own task.Pilot
	if err := c.st.Do(ctx, func(x *store.Tx) (err error) { own, err = x.Pilot(key); return err }); err != nil {
		return "", err
	}
	if own.Captain != "" {
		alive, err := a.Alive(ctx, own.Captain)
		if err != nil {
			return "", err
		}
		if alive {
			return own.Captain, nil
		}
	}
	if space != "" {
		if addr, ok, err := c.adoptCaptain(ctx, a, repo, space, claim); err != nil || ok {
			return addr, err
		}
	}
	addr, err := a.StartCaptain(ctx, repo, space, task.Prefix(filepath.Base(repo)), note)
	if err != nil {
		return "", err
	}
	return addr, c.st.Do(ctx, func(x *store.Tx) error {
		p, err := x.Pilot(key)
		if err != nil {
			return err
		}
		p.Captain = addr
		return x.PutPilot(key, p)
	})
}

// adoptCaptain gives space a live captain of repo that was not its own yet: the
// one the repo-level record kept for it, else the repo's first one, unless
// another space holds it or claim reserves it for another space. The autopilot setting moves with the repo's first
// captain and the repo-level record goes off, so nothing wakes twice.
func (c *cmd) adoptCaptain(ctx context.Context, a act.Act, repo, space, claim string) (string, bool, error) {
	var legacy task.Pilot
	held := map[string]bool{} // captains of other spaces of this repo
	if err := c.st.Do(ctx, func(x *store.Tx) error {
		all, err := x.AllPilots()
		if err != nil {
			return err
		}
		legacy = all[repo]
		for k, p := range all {
			if r, sp := store.SplitPilotKey(k); r == repo && sp != "" && sp != space && p.Captain != "" {
				held[p.Captain] = true
			}
		}
		return nil
	}); err != nil {
		return "", false, err
	}
	for sp, addr := range legacy.Captains {
		if sp != space {
			held[addr] = true
		}
	}
	cands := []string{legacy.Captains[space]}
	if claim == "" || claim == space { // claim reserves the repo's first for another space
		cands = append(cands, legacy.Captain)
	}
	for _, cand := range cands {
		if cand == "" || (held[cand] && cand != legacy.Captains[space]) {
			continue
		}
		alive, err := a.Alive(ctx, cand)
		if err != nil {
			return "", false, err
		}
		if !alive {
			continue
		}
		return cand, true, c.st.Do(ctx, func(x *store.Tx) error {
			old, err := x.Pilot(repo)
			if err != nil {
				return err
			}
			own, err := x.Pilot(store.PilotKey(repo, space))
			if err != nil {
				return err
			}
			own.Captain = cand
			if cand == old.Captain {
				own.On, own.Every, own.Direction = old.On, old.Every, old.Direction
				own.LastWake, own.Progress, own.Pending = old.LastWake, old.Progress, old.Pending
				old.Captain, old.On, old.Pending = "", false, nil
			}
			delete(old.Captains, space)
			if err := x.PutPilot(repo, old); err != nil {
				return err
			}
			return x.PutPilot(store.PilotKey(repo, space), own)
		})
	}
	return "", false, nil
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
	space := fs.String("space", "", "")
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
	key := store.PilotKey(dir, *space)
	err = c.st.Do(ctx, func(x *store.Tx) error {
		if p, err = x.Pilot(key); err != nil {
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
		if *space != "" && verb != "" { // a space's switch supersedes the legacy repo-level one
			old, err := x.Pilot(dir)
			if err != nil {
				return err
			}
			if old.On || len(old.Pending) > 0 {
				old.On, old.Pending = false, nil
				if err := x.PutPilot(dir, old); err != nil {
					return err
				}
			}
		}
		return x.PutPilot(key, p)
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
		return json.NewEncoder(c.out).Encode(pilotView{Repo: dir, Space: *space, Unresolved: unresolved, Pilot: p})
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
	key := store.PilotKey(repo, c.getenv("DOCKET_SPACE"))
	return c.st.Do(ctx, func(x *store.Tx) error {
		p, err := x.Pilot(key)
		if err != nil {
			return err
		}
		p.Progress = note
		return x.PutPilot(key, p)
	})
}

// markWake records why every autopilot of repo (its spaces' too) should wake,
// when it is on.
func (c *cmd) markWake(ctx context.Context, repo, why string) {
	err := c.st.Do(ctx, func(x *store.Tx) error {
		all, err := x.Pilots()
		if err != nil {
			return err
		}
		for key, p := range all {
			if r, _ := store.SplitPilotKey(key); r != repo || slices.Contains(p.Pending, why) {
				continue
			}
			p.Pending = append(p.Pending, why)
			if err := x.PutPilot(key, p); err != nil {
				return err
			}
		}
		return nil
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
	for key, p := range pilots {
		repo, space := store.SplitPilotKey(key)
		if err := c.wake(ctx, repo, space, p); err != nil {
			errs = append(errs, fmt.Errorf("autopilot %s: %v", repo, err))
		}
	}
	return errors.Join(errs...)
}

func (c *cmd) wake(ctx context.Context, repo, space string, p task.Pilot) error {
	key := store.PilotKey(repo, space)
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
			q, err := x.Pilot(key)
			if err != nil {
				return err
			}
			for _, r := range reasons {
				if !slices.Contains(q.Pending, r) {
					q.Pending = append(q.Pending, r)
				}
			}
			return x.PutPilot(key, q)
		})
	case alive:
		if err := a.Send(ctx, captain, note); err != nil {
			return err
		}
	default:
		if captain, err = a.StartCaptain(ctx, repo, space, task.Prefix(filepath.Base(repo)), note); err != nil {
			return err
		}
	}
	return c.st.Do(ctx, func(x *store.Tx) error {
		q, err := x.Pilot(key)
		if err != nil {
			return err
		}
		q.Captain = captain
		q.LastWake = x.Now()
		q.Pending = slices.DeleteFunc(q.Pending, func(r string) bool { return slices.Contains(reasons, r) })
		return x.PutPilot(key, q)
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

// captainRow is one (repo, space) captain as `docket captains` prints it.
type captainRow struct {
	Repo      string `json:"repo"`
	Space     string `json:"space,omitempty"` // "": the repo-level captain
	Captain   string `json:"captain"`
	State     string `json:"state"` // working, blocked, idle, dead, none, unknown
	Autopilot bool   `json:"autopilot"`
}

// captains lists every captain, one row per (repo, space), plus each repo with
// tasks and none yet. It only reads: nothing is started.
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
	type id struct{ repo, space string }
	shown := map[id]string{} // (real repo, space) → the repo path to show
	pil := map[id]task.Pilot{}
	for _, t := range tasks {
		if _, ok := shown[id{real(t.Repo), ""}]; !ok {
			shown[id{real(t.Repo), ""}] = t.Repo
		}
	}
	for key, p := range pilots {
		repo, space := store.SplitPilotKey(key)
		i := id{real(repo), space}
		shown[i], pil[i] = repo, p
	}
	ids := slices.SortedFunc(maps.Keys(shown), func(a, b id) int {
		return strings.Compare(a.repo+"\x00"+a.space, b.repo+"\x00"+b.space)
	})
	rows := []captainRow{}
	for _, i := range ids {
		repo, p := shown[i], pil[i]
		row := captainRow{Repo: repo, Space: i.space, Captain: p.Captain, State: "none", Autopilot: p.On}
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
		fmt.Fprintf(c.out, "%-8s %-4s %s %s\n", r.State, r.Captain, r.Repo, r.Space)
	}
	return nil
}
