package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/store"
)

type settingView struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source"` // repo | file (repo) | everywhere | file | default
}

// settings shows the settings in effect for a repo (or everywhere), or
// changes one. A change is checked like the config file before it is kept.
func (c *cmd) settings(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("settings", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "")
	everywhere := fs.Bool("everywhere", false, "")
	asJSON := fs.Bool("json", false, "")
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return usagef("settings: %v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if *everywhere && *repo != "" {
		return usagef("settings: --repo or --everywhere, not both")
	}
	scope := ""
	if !*everywhere {
		dir, err := c.repoRoot(ctx, *repo)
		if err != nil {
			return err
		}
		scope = dir
	}

	switch {
	case len(pos) == 3 && pos[0] == "set":
		if err := c.cfg.Check(scope, pos[1], pos[2]); err != nil {
			if errors.Is(err, config.ErrKey) {
				return usagef("settings: %v (one of %v)", err, config.Keys())
			}
			return err
		}
		return c.st.Do(ctx, func(x *store.Tx) error { return x.SetSetting(scope, pos[1], pos[2]) })
	case len(pos) == 2 && pos[0] == "unset":
		if _, err := c.cfg.Get(pos[1]); err != nil {
			return usagef("settings: %v", err)
		}
		return c.st.Do(ctx, func(x *store.Tx) error { return x.UnsetSetting(scope, pos[1]) })
	case len(pos) != 0:
		return usagef("settings [set <key> <value> | unset <key>]")
	}

	cfg := c.cfg
	if scope != "" {
		var err error
		if cfg, err = c.cfg.For(scope); err != nil {
			return err
		}
	}
	var views []settingView
	for _, k := range config.Keys() {
		v, _ := cfg.Get(k)
		views = append(views, settingView{Key: k, Value: v, Source: c.cfg.Source(scope, k)})
	}
	if *asJSON {
		where := "everywhere"
		if scope != "" {
			where = "repo"
		}
		return json.NewEncoder(c.out).Encode(struct {
			Scope    string        `json:"scope"`
			Repo     string        `json:"repo,omitempty"`
			Settings []settingView `json:"settings"`
		}{where, scope, views})
	}
	for _, v := range views {
		if v.Key == "autopilot.rules" {
			v.Value = "(" + fmt.Sprint(len(v.Value)) + " characters)"
		}
		fmt.Fprintf(c.out, "%-16s %-24s %s\n", v.Key, v.Value, v.Source)
	}
	return nil
}
