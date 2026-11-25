// Package config reads ~/.config/docket/config.toml: global settings, then a
// [repos."<path>"] table per repo that overrides only the keys it sets.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Config struct {
	MaxRunning int                       `toml:"max_running"`
	Worktrees  string                    `toml:"worktrees"` // where task worktrees go
	PR         bool                      `toml:"pr"`        // a GitHub pull request per task, merged on accept
	Merge      string                    `toml:"merge"`     // ask | checks | auto
	Captain    Role                      `toml:"captain"`
	Autopilot  Autopilot                 `toml:"autopilot"`
	Worker     Role                      `toml:"worker"`
	Review     Review                    `toml:"review"`
	Agents     map[string]Agent          `toml:"agents"`
	Notify     Notify                    `toml:"notify"`
	Repos      map[string]toml.Primitive `toml:"repos"`

	md         toml.MetaData
	everywhere map[string]string            // set from docket settings, over the file's globals
	over       map[string]map[string]string // set from docket settings per repo, over its table
	fileOnly   *Config                      // the globals before everywhere
}

type Role struct {
	Agent string `toml:"agent"`
	Model string `toml:"model"`
}

type Autopilot struct {
	Every string `toml:"every"` // a Go duration: "60m", "2h"
	Rules string `toml:"rules"` // what the captain must keep to on every wake
}

// Rules is the autopilot's default: shepherdr's starter, for docket.
const Rules = `- Work only through docket tasks; never write the code yourself.
- Ask the person before anything risky, costly or outside this repo (deploys, pushes to main, emails, payments).
- The same thing failed twice: stop retrying and tell the person.
- 3 or more tasks waiting on the person: start nothing new.
- Keep a wake short: a few minutes of your own work.
- Before you end a wake, note what you did and what comes next: docket autopilot note "<it>".
- The direction names a stopping goal and it is reached and proven: run docket autopilot off.
- Nothing new for the person: say nothing.`

type Review struct {
	On      bool     `toml:"on"`
	Rounds  int      `toml:"rounds"`   // fix rounds a review may ask for
	MustFix []string `toml:"must_fix"` // finding levels the worker must fix
	Agent   string   `toml:"agent"`
	Model   string   `toml:"model"`
}

// Agent is how to start one harness interactively. "{model}" in Command is
// the task's model; with no model, it and the flag before it are dropped.
// The brief is appended as the last argument.
type Agent struct {
	Command []string `toml:"command"`
}

// Notify runs Command through sh with $DOCKET_TITLE and $DOCKET_MSG set.
// Values travel only in the environment, never in the command text.
type Notify struct {
	Command string `toml:"command"`
}

func Default() Config {
	return Config{
		MaxRunning: 4,
		Worktrees:  "~/.herdr/worktrees",
		Worker:     Role{Agent: "claude"},
		Merge:      "ask",
		Captain:    Role{Agent: "claude"},
		Autopilot:  Autopilot{Every: "60m", Rules: Rules},
		Review:     Review{On: true, Rounds: 1, MustFix: []string{"blocker", "major"}, Agent: "claude"},
		Agents: map[string]Agent{
			"claude": {Command: []string{"claude", "--model", "{model}"}},
			"pi":     {Command: []string{"pi", "--model", "{model}"}},
			"codex":  {Command: []string{"codex", "--no-daemon", "--model", "{model}"}},
		},
		Notify: Notify{Command: `osascript -e 'display notification (system attribute "DOCKET_MSG") with title (system attribute "DOCKET_TITLE")'`},
	}
}

// Load reads the file at path over the defaults. A missing file is the defaults.
func Load(path, home string) (Config, error) {
	c := Default()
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
	c.md = md
	c.Worktrees = Expand(c.Worktrees, home)
	repos := map[string]toml.Primitive{}
	for k, v := range c.Repos {
		repos[canonical(Expand(k, home))] = v
	}
	c.Repos = repos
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
	for _, a := range []string{c.Worker.Agent, c.Review.Agent, c.Captain.Agent} {
		if len(c.Agents[a].Command) == 0 {
			errs = append(errs, fmt.Errorf("agent %q has no [agents.%s] command", a, a))
		}
	}
	return errors.Join(errs...)
}

// Argv is the command line that starts agent with model.
func (c Config) Argv(agent, model string) ([]string, error) {
	a, ok := c.Agents[agent]
	if !ok || len(a.Command) == 0 {
		return nil, fmt.Errorf("no [agents.%s] command in the config", agent)
	}
	var out []string
	for _, arg := range a.Command {
		if !strings.Contains(arg, "{model}") {
			out = append(out, arg)
			continue
		}
		if model == "" {
			if n := len(out); n > 0 && strings.HasPrefix(out[n-1], "-") {
				out = out[:n-1]
			}
			continue
		}
		out = append(out, strings.ReplaceAll(arg, "{model}", model))
	}
	return out, nil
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
