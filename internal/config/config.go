// Package config reads ~/.config/docket/config.toml: global settings, then a
// [repos."<path>"] table per repo that overrides only the keys it sets.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// automationNameRe is the charset of an [automations.<name>] key — the same
// rule the Open Factory Spec gives path-derived identities. A name holds no
// '/', so the Source "automation:<name>/<id>" has exactly one '/' and the
// prefix "automation:<name>/" matches exactly one automation's tasks.
var automationNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

type Config struct {
	MaxRunning    int                       `toml:"max_running"`
	Worktrees     string                    `toml:"worktrees"`      // where task worktrees go
	PR            bool                      `toml:"pr"`             // a GitHub pull request per task, merged on accept
	Merge         string                    `toml:"merge"`          // ask | checks | auto
	IdleAfter     string                    `toml:"idle_after"`     // a Go duration: how long an idle worker may sit on a running task
	WorkerTimeout string                    `toml:"worker_timeout"` // a Go duration: wall-clock budget for one worker session
	Captain       Role                      `toml:"captain"`
	Autopilot     Autopilot                 `toml:"autopilot"`
	Worker        Role                      `toml:"worker"`
	Review        Review                    `toml:"review"`
	Task          Task                      `toml:"task"`
	Accept        Accept                    `toml:"accept"`
	Watchdog      Watchdog                  `toml:"watchdog"`
	Gate          Gate                      `toml:"gate"`
	Agents        map[string]Agent          `toml:"agents"`
	Notify        Notify                    `toml:"notify"`
	Repos         map[string]toml.Primitive `toml:"repos"`
	// Automations are machine-file only: never a docket settings key, never a
	// [repos."…"] override, never read from a repo.
	Automations map[string]Automation `toml:"automations"`

	md         toml.MetaData
	everywhere map[string]string            // set from docket settings, over the file's globals
	over       map[string]map[string]string // set from docket settings per repo, over its table
	fileOnly   *Config                      // the globals before everywhere
}

type Role struct {
	Agent  string `toml:"agent"`
	Model  string `toml:"model"`
	Effort string `toml:"effort"`
}

// Task is what every worker is told beyond its task.
type Task struct {
	Setup  string `toml:"setup"`  // steps before the work (devenv shell, copy .env…)
	Finish string `toml:"finish"` // steps before it says ready (run the checks…)
}

// Accept is what accept does before it merges.
type Accept struct {
	Check        string `toml:"check"`         // shell command run on a clean checkout of the rebased tip; none by default
	CheckTimeout string `toml:"check_timeout"` // a Go duration: how long the check may run
}

type Autopilot struct {
	Every string `toml:"every"` // a Go duration: "60m", "2h"
	Rules string `toml:"rules"` // what the captain must keep to on every wake
}

// Rules is the autopilot's default: shepherdr's starter, for docket.
const Rules = `You run autopilot for this repo: move it forward economically. Progress, not activity.
Follow the direction; with none, infer what matters most from the project's state.
Decide yourself and state your choice in one line. Never ask the person during a wake.

Each wake, in order:
1. Unblock: answer workers, retry a failure only with new information, never twice the same way.
2. Ready work: read its diff and proof yourself. Defective: docket reject <id> "<what, why>".
   Sound: say so in one line. Accepting stays the person's.
3. Start queued tasks with a clear brief; never duplicate work or exceed capacity.
4. New work only if worth it: security and data, bugs, asked-for features, reliability, tests, UX, docs.
   At most 2 new tasks per wake, none while 3 wait on the person.
   Each brief says what, why, how, done when, and how it is checked.
5. Save progress: docket autopilot note "<done, decided, next>".

Stop only for what needs the person's authority: money, deploys, pushes to main, messages to others,
deleting data, secrets, or the same problem after two different tries. Don't do it:
docket notify "<one line>", then carry on with other work.
Never accept, merge, cancel or delete for the person. Report in one or two lines; nothing worth doing: say nothing.`

type Review struct {
	On      bool     `toml:"on"`
	Rounds  int      `toml:"rounds"`   // cap on fix rounds: past it, open findings go to the person
	MustFix []string `toml:"must_fix"` // finding levels the worker must fix
	Agent   string   `toml:"agent"`
	Model   string   `toml:"model"`
	Effort  string   `toml:"effort"`
	Rules   string   `toml:"rules"`   // what every reviewer checks besides the task
	Timeout string   `toml:"timeout"` // a Go duration: wall-clock budget for one review session
}

// Watchdog detects no-progress stalls in worker and reviewer sessions. Stall
// detection requires absence of progress — child processes running in the
// worktree (a build, a test suite) mean work is happening, never a stall.
type Watchdog struct {
	StallAfter  string `toml:"stall_after"`  // a Go duration: no progress for this long flags the task idle
	AutoRestart bool   `toml:"auto_restart"` // restart a stalled review session; never accepts, merges or marks done
}

// Gate is the pre-ready freshness gate: checks that run when a worker says
// ready, blocking the transition when one fails. Every check can be toggled
// independently and defaults to on. The gate never auto-fixes: it names the
// failed check and stops. Git-dependent checks are skipped outside a git
// repo.
type Gate struct {
	On          bool `toml:"on"`           // master switch: false skips every check
	CleanTree   bool `toml:"clean_tree"`   // no uncommitted changes in the worktree at ready time
	HeadTested  bool `toml:"head_tested"`  // the proof references the current HEAD commit
	ProofSynced bool `toml:"proof_synced"` // proof.md and shape.md reference the current HEAD commit
	RefsExist   bool `toml:"refs_exist"`   // every file the proof's prose references exists in the worktree
	NoSecrets   bool `toml:"no_secrets"`   // the branch diff and uncommitted changes hold no secret-shaped string
	NoAmend     bool `toml:"no_amend"`     // HEAD is unchanged between ready and accept
}

// Agent is how to start one harness interactively. "{model}" and "{effort}"
// in Command are the task's; an empty one drops its argument and the flag
// before it. A non-empty model or effort on an agent without the placeholder
// is refused (Unused), never silently dropped. The brief is appended last.
type Agent struct {
	Command  []string          `toml:"command"`
	Models   []string          `toml:"models"`   // offered in the panel; any other still works
	Tiers    map[string]string `toml:"tiers"`    // display-only label per model, like "premium": shown by docket agents and the panel, never used to pick a model
	Provider string            `toml:"provider"` // models.dev provider id (e.g. "mistral"): docket models lists its catalog, docket agents derives tiers from its prices; empty: the agent is skipped by the catalog
}

// providerRe is the charset of a models.dev provider id.
var providerRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

// Efforts are the reasoning levels an agent with "{effort}" accepts.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// Notify runs Command through sh with $DOCKET_TITLE and $DOCKET_MSG set.
// Values travel only in the environment, never in the command text.
// Ready and ReadyFormat govern the one-line notification when a task becomes
// ready: Ready is the master switch, ReadyFormat shapes $DOCKET_TITLE with
// {id}, {title} and {repo} replaced.
// DefaultReadyFormat is the ready notification's headline when
// notify.ready_format is unset: {id}, {title} and {repo} are replaced.
const DefaultReadyFormat = "{id} ready to accept: {title} ({repo})"

type Notify struct {
	Command     string `toml:"command"`
	Ready       bool   `toml:"ready"`        // notify when a task becomes ready
	ReadyFormat string `toml:"ready_format"` // $DOCKET_TITLE format: {id}, {title}, {repo}
}

// Automation is one inbound feed: on every tick, Command runs in Repo and its
// stdout lists external work items, one "<id>\t<title>" per line; each item
// no task of the repo has yet becomes a task (Source "automation:<name>/<id>").
// New tasks are manual by default: nothing runs without a person.
type Automation struct {
	Repo    string `toml:"repo"`    // required; expanded and canonicalized like a [repos."…"] key
	Command string `toml:"command"` // required; run through sh -c in Repo, capped by a timeout on tick
	Prompt  string `toml:"prompt"`  // the task's prompt; {id} and {title} are replaced per item
	Start   string `toml:"start"`   // manual (default) | next | auto
	Agent   string `toml:"agent"`   // optional; validated like docket add --agent
	Model   string `toml:"model"`   // optional
}

// defaultNotifyCommand picks the built-in notify.command for goos. Darwin
// keeps the osascript one byte-identical; Linux tries notify-send first and
// falls back to gdbus over the session D-Bus; other platforms get no command
// (Notify treats an empty command as a no-op). Values travel only in
// $DOCKET_TITLE and $DOCKET_MSG, never in the command text.
func defaultNotifyCommand(goos string) string {
	switch goos {
	case "darwin":
		return `osascript -e 'display notification (system attribute "DOCKET_MSG") with title (system attribute "DOCKET_TITLE")'`
	case "linux":
		return `command -v notify-send >/dev/null 2>&1 && notify-send "$DOCKET_TITLE" "$DOCKET_MSG" || gdbus call --session --dest org.freedesktop.Notifications --object-path /org/freedesktop/Notifications --method org.freedesktop.Notifications.Notify docket 0 "" "$DOCKET_TITLE" "$DOCKET_MSG" '[]' '{}' 5000`
	default:
		return ""
	}
}

func Default() Config {
	return Config{
		MaxRunning:    4,
		Worktrees:     "~/.herdr/worktrees",
		Worker:        Role{Agent: "claude", Model: "sonnet", Effort: "medium"},
		Merge:         "ask",
		Accept:        Accept{CheckTimeout: "10m"},
		IdleAfter:     "10m",
		WorkerTimeout: "2h",
		Watchdog:      Watchdog{StallAfter: "15m", AutoRestart: false},
		Gate:          Gate{On: true, CleanTree: true, HeadTested: true, ProofSynced: true, RefsExist: true, NoSecrets: true, NoAmend: true},
		Captain:       Role{Agent: "claude", Model: "sonnet", Effort: "low"},
		Autopilot:     Autopilot{Every: "60m", Rules: Rules},
		Review:        Review{On: true, Rounds: 5, MustFix: []string{"blocker", "major"}, Agent: "claude", Model: "opus", Effort: "high", Timeout: "30m"},
		Agents: map[string]Agent{
			"claude": {Command: []string{"claude", "--model", "{model}", "--effort", "{effort}"}, Models: []string{"opus", "sonnet", "haiku", "fable"}, Provider: "anthropic"},
			"pi":     {Command: []string{"pi", "--model", "{model}", "--thinking", "{effort}"}, Models: []string{"mistral-5-flash", "nano", "mistral-large-latest", "mistral-small-latest", "codestral-latest", "magistral-medium-latest"}, Provider: "mistral"}, // multi-provider CLI: mistral default, override [agents.pi] provider/models for your setup
			"codex":  {Command: []string{"codex", "--no-daemon", "--model", "{model}", "-c", "model_reasoning_effort={effort}"}, Provider: "openai"},
			"vibe":   {Command: []string{"vibe", "--trust", "--agent", "auto-approve"}, Provider: "mistral"}, // no {model}/{effort}: its model is vibe's own active_model; per model: one [agents.vibe-<name>] with --agent vibe-<name>
		},
		Notify: Notify{
			Command:     defaultNotifyCommand(runtime.GOOS),
			Ready:       true,
			ReadyFormat: DefaultReadyFormat,
		},
	}
}

// Load reads the file at path over the defaults. A missing file is the defaults.
func Load(path, home string) (Config, error) {
	c := Default()
	c.Worktrees = Expand(c.Worktrees, home) // with no file too
	md, err := toml.DecodeFile(path, &c)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("config %s: %v", path, err)
	}
	if un := md.Undecoded(); len(un) > 0 {
		var bad []string
		for _, k := range un {
			if len(k) == 0 || k[0] != "repos" {
				bad = append(bad, k.String())
			}
		}
		if len(bad) > 0 {
			return c, fmt.Errorf("config %s: unknown keys %s", path, strings.Join(bad, ", "))
		}
	}
	c.dropUnused(func(k string) bool { return md.IsDefined(strings.Split(k, ".")...) })
	c.md = md
	c.Worktrees = Expand(c.Worktrees, home)
	repos := map[string]toml.Primitive{}
	for k, v := range c.Repos {
		repos[canonical(Expand(k, home))] = v
	}
	c.Repos = repos
	for name, a := range c.Automations {
		if a.Repo != "" { // "" stays "": validate() reports it as missing
			a.Repo = canonical(Expand(a.Repo, home))
		}
		if a.Start == "" {
			a.Start = "manual"
		}
		if a.Prompt == "" {
			a.Prompt = "Work on #{id}: {title}"
		}
		c.Automations[name] = a
	}
	return c, c.validate()
}

// For returns the settings for repo: the globals with its table laid over.
func (c Config) For(repo string) (Config, error) {
	p, inFile := c.Repos[canonical(repo)]
	over, inDB := c.over[canonical(repo)]
	if !inFile && !inDB {
		return c, nil
	}
	out := c
	out.Review.MustFix = append([]string(nil), c.Review.MustFix...)
	if inFile {
		if err := c.md.PrimitiveDecode(p, &out); err != nil {
			return c, fmt.Errorf("config repos.%q: %v", repo, err)
		}
		var m map[string]any
		if err := c.md.PrimitiveDecode(p, &m); err != nil {
			return c, fmt.Errorf("config repos.%q: %v", repo, err)
		}
		if _, ok := m["automations"]; ok {
			return c, fmt.Errorf("config repos.%q: automations is a machine-level table, not per-repo", repo)
		}
		out.dropUnused(func(k string) bool { return defined(m, strings.Split(k, ".")) })
	}
	if err := out.apply(over); err != nil {
		return c, fmt.Errorf("settings for %s: %v", repo, err)
	}
	return out, out.validate()
}

func (c Config) validate() error {
	var errs []error
	if c.MaxRunning < 1 {
		errs = append(errs, fmt.Errorf("max_running must be at least 1"))
	}
	if strings.ContainsAny(c.Notify.ReadyFormat, "\n\r") {
		errs = append(errs, fmt.Errorf("notify.ready_format: a format holds no newline"))
	}
	if c.Review.Rounds < 0 {
		errs = append(errs, fmt.Errorf("review.rounds must be 0 or more"))
	}
	for _, l := range c.Review.MustFix {
		if l != "blocker" && l != "major" && l != "minor" {
			errs = append(errs, fmt.Errorf("review.must_fix: %q is not blocker, major or minor", l))
		}
	}
	switch c.Merge {
	case "ask", "auto":
	case "checks":
		if !c.PR {
			errs = append(errs, fmt.Errorf(`merge = "checks" needs pr = true`))
		}
	default:
		errs = append(errs, fmt.Errorf("merge is ask, checks or auto, not %q", c.Merge))
	}
	if d, err := time.ParseDuration(c.Autopilot.Every); err != nil || d <= 0 {
		errs = append(errs, fmt.Errorf("autopilot.every: %q is not a duration like 60m", c.Autopilot.Every))
	}
	if d, err := time.ParseDuration(c.Accept.CheckTimeout); err != nil || d <= 0 {
		errs = append(errs, fmt.Errorf("accept.check_timeout: %q is not a duration like 10m", c.Accept.CheckTimeout))
	}
	if d, err := time.ParseDuration(c.IdleAfter); err != nil || d < 0 {
		errs = append(errs, fmt.Errorf("idle_after: %q is not a duration like 10m", c.IdleAfter))
	}
	if d, err := time.ParseDuration(c.WorkerTimeout); err != nil || d < 0 {
		errs = append(errs, fmt.Errorf("worker.timeout: %q is not a duration like 2h", c.WorkerTimeout))
	}
	if d, err := time.ParseDuration(c.Review.Timeout); err != nil || d < 0 {
		errs = append(errs, fmt.Errorf("review.timeout: %q is not a duration like 30m", c.Review.Timeout))
	}
	if d, err := time.ParseDuration(c.Watchdog.StallAfter); err != nil || d < 0 {
		errs = append(errs, fmt.Errorf("watchdog.stall_after: %q is not a duration like 15m", c.Watchdog.StallAfter))
	}
	for _, e := range []string{c.Worker.Effort, c.Review.Effort, c.Captain.Effort} {
		if e != "" && !slices.Contains(Efforts, e) {
			errs = append(errs, fmt.Errorf("effort %q is not one of %v", e, Efforts))
		}
	}
	for _, r := range []struct {
		name                 string
		agent, model, effort string
	}{
		{"worker", c.Worker.Agent, c.Worker.Model, c.Worker.Effort},
		{"review", c.Review.Agent, c.Review.Model, c.Review.Effort},
		{"captain", c.Captain.Agent, c.Captain.Model, c.Captain.Effort},
	} {
		if len(c.Agents[r.agent].Command) == 0 {
			errs = append(errs, fmt.Errorf("agent %q has no [agents.%s] command", r.agent, r.agent))
			continue
		}
		if err := c.Unused(r.agent, r.model, r.effort); err != nil {
			errs = append(errs, fmt.Errorf("%s: %v", r.name, err))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Agents)) {
		if p := c.Agents[name].Provider; p != "" && !providerRe.MatchString(p) {
			errs = append(errs, fmt.Errorf("agents.%s.provider: %q is not a models.dev provider id (lowercase, starting with a letter or digit, then lowercase letters, digits, _, . or -)", name, p))
		}
		for _, model := range slices.Sorted(maps.Keys(c.Agents[name].Tiers)) {
			tier := c.Agents[name].Tiers[model]
			switch {
			case strings.ContainsAny(tier, "\n\r"):
				errs = append(errs, fmt.Errorf("agents.%s.tiers.%s: a tier holds no newline, not %q", name, model, tier))
			case utf8.RuneCountInString(tier) > 24:
				errs = append(errs, fmt.Errorf("agents.%s.tiers.%s: a tier is at most 24 characters, not %d", name, model, utf8.RuneCountInString(tier)))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Automations)) {
		a := c.Automations[name]
		if !automationNameRe.MatchString(name) {
			errs = append(errs, fmt.Errorf("automations.%q: name must match ^[a-z0-9][a-z0-9_-]*$ (a lowercase letter or digit, then lowercase letters, digits, _ or -)", name))
		}
		switch {
		case a.Repo == "":
			errs = append(errs, fmt.Errorf("automations.%s: repo is required", name))
		case a.Command == "":
			errs = append(errs, fmt.Errorf("automations.%s: command is required", name))
		}
		switch a.Start {
		case "manual", "next", "auto":
		default:
			errs = append(errs, fmt.Errorf("automations.%s: start is manual, next or auto, not %q", name, a.Start))
		}
		if a.Agent != "" {
			if _, err := c.Argv(a.Agent, "", ""); err != nil {
				errs = append(errs, fmt.Errorf("automations.%s: agent: %v", name, err))
			} else if err := c.Unused(a.Agent, a.Model, ""); err != nil {
				errs = append(errs, fmt.Errorf("automations.%s: %v", name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Argv is the command line that starts agent with model and effort. A
// non-empty model or effort the command cannot take (no {model}/{effort} in
// it) is an error here, at the one choke point every caller goes through —
// never silently dropped; an empty one means the agent's own default and
// drops its argument and the flag before it.
func (c Config) Argv(agent, model, effort string) ([]string, error) {
	a, ok := c.Agents[agent]
	if !ok || len(a.Command) == 0 {
		return nil, fmt.Errorf("no [agents.%s] command in the config", agent)
	}
	if err := c.Unused(agent, model, effort); err != nil {
		return nil, err
	}
	vals := map[string]string{"{model}": model, "{effort}": effort}
	var out []string
	for _, arg := range a.Command {
		empty := false
		for ph, v := range vals {
			if strings.Contains(arg, ph) {
				empty = empty || v == ""
				arg = strings.ReplaceAll(arg, ph, v)
			}
		}
		if empty {
			if n := len(out); n > 0 && strings.HasPrefix(out[n-1], "-") {
				out = out[:n-1]
			}
			continue
		}
		out = append(out, arg)
	}
	return out, nil
}

// Takes reports whether agent's command has a {placeholder}, like "{effort}".
func (c Config) Takes(agent, placeholder string) bool {
	for _, arg := range c.Agents[agent].Command {
		if strings.Contains(arg, placeholder) {
			return true
		}
	}
	return false
}

// Unused reports a supplied model or effort that agent's command does not
// take: with no {model} or {effort} in [agents.<agent>], Argv would silently
// drop the value, so refuse it instead. An empty value is the agent's own
// default, never an error.
func (c Config) Unused(agent, model, effort string) error {
	if len(c.Agents[agent].Command) == 0 {
		return fmt.Errorf("no [agents.%s] command in the config", agent)
	}
	var errs []error
	if model != "" && !c.Takes(agent, "{model}") {
		errs = append(errs, fmt.Errorf("agent %s takes no model flag; its model is its own default (vibe: the active_model of its ~/.vibe config), not %q", agent, model))
	}
	if effort != "" && !c.Takes(agent, "{effort}") {
		errs = append(errs, fmt.Errorf("agent %s takes no effort flag; its effort is its own default, not %q", agent, effort))
	}
	return errors.Join(errs...)
}

// Expand replaces a leading ~ with home.
func Expand(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// Path is the config file: $DOCKET_CONFIG, else ~/.config/docket/config.toml.
func Path(getenv func(string) string, home string) string {
	if p := getenv("DOCKET_CONFIG"); p != "" {
		return p
	}
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "docket", "config.toml")
}

// canonical is p with symlinks resolved when it exists, so /tmp and
// /private/tmp name the same repo.
func canonical(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}
