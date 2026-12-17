// Package catalog is the cached copy of models.dev's api.json: the model
// catalog docket lists (`docket models`) and reads to label models with a
// price-derived tier (`docket agents`). The catalog is display-only — it
// never picks a model, only a person does — and docket never needs the
// network at runtime: the fetch happens once per TTL into a cache file and
// every reader falls back to the cache when offline.
//
// The fetch goes through act.Spawn, the one subprocess choke point (ADR
// 0012), so the child runs under LC_ALL=C with a timeout.
package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DnzzL/herdr-docket/internal/act"
)

// DefaultURL is models.dev's catalog; DOCKET_MODELS_URL overrides it (tests
// point it at a loopback server — unit tests never hit the network).
const DefaultURL = "https://models.dev/api.json"

// TTL is how long the cache file is fresh; past it, a read refetches.
const TTL = 24 * time.Hour

// FetchTimeout caps one fetch.
const FetchTimeout = 30 * time.Second

// CachePath is the cache file inside docket's data dir (the dir of tasks.db,
// ~/.local/share/docket by default).
func CachePath(dataDir string) string { return filepath.Join(dataDir, "models.json") }

// Catalog is models.dev's api.json: provider id -> provider.
type Catalog map[string]Provider

type Provider struct {
	ID     string           `json:"id"`
	Name   string           `json:"name"`
	Doc    string           `json:"doc,omitempty"`
	Models map[string]Model `json:"models"`
}

type Model struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Description      string            `json:"description,omitempty"`
	Reasoning        bool              `json:"reasoning,omitempty"`
	ReasoningOptions []ReasoningOption `json:"reasoning_options,omitempty"`
	ToolCall         bool              `json:"tool_call,omitempty"`
	Limit            Limit             `json:"limit"`
	Cost             *Cost             `json:"cost,omitempty"`
}

type ReasoningOption struct {
	Type   string   `json:"type"` // effort | toggle | budget_tokens
	Values []string `json:"values,omitempty"`
	Min    *float64 `json:"min,omitempty"`
	Max    *float64 `json:"max,omitempty"`
}

type Limit struct {
	Context int64 `json:"context"`
	Output  int64 `json:"output"`
	Input   int64 `json:"input,omitempty"`
}

// Cost is the price per million tokens. Tiers is the per-context-length
// variant some providers publish instead of one flat price.
type Cost struct {
	Input      float64    `json:"input"`
	Output     float64    `json:"output"`
	CacheRead  float64    `json:"cache_read,omitempty"`
	CacheWrite float64    `json:"cache_write,omitempty"`
	Tiers      []CostTier `json:"tiers,omitempty"`
}

type CostTier struct {
	ContextLimit int64   `json:"context_limit,omitempty"`
	Input        float64 `json:"input"`
	Output       float64 `json:"output"`
}

// MaxOutput is the highest output price across the tiers (the flat one when
// there are none): the conservative price for tier derivation.
func (c *Cost) MaxOutput() float64 {
	out := c.Output
	for _, t := range c.Tiers {
		out = max(out, t.Output)
	}
	return out
}

// Parse decodes an api.json body.
func Parse(body []byte) (Catalog, error) {
	var cat Catalog
	if err := json.Unmarshal(body, &cat); err != nil {
		return nil, fmt.Errorf("catalog: %v", err)
	}
	if len(cat) == 0 {
		return nil, errors.New("catalog: no providers")
	}
	return cat, nil
}

// Cache is the cache file: when the api.json was fetched, from where, and the
// parsed catalog.
type Cache struct {
	FetchedAt time.Time
	Source    string
	Catalog   Catalog
}

// fileCache is the on-disk wrapper (api.json itself has no timestamp).
type fileCache struct {
	FetchedAt time.Time       `json:"fetched_at"`
	Source    string          `json:"source"`
	API       json.RawMessage `json:"api"`
}

// Fresh reports whether the cache is within the TTL at now.
func (c *Cache) Fresh(now time.Time) bool {
	age := now.Sub(c.FetchedAt)
	return age >= 0 && age < TTL
}

// LoadFile reads and parses the cache file.
func LoadFile(path string) (*Cache, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fc fileCache
	if err := json.Unmarshal(b, &fc); err != nil {
		return nil, fmt.Errorf("cache %s: %v", path, err)
	}
	cat, err := Parse(fc.API)
	if err != nil {
		return nil, fmt.Errorf("cache %s: %v", path, err)
	}
	return &Cache{FetchedAt: fc.FetchedAt, Source: fc.Source, Catalog: cat}, nil
}

// Write saves the cache atomically (temp file + rename).
func (c *Cache) Write(path string) error {
	api, err := json.Marshal(c.Catalog)
	if err != nil {
		return err
	}
	b, err := json.Marshal(fileCache{FetchedAt: c.FetchedAt, Source: c.Source, API: api})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".models-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // renamed below on success
	if _, err := tmp.Write(b); err != nil {
		tmp.Close() //nolint:errcheck
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Options are what Resolve needs; zero values are the defaults.
type Options struct {
	URL       string        // DefaultURL when empty
	CachePath string        // required
	Refresh   bool          // force a fetch even with a fresh cache
	Now       time.Time     // time.Now() when zero
	Timeout   time.Duration // FetchTimeout when zero
	Stderr    io.Writer     // fallback notes
}

// Result says where the catalog came from.
type Result struct {
	Cache     *Cache
	Refreshed bool // fetched and saved this call
	Fallback  bool // the fetch failed; the cache (any age) was used
}

// Resolve returns the catalog: the fresh cache when there is one, else one
// fetch (30s, through act.Spawn) saved into the cache; on fetch failure the
// cache of any age is used and Fallback is set — with no cache at all it is
// an error ("no cache yet"). Unit tests point URL at a loopback server, never
// at the network.
func Resolve(ctx context.Context, o Options) (*Result, error) {
	if o.URL == "" {
		o.URL = DefaultURL
	}
	if o.Timeout == 0 {
		o.Timeout = FetchTimeout
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	cached, cacheErr := LoadFile(o.CachePath)
	if cacheErr != nil && !errors.Is(cacheErr, fs.ErrNotExist) {
		o.note("cache %s unreadable (%v), refetching", o.CachePath, cacheErr)
		cached = nil
	}
	if cached != nil && !o.Refresh && cached.Fresh(o.Now) {
		return &Result{Cache: cached}, nil
	}
	body, err := Fetch(ctx, o.URL, o.Timeout)
	if err == nil {
		var cat Catalog
		if cat, err = Parse(body); err == nil {
			c := &Cache{FetchedAt: o.Now, Source: o.URL, Catalog: cat}
			if werr := c.Write(o.CachePath); werr != nil {
				o.note("could not write the cache %s: %v", o.CachePath, werr)
			}
			return &Result{Cache: c, Refreshed: true}, nil
		}
	}
	if cached != nil {
		o.note("catalog fetch failed (%v); using the cache from %s", err, cached.FetchedAt.Format(time.RFC3339))
		return &Result{Cache: cached, Fallback: true}, nil
	}
	if o.Refresh {
		return nil, fmt.Errorf("no cache yet at %s and the refresh fetch failed: %v", o.CachePath, err)
	}
	return nil, fmt.Errorf("no cache yet at %s and the fetch failed: %v — run docket models --refresh when online", o.CachePath, err)
}

func (o Options) note(format string, a ...any) {
	if o.Stderr != nil {
		fmt.Fprintf(o.Stderr, "docket: "+format+"\n", a...)
	}
}

// Fetch downloads url through act.Spawn — the one subprocess choke point
// (ADR 0012), so the child runs under LC_ALL=C — with a timeout. Like
// RunShell, the timeout kills the whole process group and a WaitDelay keeps a
// child holding the pipes from hanging the call past it.
func Fetch(ctx context.Context, url string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	secs := max(int(timeout.Seconds()), 1)
	cmd := act.Spawn(ctx, "", "curl", "-fsSL", "--max-time", strconv.Itoa(secs), url)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		if ctx.Err() != nil {
			msg += fmt.Sprintf(" (killed: %v after %s)", ctx.Err(), timeout)
		}
		return nil, fmt.Errorf("fetch %s: %v: %s", url, err, msg)
	}
	return out.Bytes(), nil
}

// Tier thresholds on the output price per MTok, documented in README:
// under $1 is cheap, under $10 standard, else premium.
const (
	cheapMaxOutput    = 1.0
	standardMaxOutput = 10.0
)

// Tier derives the display-only tier from the output price per MTok.
func Tier(outputPerMTok float64) string {
	switch {
	case outputPerMTok < cheapMaxOutput:
		return "cheap"
	case outputPerMTok < standardMaxOutput:
		return "standard"
	default:
		return "premium"
	}
}

// TierLabel is the tier with its price, like "premium, $15/MTok" — empty when
// the model has no price. Display only; it never picks a model.
func TierLabel(m Model) string {
	if m.Cost == nil {
		return ""
	}
	out := m.Cost.MaxOutput()
	return Tier(out) + ", " + PriceLabel(out)
}

// PriceLabel formats a per-MTok price: "$15/MTok", "$0.3/MTok".
func PriceLabel(v float64) string {
	return "$" + strconv.FormatFloat(v, 'f', -1, 64) + "/MTok"
}

// ContextLabel formats a context window: 262144 -> "262K".
func ContextLabel(n int64) string {
	if n <= 0 {
		return "?"
	}
	return strconv.FormatInt(n/1000, 10) + "K"
}

// ReasoningLabel summarizes the reasoning options: "effort(none,low,high)",
// "toggle", "budget_tokens(0-32768)"; "yes" when reasoning with no options;
// "" when the model does not reason.
func (m Model) ReasoningLabel() string {
	if !m.Reasoning && len(m.ReasoningOptions) == 0 {
		return ""
	}
	var parts []string
	for _, o := range m.ReasoningOptions {
		switch o.Type {
		case "effort":
			parts = append(parts, "effort("+strings.Join(o.Values, ",")+")")
		case "toggle":
			parts = append(parts, "toggle")
		case "budget_tokens":
			s := "budget_tokens"
			if o.Min != nil || o.Max != nil {
				lo, hi := "0", "?"
				if o.Min != nil {
					lo = strconv.FormatFloat(*o.Min, 'f', -1, 64)
				}
				if o.Max != nil {
					hi = strconv.FormatFloat(*o.Max, 'f', -1, 64)
				}
				s += "(" + lo + "-" + hi + ")"
			}
			parts = append(parts, s)
		default:
			parts = append(parts, o.Type)
		}
	}
	if len(parts) == 0 {
		return "yes"
	}
	return strings.Join(parts, " ")
}

// Efforts flattens the effort reasoning option's values (for JSON consumers).
func (m Model) Efforts() []string {
	for _, o := range m.ReasoningOptions {
		if o.Type == "effort" {
			return o.Values
		}
	}
	return nil
}

// Match names the catalog model behind an agent's model entry: the exact id,
// else an id with the entry as a dash-separated segment ("opus" matches
// "claude-opus-5-5"); the lexicographically greatest id wins among matches,
// so "-latest" and the newest version beat older ones.
func (p Provider) Match(model string) *Model {
	best := ""
	for id := range p.Models {
		if id == model || slices.Contains(strings.Split(id, "-"), model) {
			if id > best {
				best = id
			}
		}
	}
	if best == "" {
		return nil
	}
	m := p.Models[best]
	return &m
}

// SortedProviders returns the catalog's provider ids, sorted.
func (c Catalog) SortedProviders() []string { return slices.Sorted(maps.Keys(c)) }

// SortedModels returns the provider's model ids, sorted.
func (p Provider) SortedModels() []string { return slices.Sorted(maps.Keys(p.Models)) }
