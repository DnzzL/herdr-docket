package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// serveCatalog serves the catalog fixture (a small subset of models.dev's
// api.json) on loopback and counts hits: no test hits the real network.
func serveCatalog(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	body, err := os.ReadFile("../catalog/testdata/api.json")
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write(body) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// catVars points docket at the fixture server.
func catVars(srv *httptest.Server) map[string]string {
	return map[string]string{"DOCKET_MODELS_URL": srv.URL}
}

// docket models fetches the catalog once into the cache
// (<data dir>/models.json, next to tasks.db), then lists from the cache.
func TestModelsFetchesOnceCachesAndLists(t *testing.T) {
	e := newEnv(t)
	srv, hits := serveCatalog(t)
	out := e.ok(catVars(srv), "models", "--provider", "mistral")
	for _, want := range []string{
		"mistral — Mistral (5 models)",
		"devstral-2512",
		"ctx 262K",
		"in $0.3/MTok",
		"out $1.2/MTok",
		"effort(none,low,high,max)",
		"budget_tokens(0-32768)",
		"mistral-large-latest",
		"out $8/MTok",
		"tools",
		"cached",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("models output lacks %q:\n%s", want, out)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d, want 1", hits.Load())
	}
	if _, err := os.Stat(filepath.Join(e.dir, "models.json")); err != nil {
		t.Fatalf("cache file: %v", err)
	}
	// second run: fresh cache, no new fetch
	e.ok(catVars(srv), "models", "--provider", "mistral")
	if hits.Load() != 1 {
		t.Fatalf("fresh cache refetched: hits=%d", hits.Load())
	}
	// --refresh forces the fetch
	e.ok(catVars(srv), "models", "--refresh")
	if hits.Load() != 2 {
		t.Fatalf("--refresh did not refetch: hits=%d", hits.Load())
	}
	// the embed model has no cost: no price shown for it
	out = e.ok(catVars(srv), "models", "--provider", "mistral")
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "mistral-embed") && strings.Contains(l, "$/MTok") {
			t.Errorf("no-cost model shows a price: %q", l)
		}
	}
}

// docket models --json carries the catalog as data: provider, models with
// context, prices, reasoning, tier and whether the agent's list has them.
func TestModelsJSON(t *testing.T) {
	e := newEnv(t)
	srv, _ := serveCatalog(t)
	e.config("[agents.vibe]\ncommand = [\"vibe\", \"--trust\", \"--agent\", \"auto-approve\"]\nmodels = [\"mistral-large-latest\", \"devstral-2512\"]\nprovider = \"mistral\"\n")
	var doc struct {
		Source    string `json:"source"`
		FetchedAt string `json:"fetched_at"`
		Agent     string `json:"agent"`
		Providers []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Models []struct {
				ID        string   `json:"id"`
				Name      string   `json:"name"`
				Context   int64    `json:"context"`
				Output    int64    `json:"output_limit"`
				InMTok    float64  `json:"input_per_mtok"`
				OutMTok   float64  `json:"output_per_mtok"`
				Reasoning bool     `json:"reasoning"`
				Efforts   []string `json:"efforts,omitempty"`
				ToolCall  bool     `json:"tool_call"`
				Tier      string   `json:"tier"`
				TierLabel string   `json:"tier_label"`
				InAgent   bool     `json:"in_agent_models"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(e.ok(catVars(srv), "models", "--agent", "vibe", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Agent != "vibe" || len(doc.Providers) != 1 || doc.Providers[0].ID != "mistral" || doc.FetchedAt == "" {
		t.Fatalf("doc: agent=%q providers=%+v fetched_at=%q", doc.Agent, doc.Providers, doc.FetchedAt)
	}
	byID := map[string]int{}
	for i, m := range doc.Providers[0].Models {
		byID[m.ID] = i
	}
	large := doc.Providers[0].Models[byID["mistral-large-latest"]]
	if !large.InAgent || large.Context != 262144 || large.OutMTok != 8 || large.InMTok != 2 ||
		large.Tier != "standard" || large.TierLabel != "standard, $8/MTok" || !large.ToolCall || large.Reasoning {
		t.Errorf("mistral-large-latest: %+v", large)
	}
	dev := doc.Providers[0].Models[byID["devstral-2512"]]
	if !dev.InAgent || dev.Tier != "standard" || strings.Join(dev.Efforts, ",") != "none,low,high,max" {
		t.Errorf("devstral: %+v", dev)
	}
	embed := doc.Providers[0].Models[byID["mistral-embed"]]
	if embed.InAgent || embed.Tier != "" || embed.TierLabel != "" {
		t.Errorf("embed (no cost): %+v", embed)
	}
	ministral := doc.Providers[0].Models[byID["ministral-3b-2512"]]
	if ministral.InAgent || ministral.Tier != "cheap" || ministral.TierLabel != "cheap, $0.04/MTok" {
		t.Errorf("ministral: %+v", ministral)
	}
}

// --agent lists the agent's provider and marks the models already in the
// agent's `models` list; unknown agent, agent without provider and unknown
// provider are errors; --provider and --agent exclude each other.
func TestModelsAgentFilterAndErrors(t *testing.T) {
	e := newEnv(t)
	srv, _ := serveCatalog(t)
	e.config("[agents.vibe]\ncommand = [\"vibe\", \"--trust\"]\nmodels = [\"mistral-large-latest\"]\nprovider = \"mistral\"\n")
	out := e.ok(catVars(srv), "models", "--agent", "vibe")
	if !strings.Contains(out, "agent vibe") || !strings.Contains(out, "mistral") {
		t.Fatalf("agent header:\n%s", out)
	}
	var marked, plain int
	for _, l := range strings.Split(out, "\n") {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "* mistral-large-latest") {
			marked++
		}
		if strings.HasPrefix(tl, "devstral-2512") {
			plain++
		}
	}
	if marked != 1 || plain != 1 {
		t.Fatalf("marks: marked=%d plain=%d:\n%s", marked, plain, out)
	}
	// pi now has a default provider (mistral): --agent pi lists its catalog
	if out := e.ok(catVars(srv), "models", "--agent", "pi"); !strings.Contains(out, "mistral — Mistral") {
		t.Fatalf("pi models --agent pi must list mistral:\n%s", out)
	}
	if _, errs, code := e.run(catVars(srv), "models", "--agent", "nope"); code == 0 || !strings.Contains(errs, "nope") {
		t.Fatalf("unknown agent: exit %d %q", code, errs)
	}
	if _, errs, code := e.run(catVars(srv), "models", "--provider", "nope"); code == 0 || !strings.Contains(errs, "nope") || !strings.Contains(errs, "not in the catalog") {
		t.Fatalf("unknown provider: exit %d %q", code, errs)
	}
	if _, errs, code := e.run(catVars(srv), "models", "--provider", "mistral", "--agent", "vibe"); code == 0 || !strings.Contains(errs, "not both") {
		t.Fatalf("--provider + --agent: exit %d %q", code, errs)
	}
	// bare docket models lists the providers of the configured agents only
	// (claude's anthropic and vibe's mistral by default) — not every provider
	out = e.ok(catVars(srv), "models")
	if !strings.Contains(out, "mistral — Mistral") || !strings.Contains(out, "anthropic — Anthropic") || strings.Contains(out, "groq") {
		t.Fatalf("bare models must list the agents' providers, not all:\n%s", out)
	}
	if out := e.ok(catVars(srv), "models", "--provider", "groq"); !strings.Contains(out, "llama-3.3-70b-versatile") {
		t.Fatalf("--provider groq:\n%s", out)
	}
}

// ageCache rewrites the cache's fetched_at into the past, so a read tries to
// refetch (and an offline one falls back).
func ageCache(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m["fetched_at"] = time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
	nb, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nb, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Offline: docket models falls back to the cache (exit 0, note on stderr); with
// no cache at all it says "no cache yet" and fails; --refresh offline fails
// non-zero but still lists the cache.
func TestModelsOfflineFallbackAndNoCache(t *testing.T) {
	e := newEnv(t)
	srv, _ := serveCatalog(t)
	e.ok(catVars(srv), "models", "--provider", "mistral") // populate the cache
	ageCache(t, filepath.Join(e.dir, "models.json"))      // stale: a read refetches
	srv.Close()                                           // offline
	vars := map[string]string{"DOCKET_MODELS_URL": srv.URL}
	out, errs, code := e.run(vars, "models", "--provider", "mistral")
	if code != 0 || !strings.Contains(out, "mistral-large-latest") || !strings.Contains(errs, "cache") {
		t.Fatalf("offline with cache: exit %d out %q err %q", code, out, errs)
	}
	// --refresh offline: lists the cache, exits non-zero
	out, errs, code = e.run(vars, "models", "--refresh")
	if code == 0 || !strings.Contains(out, "mistral-large-latest") || !strings.Contains(errs, "refresh") {
		t.Fatalf("refresh offline with cache: exit %d err %q", code, errs)
	}
	// no cache at all + offline: "no cache yet", non-zero, nothing listed
	if err := os.Remove(filepath.Join(e.dir, "models.json")); err != nil {
		t.Fatal(err)
	}
	out, errs, code = e.run(vars, "models", "--provider", "mistral")
	if code == 0 || !strings.Contains(errs, "no cache yet") || strings.Contains(out, "mistral-large-latest") {
		t.Fatalf("offline without cache: exit %d out %q err %q", code, out, errs)
	}
	out, errs, code = e.run(vars, "models", "--refresh")
	if code == 0 || !strings.Contains(errs, "no cache yet") {
		t.Fatalf("refresh offline without cache: exit %d err %q", code, errs)
	}
	if strings.Contains(errs, "run docket models --refresh") {
		t.Fatalf("refresh error suggests running --refresh again: %q", errs)
	}
}

// docket agents derives tiers from the catalog's output price for agents with
// a provider ("opus (premium, $20/MTok)"); a hand-set [agents.*.tiers] wins;
// without a cache the output is unchanged; --json gains only "provider" and the
// derived "tiers" entries.
func TestAgentsDerivedTiersFromCatalog(t *testing.T) {
	e := newEnv(t)
	srv, _ := serveCatalog(t)
	e.config("[agents.claude]\ncommand = [\"claude\", \"--model\", \"{model}\", \"--effort\", \"{effort}\"]\nmodels = [\"opus\", \"haiku\", \"fable\"]\nprovider = \"anthropic\"\n")
	// no cache yet: unchanged output, no derived tiers
	out := e.ok(catVars(srv), "agents")
	if !strings.Contains(out, "models: opus, haiku, fable  effort: yes  provider: anthropic") {
		t.Fatalf("no cache, provider shown, no tiers:\n%s", out)
	}
	// populate the cache, then agents derives tiers: opus -> claude-opus-5-5
	// ($20/MTok output -> premium), haiku -> claude-haiku-4-5 ($5 -> standard)
	e.ok(catVars(srv), "models", "--provider", "anthropic")
	out = e.ok(catVars(srv), "agents")
	if !strings.Contains(out, "models: opus (premium, $20/MTok), haiku (standard, $5/MTok), fable  effort: yes  provider: anthropic") {
		t.Fatalf("derived tiers:\n%s", out)
	}
	var doc struct {
		Agents []struct {
			Name     string            `json:"name"`
			Provider string            `json:"provider"`
			Models   []string          `json:"models"`
			Tiers    map[string]string `json:"tiers"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(e.ok(catVars(srv), "agents", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	byName := map[string]int{}
	for i, a := range doc.Agents {
		byName[a.Name] = i
	}
	cl := doc.Agents[byName["claude"]]
	if cl.Provider != "anthropic" || cl.Tiers["opus"] != "premium, $20/MTok" || cl.Tiers["haiku"] != "standard, $5/MTok" || cl.Tiers["fable"] != "" {
		t.Fatalf("claude json: %+v", cl)
	}
	// a hand-set tier overrides the derived one
	e.config("[agents.claude]\ncommand = [\"claude\", \"--model\", \"{model}\", \"--effort\", \"{effort}\"]\nmodels = [\"opus\", \"haiku\"]\nprovider = \"anthropic\"\n[agents.claude.tiers]\nopus = \"flagship\"\n")
	out = e.ok(catVars(srv), "agents")
	if !strings.Contains(out, "opus (flagship), haiku (standard, $5/MTok)") {
		t.Fatalf("hand-set tier must win:\n%s", out)
	}
}

// [agents.<name>] provider is a models.dev provider id: lowercase, starting
// with a letter or digit. Anything else is rejected at config load; it stays
// a file-only key (no docket settings key touches it).
func TestProviderKeyValidatedAndFileOnly(t *testing.T) {
	e := newEnv(t)
	e.config(claudeBlock + "provider = \"Not A Provider!\"\n")
	if _, errs, code := e.run(nil, "agents"); code == 0 || !strings.Contains(errs, "agents.claude.provider") {
		t.Fatalf("bad provider accepted: exit %d %q", code, errs)
	}
	e.config(claudeBlock + "provider = \"anthropic\"\n")
	if _, errs, code := e.run(nil, "settings", "set", "agents.claude.provider", "mistral"); code == 0 || !strings.Contains(errs, "unknown setting") {
		t.Fatalf("settings accepted a provider: exit %d %q", code, errs)
	}
	if out := e.ok(nil, "agents"); !strings.Contains(out, "provider: anthropic") {
		t.Fatalf("provider not shown:\n%s", out)
	}
}
