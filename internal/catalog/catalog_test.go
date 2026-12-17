package catalog

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fixture is a small subset of https://models.dev/api.json — two providers,
// a few models, including one without cost and every reasoning option type.
const fixture = "testdata/api.json"

func fixtureBody(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// serveFixture serves the fixture and counts the hits, so a test can prove
// the cache is read instead of refetched. No test ever hits the real network:
// every fetch goes to this loopback server, or to a closed one (offline).
func serveFixture(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write(fixtureBody(t)) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestParseFixture(t *testing.T) {
	cat, err := Parse(fixtureBody(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(cat) != 3 {
		t.Fatalf("providers: %d, want 3", len(cat))
	}
	m := cat["mistral"]
	if m.Name != "Mistral" || len(m.Models) != 5 {
		t.Fatalf("mistral: %+v", m)
	}
	d := m.Models["devstral-2512"]
	if !d.Reasoning || !d.ToolCall || len(d.ReasoningOptions) != 1 ||
		d.ReasoningOptions[0].Type != "effort" || strings.Join(d.ReasoningOptions[0].Values, ",") != "none,low,high,max" {
		t.Fatalf("devstral: %+v", d)
	}
	if d.Limit.Context != 262144 || d.Limit.Output != 131072 {
		t.Fatalf("devstral limit: %+v", d.Limit)
	}
	if d.Cost == nil || d.Cost.Input != 0.3 || d.Cost.Output != 1.2 {
		t.Fatalf("devstral cost: %+v", d.Cost)
	}
	if e := m.Models["mistral-embed"]; e.Cost != nil {
		t.Fatalf("embed has no cost: %+v", e.Cost)
	}
	if b := m.Models["magistral-medium-latest"].ReasoningOptions[0]; b.Type != "budget_tokens" || b.Min == nil || *b.Min != 0 || *b.Max != 32768 {
		t.Fatalf("budget_tokens option: %+v", b)
	}
	if _, err := Parse([]byte(`{}`)); err == nil {
		t.Fatalf("an empty catalog parsed")
	}
	if _, err := Parse([]byte(`not json`)); err == nil {
		t.Fatalf("garbage parsed")
	}
}

func TestResolveFetchesOnceThenCaches(t *testing.T) {
	srv, hits := serveFixture(t)
	dir := t.TempDir()
	path := CachePath(dir)
	ctx := context.Background()

	r1, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Refreshed || r1.Fallback || hits.Load() != 1 {
		t.Fatalf("first resolve: refreshed=%v fallback=%v hits=%d", r1.Refreshed, r1.Fallback, hits.Load())
	}
	if r1.Cache.Catalog["mistral"].Name != "Mistral" || r1.Cache.Source != srv.URL {
		t.Fatalf("cache: %+v", r1.Cache)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		t.Fatalf("cache file: %v", err)
	}
	// a second call within the TTL reads the cache: no new fetch
	r2, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now()})
	if err != nil || r2.Refreshed || r2.Fallback || hits.Load() != 1 {
		t.Fatalf("second resolve: %+v hits=%d err=%v", r2, hits.Load(), err)
	}
	// --refresh forces a fetch even with a fresh cache
	r3, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Refresh: true, Now: time.Now()})
	if err != nil || !r3.Refreshed || hits.Load() != 2 {
		t.Fatalf("refresh: %+v hits=%d err=%v", r3, hits.Load(), err)
	}
}

func TestResolveRefetchesWhenStale(t *testing.T) {
	srv, hits := serveFixture(t)
	dir := t.TempDir()
	path := CachePath(dir)
	ctx := context.Background()
	if _, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// age the cache past the TTL by rewriting it with an old fetched_at
	c, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c.FetchedAt = time.Now().Add(-TTL - time.Minute)
	if err := c.Write(path); err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now()})
	if err != nil || !r.Refreshed || hits.Load() != 2 {
		t.Fatalf("stale cache not refetched: %+v hits=%d err=%v", r, hits.Load(), err)
	}
	if got := time.Since(r.Cache.FetchedAt); got > time.Minute {
		t.Fatalf("fetched_at not refreshed: %v ago", got)
	}
	// 23h old is still fresh
	c.FetchedAt = time.Now().Add(-23 * time.Hour)
	if err := c.Write(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now()}); err != nil || hits.Load() != 2 {
		t.Fatalf("23h-old cache refetched: hits=%d err=%v", hits.Load(), err)
	}
}

func TestResolveOfflineFallsBackToCache(t *testing.T) {
	srv, hits := serveFixture(t)
	dir := t.TempDir()
	path := CachePath(dir)
	ctx := context.Background()
	if _, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// age the cache past the TTL so the offline read tries to refetch
	c, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c.FetchedAt = time.Now().Add(-TTL - time.Minute)
	if err := c.Write(path); err != nil {
		t.Fatal(err)
	}
	srv.Close() // offline: connections refused
	var notes strings.Builder
	r, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Now: time.Now(), Stderr: &notes})
	if err != nil {
		t.Fatalf("offline with a cache must not fail: %v", err)
	}
	if !r.Fallback || r.Refreshed || hits.Load() != 1 {
		t.Fatalf("offline fallback: %+v hits=%d", r, hits.Load())
	}
	if !strings.Contains(notes.String(), "cache") {
		t.Fatalf("no fallback note on stderr: %q", notes.String())
	}
	// --refresh offline with a cache: still the cache, flagged as fallback
	r2, err := Resolve(ctx, Options{URL: srv.URL, CachePath: path, Refresh: true, Now: time.Now(), Stderr: &notes})
	if err != nil || !r2.Fallback {
		t.Fatalf("refresh offline: %+v err=%v", r2, err)
	}
}

func TestResolveOfflineWithoutCacheFails(t *testing.T) {
	srv, _ := serveFixture(t)
	url := srv.URL
	srv.Close() // offline before the first fetch
	dir := t.TempDir()
	path := CachePath(dir)
	_, err := Resolve(context.Background(), Options{URL: url, CachePath: path, Now: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "no cache yet") {
		t.Fatalf("want a 'no cache yet' error, got %v", err)
	}
	// a plain read may suggest --refresh — that is the useful hint here
	if !strings.Contains(err.Error(), "run docket models --refresh when online") {
		t.Fatalf("plain read lacks the --refresh hint: %v", err)
	}
	// with --refresh the hint must not tell the user to run the command they just ran
	_, err = Resolve(context.Background(), Options{URL: url, CachePath: path, Refresh: true, Now: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "no cache yet") || !strings.Contains(err.Error(), "refresh") {
		t.Fatalf("refresh offline without cache: %v", err)
	}
	if strings.Contains(err.Error(), "run docket models --refresh") {
		t.Fatalf("refresh error suggests running --refresh again: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a failed fetch wrote a cache: %v", err)
	}
}

func TestResolveHTTPErrorFallsBackLikeOffline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	path := CachePath(dir)
	// seed a cache through a good server first
	good, _ := serveFixture(t)
	if _, err := Resolve(context.Background(), Options{URL: good.URL, CachePath: path, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(context.Background(), Options{URL: srv.URL, CachePath: path, Refresh: true, Now: time.Now()})
	if err != nil || !r.Fallback || r.Cache.Catalog["mistral"].Name != "Mistral" {
		t.Fatalf("500 with cache: %+v err=%v", r, err)
	}
}

func TestCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := CachePath(dir)
	cat, err := Parse(fixtureBody(t))
	if err != nil {
		t.Fatal(err)
	}
	c := &Cache{FetchedAt: time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC), Source: "https://models.dev/api.json", Catalog: cat}
	if err := c.Write(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.FetchedAt.Equal(c.FetchedAt) || got.Source != c.Source || len(got.Catalog) != 3 {
		t.Fatalf("round trip: %+v", got)
	}
	if !got.Fresh(time.Date(2026, 12, 18, 17, 59, 0, 0, time.UTC)) {
		t.Fatalf("23h59m old should be fresh")
	}
	if got.Fresh(time.Date(2026, 12, 18, 18, 0, 1, 0, time.UTC)) {
		t.Fatalf("24h0m1s old should be stale")
	}
	if _, err := LoadFile(filepath.Join(dir, "nope.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing cache: %v", err)
	}
	if _, err := LoadFile(fixture); err == nil {
		t.Fatalf("a bare api.json (no cache wrapper) must not load as a cache")
	}
}

// Tier derivation from the output price per MTok: < $1 cheap, < $10 standard,
// else premium — the thresholds README documents.
func TestTierFromOutputPrice(t *testing.T) {
	for _, tc := range []struct {
		out  float64
		tier string
		want string
	}{
		{0, "cheap", "cheap, $0/MTok"},
		{0.04, "cheap", "cheap, $0.04/MTok"},
		{0.99, "cheap", "cheap, $0.99/MTok"},
		{1, "standard", "standard, $1/MTok"}, // the boundary is strict: < $1 is cheap
		{1.2, "standard", "standard, $1.2/MTok"},
		{9.99, "standard", "standard, $9.99/MTok"},
		{10, "premium", "premium, $10/MTok"},
		{15, "premium", "premium, $15/MTok"},
		{20, "premium", "premium, $20/MTok"},
	} {
		m := Model{Cost: &Cost{Input: tc.out, Output: tc.out}}
		if got := Tier(tc.out); got != tc.tier {
			t.Errorf("Tier(%v) = %q, want %q", tc.out, got, tc.tier)
		}
		if got := TierLabel(m); got != tc.want {
			t.Errorf("TierLabel(out %v) = %q, want %q", tc.out, got, tc.want)
		}
	}
	if got := TierLabel(Model{}); got != "" {
		t.Errorf("no cost, no label: %q", got)
	}
	// tiered pricing (per-context-length cost): the highest output price decides
	mt := Model{Cost: &Cost{Input: 1, Output: 2, Tiers: []CostTier{{ContextLimit: 200000, Input: 3, Output: 12}}}}
	if got := TierLabel(mt); got != "premium, $12/MTok" {
		t.Errorf("tiered: %q", got)
	}
}

// Match names the catalog model behind an agent's model entry: the exact id,
// else an id with the entry as a dash-separated segment ("opus" matches
// "claude-opus-5-5"); the lexicographically greatest id wins, so "-latest"
// and the newest version beat older ones.
func TestProviderMatch(t *testing.T) {
	cat, err := Parse(fixtureBody(t))
	if err != nil {
		t.Fatal(err)
	}
	ant := cat["anthropic"]
	for model, want := range map[string]string{
		"opus":              "claude-opus-5-5", // not claude-opus-4-5
		"claude-opus-4-5":   "claude-opus-4-5", // exact id
		"haiku":             "claude-haiku-4-5",
		"sonnet":            "claude-sonnet-4-6",
		"claude-sonnet-9-9": "",
		"nope":              "",
	} {
		m := ant.Match(model)
		if want == "" {
			if m != nil {
				t.Errorf("Match(%q) = %q, want nil", model, m.ID)
			}
			continue
		}
		if m == nil || m.ID != want {
			t.Errorf("Match(%q) = %+v, want %s", model, m, want)
		}
	}
	mis := cat["mistral"]
	if m := mis.Match("large"); m == nil || m.ID != "mistral-large-latest" {
		t.Errorf("Match(large) = %+v", m)
	}
	if m := mis.Match("mistral-large-latest"); m == nil || m.ID != "mistral-large-latest" {
		t.Errorf("exact: %+v", m)
	}
}

func TestLabels(t *testing.T) {
	cat, err := Parse(fixtureBody(t))
	if err != nil {
		t.Fatal(err)
	}
	d := cat["mistral"].Models["devstral-2512"]
	if got := d.ReasoningLabel(); got != "effort(none,low,high,max)" {
		t.Errorf("devstral reasoning: %q", got)
	}
	if got := cat["mistral"].Models["magistral-medium-latest"].ReasoningLabel(); got != "budget_tokens(0-32768)" {
		t.Errorf("magistral reasoning: %q", got)
	}
	if got := cat["anthropic"].Models["claude-sonnet-4-6"].ReasoningLabel(); got != "toggle" {
		t.Errorf("sonnet reasoning: %q", got)
	}
	if got := cat["mistral"].Models["mistral-large-latest"].ReasoningLabel(); got != "" {
		t.Errorf("no reasoning: %q", got)
	}
	if got := ContextLabel(262144); got != "262K" {
		t.Errorf("ctx 262144: %q", got)
	}
	if got := ContextLabel(1048576); got != "1048K" {
		t.Errorf("ctx 1048576: %q", got)
	}
	if got := PriceLabel(0.3); got != "$0.3/MTok" {
		t.Errorf("price 0.3: %q", got)
	}
	if got := PriceLabel(15); got != "$15/MTok" {
		t.Errorf("price 15: %q", got)
	}
}

func TestCachePath(t *testing.T) {
	if got := CachePath("/home/x/.local/share/docket"); got != "/home/x/.local/share/docket/models.json" {
		t.Fatalf("CachePath: %q", got)
	}
}

// The fetch goes through act.Spawn, the one choke point (ADR 0012): here the
// "server" is a spawned shell that reports the LC_ALL it saw, so the test
// proves the fetch child runs under LC_ALL=C whatever the parent says.
func TestFetchChildRunsUnderLCAllC(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	lclog := filepath.Join(dir, "lc")
	// a fake curl: record LC_ALL, then serve the fixture body
	script := "#!/bin/sh\nprintf %s \"$LC_ALL\" >> " + lclog + "\ncat " + fixture + "\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, parent := range []string{"", "C", "fr_FR.UTF-8"} {
		t.Setenv("LC_ALL", parent)
		os.Remove(lclog)
		body, err := Fetch(context.Background(), "http://unused.invalid/api.json", 5*time.Second)
		if err != nil {
			t.Fatalf("fetch (parent LC_ALL=%q): %v", parent, err)
		}
		if _, err := Parse(body); err != nil {
			t.Fatalf("parse: %v", err)
		}
		b, _ := os.ReadFile(lclog)
		if string(b) != "C" {
			t.Fatalf("fetch child saw LC_ALL=%q, want C (parent %q)", string(b), parent)
		}
	}
}

func TestFetchTimeoutAndFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// a fake curl that hangs: the timeout must kill it
	hang := "#!/bin/sh\nsleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(hang), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	start := time.Now()
	if _, err := Fetch(context.Background(), "http://unused.invalid/x", 300*time.Millisecond); err == nil {
		t.Fatalf("a hanging fetch succeeded")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("timeout took %v", d)
	}
	// a fake curl that fails with a message: the error carries it
	fail := "#!/bin/sh\necho 'curl: (6) Could not resolve host' >&2\nexit 6\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(fail), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Fetch(context.Background(), "http://unused.invalid/x", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "Could not resolve host") || !strings.Contains(err.Error(), "http://unused.invalid/x") {
		t.Fatalf("error lacks the url or curl's message: %v", err)
	}
	fmt.Fprintln(os.Stderr, "ok") // keep fmt imported if unused above
}
