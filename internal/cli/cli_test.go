package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/cli"
)

// env is one docket invocation's environment: the database plus, for agent
// commands, which task and role the caller is.
type env struct {
	t    *testing.T
	db   string
	repo string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "frk_portal")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, db: filepath.Join(dir, "tasks.db"), repo: repo}
}

func (e *env) run(vars map[string]string, args ...string) (string, string, int) {
	e.t.Helper()
	getenv := func(k string) string {
		if k == "DOCKET_DB" {
			return e.db
		}
		return vars[k]
	}
	var out, errb bytes.Buffer
	code := cli.Run(e.t.Context(), args, getenv, &out, &errb)
	return out.String(), errb.String(), code
}

// ok runs a command that must succeed and returns its stdout.
func (e *env) ok(vars map[string]string, args ...string) string {
	e.t.Helper()
	out, errs, code := e.run(vars, args...)
	if code != 0 {
		e.t.Fatalf("docket %s: exit %d: %s", strings.Join(args, " "), code, errs)
	}
	return out
}

func (e *env) add(args ...string) string {
	e.t.Helper()
	return strings.TrimSpace(e.ok(nil, append([]string{"add", "--repo", e.repo}, args...)...))
}

type finding struct{ Level, Text string }

type task struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	Round    int       `json:"round"`
	Status   string    `json:"status"`
	NeedsYou *string   `json:"needs_you"`
	Proof    string    `json:"proof"`
	Findings []finding `json:"findings"`
	Feedback []string  `json:"feedback"`
}

func (e *env) show(id string) task {
	e.t.Helper()
	var tk task
	if err := json.Unmarshal([]byte(e.ok(nil, "show", id, "--json")), &tk); err != nil {
		e.t.Fatal(err)
	}
	return tk
}

func (e *env) wantState(id, state string) {
	e.t.Helper()
	if got := e.show(id).State; got != state {
		e.t.Fatalf("%s: state %q, want %q", id, got, state)
	}
}

func worker(id string) map[string]string {
	return map[string]string{"DOCKET_TASK": id, "DOCKET_ROLE": "worker"}
}
func reviewer(id string) map[string]string {
	return map[string]string{"DOCKET_TASK": id, "DOCKET_ROLE": "reviewer"}
}

func (e *env) proof() string {
	e.t.Helper()
	p := filepath.Join(e.t.TempDir(), "proof.md")
	if err := os.WriteFile(p, []byte("# Done\nTests pass."), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestReviewFailFixPassAccept(t *testing.T) {
	e := newEnv(t)
	id := e.add("Cache the lists", "--start", "auto")
	if id != "FP-1" {
		t.Fatalf("id %q, want FP-1 (prefix from frk_portal)", id)
	}
	e.wantState(id, "running")

	e.ok(worker(id), "status", "tests green")
	if s := e.show(id).Status; s != "tests green" {
		t.Fatalf("status %q", s)
	}

	e.ok(worker(id), "ready", "--proof", e.proof())
	if tk := e.show(id); tk.State != "review" || tk.Round != 1 || tk.Proof == "" {
		t.Fatalf("after ready: %+v", tk)
	}

	e.ok(reviewer(id), "finding", "major", "cache never expires")
	e.ok(reviewer(id), "verdict", "fail")
	e.wantState(id, "running")

	e.ok(worker(id), "ready", "--proof", e.proof())
	if tk := e.show(id); tk.State != "review" || tk.Round != 2 {
		t.Fatalf("second review: %+v", tk)
	}
	e.ok(reviewer(id), "verdict", "pass")
	tk := e.show(id)
	if tk.State != "ready" || tk.NeedsYou == nil || *tk.NeedsYou != "accept" {
		t.Fatalf("after pass: %+v", tk)
	}

	e.ok(nil, "accept", id)
	e.wantState(id, "done")
}

func TestReviewRoundsExhaustedGoesReadyWithFindings(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	for range 2 { // default: one fix round, so the second blocking review stops
		e.ok(worker(id), "ready", "--proof", e.proof())
		e.ok(reviewer(id), "finding", "blocker", "breaks login")
		e.ok(reviewer(id), "verdict", "fail")
	}
	tk := e.show(id)
	if tk.State != "ready" || len(tk.Findings) != 2 {
		t.Fatalf("got %+v, want ready with both findings", tk)
	}
}

func TestFailWithOnlyMinorFindingsGoesReady(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "minor", "naming")
	e.ok(reviewer(id), "verdict", "fail")
	e.wantState(id, "ready")
}

func TestReviewOffSkipsReview(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto", "--review", "off")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.wantState(id, "ready")
}

func TestRejectSendsBackWithFeedback(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto", "--review", "off")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(nil, "reject", id, "also handle the empty list")
	tk := e.show(id)
	if tk.State != "running" || len(tk.Feedback) != 1 {
		t.Fatalf("got %+v", tk)
	}
}

func TestForbiddenTransitionLeavesStateAlone(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	if _, _, code := e.run(nil, "accept", id); code != 2 {
		t.Fatalf("accept on running: exit %d, want 2", code)
	}
	e.wantState(id, "running")
}

func TestAgentCommandsCheckTheRole(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	cases := []struct {
		vars map[string]string
		args []string
	}{
		{nil, []string{"status", "hi"}},
		{reviewer(id), []string{"ready", "--proof", e.proof()}},
		{worker(id), []string{"verdict", "pass"}},
		{worker(id), []string{"finding", "major", "x"}},
	}
	for _, c := range cases {
		if _, _, code := e.run(c.vars, c.args...); code == 0 {
			t.Errorf("%v as %v: accepted, want refused", c.args, c.vars)
		}
	}
	e.wantState(id, "running")
}

func TestQueueFillsFreeSlotsNextFirst(t *testing.T) {
	e := newEnv(t)
	var ids []string
	for i := range 5 {
		ids = append(ids, e.add(fmt.Sprint("t", i), "--start", "auto"))
	}
	e.wantState(ids[3], "running") // 4 slots by default
	e.wantState(ids[4], "queued")

	idea := e.add("idea") // manual by default: stays todo
	e.wantState(idea, "todo")
	e.ok(nil, "start", idea, "--next")
	e.wantState(idea, "queued")

	e.ok(nil, "cancel", ids[0])
	e.wantState(idea, "running")
	e.wantState(ids[4], "queued")
}

func TestConcurrentAddsGetDistinctIDs(t *testing.T) {
	e := newEnv(t)
	e.add("warm up") // creates the schema before the race
	const n = 20
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			out, errs, code := e.run(nil, "add", "--repo", e.repo, "x")
			if code != 0 {
				t.Errorf("add %d: exit %d: %s", i, code, errs)
			}
			ids[i] = strings.TrimSpace(out)
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate id %s in %v", id, ids)
		}
		seen[id] = true
	}
}

// Read-modify-write commands racing on one task must not lose an update.
func TestConcurrentFindingsAreAllKept(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if _, errs, code := e.run(reviewer(id), "finding", "minor", fmt.Sprint("f", i)); code != 0 {
				t.Errorf("finding %d: exit %d: %s", i, code, errs)
			}
		})
	}
	wg.Wait()
	if got := len(e.show(id).Findings); got != n {
		t.Fatalf("%d findings kept, want %d", got, n)
	}
}
