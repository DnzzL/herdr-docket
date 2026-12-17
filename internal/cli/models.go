package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/DnzzL/herdr-docket/internal/catalog"
)

// models lists the cached models.dev catalog: per provider (--provider P) or
// per agent's provider (--agent A, whose models get a * mark), each model's
// id, name, context window, input/output price per MTok and reasoning options.
// The catalog is read from the cache (24h TTL); a stale or missing cache is
// fetched once (30s, through the spawn choke point) and saved; offline, the
// cache of any age is used — with no cache at all, "no cache yet". --refresh
// forces the fetch and exits non-zero when it fails. Display only: the catalog
// never picks a model.
func (c *cmd) models(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	provider := fs.String("provider", "", "")
	agent := fs.String("agent", "", "")
	asJSON := fs.Bool("json", false, "")
	refresh := fs.Bool("refresh", false, "")
	if _, err := parse(fs, args, 0, "only --provider P, --agent A, --json and --refresh"); err != nil {
		return err
	}
	if *provider != "" && *agent != "" {
		return usagef("models: --provider or --agent, not both")
	}
	url := c.getenv("DOCKET_MODELS_URL")
	if url == "" {
		url = catalog.DefaultURL
	}
	res, err := catalog.Resolve(ctx, catalog.Options{
		URL: url, CachePath: catalog.CachePath(c.data), Refresh: *refresh, Stderr: c.warn,
	})
	if err != nil {
		return err
	}

	// which providers to list, and the agent whose models to mark
	var agentName string
	var agentModels []string
	var providers []string
	switch {
	case *agent != "":
		a, ok := c.cfg.Agents[*agent]
		if !ok || len(a.Command) == 0 {
			return fmt.Errorf("no [agents.%s] command in the config", *agent)
		}
		if a.Provider == "" {
			return fmt.Errorf("agent %s has no provider: set [agents.%s] provider = \"mistral\" (a models.dev provider id) in the config file", *agent, *agent)
		}
		agentName, agentModels, providers = *agent, a.Models, []string{a.Provider}
	case *provider != "":
		providers = []string{*provider}
	default: // the providers of the configured agents; all when none has one
		seen := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(c.cfg.Agents)) {
			if p := c.cfg.Agents[name].Provider; p != "" && !seen[p] {
				seen[p] = true
				providers = append(providers, p)
			}
		}
		if len(providers) == 0 {
			providers = res.Cache.Catalog.SortedProviders()
		}
	}
	provs := make([]catalog.Provider, 0, len(providers))
	for _, pid := range providers {
		p, ok := res.Cache.Catalog[pid]
		if !ok {
			if *provider != "" || *agent != "" {
				return fmt.Errorf("provider %q is not in the catalog (%d providers, %s)", pid, len(res.Cache.Catalog), res.Cache.Source)
			}
			continue // a configured agent's provider the catalog doesn't know: skip
		}
		provs = append(provs, p)
	}
	if len(provs) == 0 {
		return fmt.Errorf("none of the configured agents' providers is in the catalog (%s)", res.Cache.Source)
	}

	// the agent's models, as catalog ids (Match: exact, or dash-segment)
	marked := map[string]bool{}
	if agentName != "" {
		for _, p := range provs {
			for _, entry := range agentModels {
				if m := p.Match(entry); m != nil {
					marked[m.ID] = true
				}
			}
		}
	}

	if *asJSON {
		return json.NewEncoder(c.out).Encode(modelsDoc(res, agentName, provs, marked))
	}

	fmt.Fprintf(c.out, "catalog %s — cached %s (TTL %s; docket models --refresh to update)\n",
		res.Cache.Source, res.Cache.FetchedAt.UTC().Format("2006-01-02 15:04:05 UTC"), catalog.TTL)
	if agentName != "" {
		fmt.Fprintf(c.out, "agent %s — provider %s (* marks the models in [agents.%s] models):\n", agentName, provs[0].ID, agentName)
	}
	for _, p := range provs {
		fmt.Fprintf(c.out, "%s — %s (%d models):\n", p.ID, p.Name, len(p.Models))
		ids := p.SortedModels()
		idw, namew := 0, 0
		for _, id := range ids {
			idw = max(idw, min(len(id), 44))
			namew = max(namew, min(len(p.Models[id].Name), 40))
		}
		for _, id := range ids {
			m := p.Models[id]
			mark := " "
			if marked[id] {
				mark = "*"
			}
			fields := []string{"ctx " + catalog.ContextLabel(m.Limit.Context)}
			if m.Cost != nil {
				fields = append(fields, "in "+catalog.PriceLabel(m.Cost.Input), "out "+catalog.PriceLabel(m.Cost.MaxOutput()))
			}
			if r := m.ReasoningLabel(); r != "" {
				fields = append(fields, "reasoning: "+r)
			}
			if m.ToolCall {
				fields = append(fields, "tools")
			}
			fmt.Fprintf(c.out, "  %s %-*s  %-*s  %s\n", mark, idw, id, namew, trunc(m.Name, namew), strings.Join(fields, "  "))
		}
	}
	if res.Fallback && *refresh {
		return fmt.Errorf("models --refresh: the fetch failed; the listing above is the cache from %s", res.Cache.FetchedAt.UTC().Format(time.RFC3339))
	}
	return nil
}

func trunc(s string, w int) string {
	if len(s) <= w {
		return s
	}
	if w <= 1 {
		return s[:w]
	}
	return s[:w-1] + "…"
}

// modelsDoc is the --json view of the listing.
func modelsDoc(res *catalog.Result, agentName string, provs []catalog.Provider, marked map[string]bool) any {
	type modelJSON struct {
		ID               string                    `json:"id"`
		Name             string                    `json:"name"`
		Description      string                    `json:"description,omitempty"`
		Reasoning        bool                      `json:"reasoning,omitempty"`
		ReasoningOptions []catalog.ReasoningOption `json:"reasoning_options,omitempty"`
		Efforts          []string                  `json:"efforts,omitempty"`
		ToolCall         bool                      `json:"tool_call,omitempty"`
		Context          int64                     `json:"context"`
		OutputLimit      int64                     `json:"output_limit"`
		InputPerMTok     *float64                  `json:"input_per_mtok,omitempty"`
		OutputPerMTok    *float64                  `json:"output_per_mtok,omitempty"`
		Tier             string                    `json:"tier,omitempty"`
		TierLabel        string                    `json:"tier_label,omitempty"`
		InAgentModels    bool                      `json:"in_agent_models"`
	}
	type providerJSON struct {
		ID     string      `json:"id"`
		Name   string      `json:"name"`
		Doc    string      `json:"doc,omitempty"`
		Models []modelJSON `json:"models"`
	}
	out := struct {
		Source    string         `json:"source"`
		FetchedAt string         `json:"fetched_at"`
		TTL       string         `json:"ttl"`
		Agent     string         `json:"agent,omitempty"`
		Providers []providerJSON `json:"providers"`
	}{res.Cache.Source, res.Cache.FetchedAt.UTC().Format(time.RFC3339), catalog.TTL.String(), agentName, nil}
	for _, p := range provs {
		pj := providerJSON{ID: p.ID, Name: p.Name, Doc: p.Doc}
		for _, id := range p.SortedModels() {
			m := p.Models[id]
			mj := modelJSON{
				ID: m.ID, Name: m.Name, Description: m.Description,
				Reasoning: m.Reasoning, ReasoningOptions: m.ReasoningOptions, Efforts: m.Efforts(),
				ToolCall: m.ToolCall, Context: m.Limit.Context, OutputLimit: m.Limit.Output,
				InAgentModels: marked[id],
			}
			if m.Cost != nil {
				in, out := m.Cost.Input, m.Cost.MaxOutput()
				mj.InputPerMTok, mj.OutputPerMTok = &in, &out
				mj.Tier, mj.TierLabel = catalog.Tier(out), catalog.TierLabel(m)
			}
			pj.Models = append(pj.Models, mj)
		}
		out.Providers = append(out.Providers, pj)
	}
	return out
}
