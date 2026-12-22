package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// key is one setting people change from docket settings: how to read it from
// a Config and how to set it from text.
type key struct {
	get func(Config) string
	set func(*Config, string) error
}

func str(p func(*Config) *string) key {
	return key{
		get: func(c Config) string { return *p(&c) },
		set: func(c *Config, v string) error { *p(c) = v; return nil },
	}
}

func num(p func(*Config) *int) key {
	return key{
		get: func(c Config) string { return strconv.Itoa(*p(&c)) },
		set: func(c *Config, v string) error {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return fmt.Errorf("%q is not a whole number", v)
			}
			*p(c) = n
			return nil
		},
	}
}

func flag(p func(*Config) *bool) key {
	return key{
		get: func(c Config) string { return strconv.FormatBool(*p(&c)) },
		set: func(c *Config, v string) error {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true", "on", "yes":
				*p(c) = true
			case "false", "off", "no":
				*p(c) = false
			default:
				return fmt.Errorf("%q is not on or off", v)
			}
			return nil
		},
	}
}

var keys = map[string]key{
	"max_running":          num(func(c *Config) *int { return &c.MaxRunning }),
	"pr":                   flag(func(c *Config) *bool { return &c.PR }),
	"merge":                str(func(c *Config) *string { return &c.Merge }),
	"review.on":            flag(func(c *Config) *bool { return &c.Review.On }),
	"review.rounds":        num(func(c *Config) *int { return &c.Review.Rounds }),
	"review.agent":         str(func(c *Config) *string { return &c.Review.Agent }),
	"review.model":         str(func(c *Config) *string { return &c.Review.Model }),
	"worker.agent":         str(func(c *Config) *string { return &c.Worker.Agent }),
	"worker.model":         str(func(c *Config) *string { return &c.Worker.Model }),
	"captain.agent":        str(func(c *Config) *string { return &c.Captain.Agent }),
	"captain.model":        str(func(c *Config) *string { return &c.Captain.Model }),
	"autopilot.every":      str(func(c *Config) *string { return &c.Autopilot.Every }),
	"worker.effort":        str(func(c *Config) *string { return &c.Worker.Effort }),
	"review.effort":        str(func(c *Config) *string { return &c.Review.Effort }),
	"captain.effort":       str(func(c *Config) *string { return &c.Captain.Effort }),
	"task.setup":           str(func(c *Config) *string { return &c.Task.Setup }),
	"accept.check":         str(func(c *Config) *string { return &c.Accept.Check }),
	"accept.check_timeout": str(func(c *Config) *string { return &c.Accept.CheckTimeout }),
	"task.finish":          str(func(c *Config) *string { return &c.Task.Finish }),
	"review.rules":         str(func(c *Config) *string { return &c.Review.Rules }),
	"autopilot.rules":      str(func(c *Config) *string { return &c.Autopilot.Rules }),
	"idle_after":           str(func(c *Config) *string { return &c.IdleAfter }),
	"worker.timeout":       str(func(c *Config) *string { return &c.WorkerTimeout }),
	"review.timeout":       str(func(c *Config) *string { return &c.Review.Timeout }),
	"watchdog.stall_after": str(func(c *Config) *string { return &c.Watchdog.StallAfter }),
	"watchdog.auto_restart": flag(func(c *Config) *bool { return &c.Watchdog.AutoRestart }),
	"notify.ready":        flag(func(c *Config) *bool { return &c.Notify.Ready }),
	"notify.ready_format": str(func(c *Config) *string { return &c.Notify.ReadyFormat }),
	"gate.on":           flag(func(c *Config) *bool { return &c.Gate.On }),
	"gate.clean_tree":   flag(func(c *Config) *bool { return &c.Gate.CleanTree }),
	"gate.head_tested":  flag(func(c *Config) *bool { return &c.Gate.HeadTested }),
	"gate.proof_synced": flag(func(c *Config) *bool { return &c.Gate.ProofSynced }),
	"gate.refs_exist":   flag(func(c *Config) *bool { return &c.Gate.RefsExist }),
	"gate.no_secrets":   flag(func(c *Config) *bool { return &c.Gate.NoSecrets }),
	"gate.no_amend":     flag(func(c *Config) *bool { return &c.Gate.NoAmend }),
	"review.must_fix": {
		get: func(c Config) string { return strings.Join(c.Review.MustFix, ",") },
		set: func(c *Config, v string) error {
			c.Review.MustFix = nil
			for _, l := range strings.Split(v, ",") {
				if l = strings.TrimSpace(l); l != "" {
					c.Review.MustFix = append(c.Review.MustFix, l)
				}
			}
			return nil
		},
	},
}

// ErrKey is returned for a setting docket settings doesn't know.
var ErrKey = errors.New("unknown setting")

// Keys lists the settings docket settings can change, sorted.
func Keys() []string {
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Get returns key's value in c as text.
func (c Config) Get(k string) (string, error) {
	kk, ok := keys[k]
	if !ok {
		return "", fmt.Errorf("%w %q", ErrKey, k)
	}
	return kk.get(c), nil
}

// apply sets each of over's keys in c.
func (c *Config) apply(over map[string]string) error {
	var errs []error
	for k, v := range over {
		kk, ok := keys[k]
		if !ok {
			errs = append(errs, fmt.Errorf("%w %q", ErrKey, k))
			continue
		}
		if err := kk.set(c, v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %v", k, err))
		}
	}
	c.dropUnused(func(k string) bool { _, ok := over[k]; return ok })
	return errors.Join(errs...)
}

// dropUnused clears, of each role whose agent a layer sets without its own
// value, what the new agent cannot take: a model belongs to its agent, so
// another agent starts on its own default, never on the old one's model;
// same for an effort when the agent's command has no {effort} (an agent
// that does take one keeps the role's effort, like pi getting "medium").
// A value the layer sets itself is kept, so validate() can refuse it loudly.
func (c *Config) dropUnused(set func(key string) bool) {
	for _, r := range []string{"worker", "review", "captain"} {
		if !set(r + ".agent") {
			continue
		}
		agent := keys[r+".agent"].get(*c)
		if !set(r + ".model") {
			keys[r+".model"].set(c, "") //nolint:errcheck // a string never fails
		}
		if !set(r+".effort") && !c.Takes(agent, "{effort}") {
			keys[r+".effort"].set(c, "") //nolint:errcheck // a string never fails
		}
	}
}

// WithSettings lays settings changed from docket settings over the file:
// over[""] over its globals, over[repo] over that repo's table. It reports
// a stored value that no longer applies.
func (c Config) WithSettings(over map[string]map[string]string) (Config, error) {
	fileOnly := c
	c.fileOnly = &fileOnly
	c.over = map[string]map[string]string{}
	for scope, kv := range over {
		if scope != "" {
			c.over[canonical(scope)] = kv
		}
	}
	c.everywhere = over[""]
	if err := c.apply(over[""]); err != nil {
		return c, err
	}
	return c, c.validate()
}

// Source says where repo's value for k comes from: "repo", "file (repo)",
// "everywhere", "file" or "default". repo "" asks about the globals.
func (c Config) Source(repo, k string) string {
	parts := strings.Split(k, ".")
	if repo != "" {
		if _, ok := c.over[canonical(repo)][k]; ok {
			return "repo"
		}
		if p, ok := c.Repos[canonical(repo)]; ok {
			var m map[string]any
			if c.md.PrimitiveDecode(p, &m) == nil && defined(m, parts) {
				return "file (repo)"
			}
		}
	}
	if _, ok := c.everywhere[k]; ok {
		return "everywhere"
	}
	if c.md.IsDefined(parts...) {
		return "file"
	}
	return "default"
}

func defined(m map[string]any, parts []string) bool {
	v, ok := m[parts[0]]
	if !ok || len(parts) == 1 {
		return ok
	}
	sub, ok := v.(map[string]any)
	return ok && defined(sub, parts[1:])
}

// Check reports whether setting k to v in scope ("" everywhere, else a repo)
// gives a valid config, without keeping it.
func (c Config) Check(scope, k, v string) error {
	if _, ok := keys[k]; !ok {
		return fmt.Errorf("%w %q", ErrKey, k)
	}
	if scope == "" {
		over := map[string]string{k: v}
		for kk, vv := range c.everywhere {
			if kk != k {
				over[kk] = vv
			}
		}
		cc := c
		if c.fileOnly != nil {
			cc = *c.fileOnly
		}
		cc.over, cc.everywhere = c.over, over
		if err := cc.apply(over); err != nil {
			return err
		}
		return cc.validate()
	}
	cc := c
	cc.over = map[string]map[string]string{}
	for s, kv := range c.over {
		cc.over[s] = kv
	}
	repoOver := map[string]string{k: v}
	for kk, vv := range c.over[canonical(scope)] {
		if kk != k {
			repoOver[kk] = vv
		}
	}
	cc.over[canonical(scope)] = repoOver
	_, err := cc.For(scope)
	return err
}
