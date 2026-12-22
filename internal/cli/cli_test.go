package cli_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/cli"
	_ "modernc.org/sqlite"
)

// env is one docket invocation's environment: the database plus, for agent
// commands, which task and role the caller is.
type env struct {
	t    *testing.T
	dir  string
	db   string
	repo string
	hc   string // the fake hc's folder: its log, its counters
	cfg  string
}

// fakeHC stands in for herdr-core: it logs each call, hands out terminal
// addresses t1, t2…, reports a terminal dead once dead-<addr> exists, and
// fails every run once fail-run exists.
const fakeHC = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKEHC/log"
case "$1" in
run)
  [ -e "$FAKEHC/fail-run" ] && { echo "no such program" >&2; exit 1; }
  n=$(cat "$FAKEHC/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$FAKEHC/n"
  echo "{\"address\":\"t$n\"}" ;;
get)
  [ -e "$FAKEHC/down" ] && { echo "core not running" >&2; exit 1; }
  [ -e "$FAKEHC/gone-$2" ] && { echo '{"error":{"kind":"not_found"}}'; exit 3; }
  if [ -e "$FAKEHC/dead-$2" ]; then echo '{"state":"finished"}'
  elif [ -e "$FAKEHC/busy-$2" ]; then echo '{"state":"live","status":{"state":"working"}}'
  else echo '{"state":"live","status":{"state":"idle"}}'; fi ;;
kill)
  # the real hc ends the terminal's process tree, the caller's included when
  # docket runs inside it: selfkill makes the fake kill its parent, docket
  [ -e "$FAKEHC/selfkill" ] && kill -9 $PPID
  # kill-fails makes the kill fail: the terminal would still be running
  [ -e "$FAKEHC/kill-fails" ] && { echo "cannot kill $2" >&2; exit 1; }
  exit 0 ;;
esac
`

// fakeGH stands in for the GitHub CLI: it logs each call and answers
// "pr create" with a pull request URL. "pr merge" runs $FAKEHC/on-merge if a
// test wrote one: the merge GitHub would do.
const fakeGH = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKEHC/gh.log"
[ "$1 $2" = "pr create" ] && echo "https://github.com/acme/portal/pull/7"
[ "$1 $2" = "pr merge" ] && [ -e "$FAKEHC/on-merge" ] && sh "$FAKEHC/on-merge"
if [ "$1 $2" = "pr view" ]; then [ -e "$FAKEHC/pr-state" ] || { echo "no forge" >&2; exit 1; }
  printf '{"state":"%s","headRefOid":"%s"}\n' "$(cat "$FAKEHC/pr-state")" "$(cat "$FAKEHC/pr-head" 2>/dev/null)"; fi
if [ "$1 $2" = "pr checks" ]; then cat "$FAKEHC/checks" 2>/dev/null || echo '[]'; fi
exit 0
`

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, dir: dir, db: filepath.Join(dir, "tasks.db"),
		repo: filepath.Join(dir, "frk_portal"), hc: filepath.Join(dir, "hc"),
		cfg: filepath.Join(dir, "config.toml")}
	for _, d := range []string{e.repo, e.hc} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(e.hc, "hc"), []byte(fakeHC), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.hc, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", e.hc+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEHC", e.hc)
	e.config("")
	return e
}

// config writes the config file: notifications go to a file, plus extra.
func (e *env) config(extra string) {
	e.t.Helper()
	// extra first: its top-level keys must come before any table
	body := fmt.Sprintf("worktrees = %q\n%s\n[notify]\ncommand = 'printf \"%%s\\n\" \"$DOCKET_TITLE\" >> %s'\n",
		filepath.Join(e.dir, "worktrees"), extra, filepath.Join(e.dir, "notified"))
	if err := os.WriteFile(e.cfg, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(e.dir, name))
	return string(b)
}

func (e *env) hcLog() string {
	b, _ := os.ReadFile(filepath.Join(e.hc, "log"))
	return string(b)
}

func (e *env) run(vars map[string]string, args ...string) (string, string, int) {
	e.t.Helper()
	base := map[string]string{"DOCKET_DB": e.db, "DOCKET_CONFIG": e.cfg, "DOCKET_BIN": "/opt/docket"}
	getenv := func(k string) string {
		if v, ok := vars[k]; ok {
			return v
		}
		return base[k]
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

type finding struct {
	ID                 int
	Level, Text, State string
	Evidence           string
}

type task struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	Terminal string    `json:"terminal"`
	Reviewer string    `json:"reviewer"`
	Worktree string    `json:"worktree"`
	Branch   string    `json:"branch"`
	Base     string    `json:"base"`
	BenchOf  string    `json:"bench_of"`
	Agent    string    `json:"agent"`
	Model    string    `json:"model"`
	Effort   string    `json:"effort"`
	Title    string    `json:"title"`
	Prompt   string    `json:"prompt"`
	Start    string    `json:"start"`
	PR       string    `json:"pr"`
	PRState  string    `json:"pr_state"`
	Round    int       `json:"round"`
	Status   string    `json:"status"`
	NeedsYou *string   `json:"needs_you"`
	Proof    string    `json:"proof"`
	Findings []finding `json:"findings"`
	Feedback []string  `json:"feedback"`
	Heads    []string  `json:"heads"`
	BaseHead string    `json:"base_head"`
	Created  string    `json:"created"`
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
	e.ok(reviewer(id), "resolve", "F1", "fixed", "cache.go:12 sets a TTL")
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
	e.config("[review]\nrounds = 1\n")
	id := e.add("x", "--start", "auto")
	for i := range 2 { // one fix round, so the second blocking review stops
		e.ok(worker(id), "ready", "--proof", e.proof())
		if i == 1 {
			e.ok(reviewer(id), "resolve", "F1", "open", "login.go:9 still breaks")
		}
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

// A finding keeps its id and gets a state; each round marks the earlier open
// ones, and show lists only what is still open.
func TestFindingLifecycle(t *testing.T) {
	e := newEnv(t)
	e.config("[review]\nrounds = 2\n")
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "major", "cache never expires")
	e.ok(reviewer(id), "finding", "blocker", "data loss on reset")
	e.ok(reviewer(id), "verdict", "fail")

	e.ok(worker(id), "ready", "--proof", e.proof())
	// the verdict waits until every earlier open finding is marked
	if _, errs, code := e.run(reviewer(id), "verdict", "pass"); code == 0 || !strings.Contains(errs, "F1, F2") {
		t.Fatalf("verdict with unmarked findings: exit %d, %q", code, errs)
	}
	if _, _, code := e.run(reviewer(id), "resolve", "F3", "fixed", "x"); code == 0 {
		t.Fatal("resolving an unknown finding must fail")
	}
	e.ok(reviewer(id), "resolve", "F1", "fixed", "cache.go:12 sets a TTL")
	e.ok(reviewer(id), "resolve", "F2", "open", "reset.go:30 still drops rows")
	e.ok(reviewer(id), "finding", "minor", "naming")
	if _, _, code := e.run(reviewer(id), "resolve", "F3", "fixed", "x"); code == 0 {
		t.Fatal("a finding of this round is not resolved in the same round")
	}

	out := e.ok(nil, "show", id)
	if strings.Contains(out, "cache never expires") || !strings.Contains(out, "F2 r1 open blocker: data loss on reset") ||
		!strings.Contains(out, "F3 r2 open minor: naming") || !strings.Contains(out, "1 fixed or wontfix findings hidden") {
		t.Fatalf("show must list only open findings:\n%s", out)
	}
	all := e.ok(nil, "show", id, "--all")
	if !strings.Contains(all, "F1 r1 fixed major: cache never expires") || !strings.Contains(all, "evidence: cache.go:12 sets a TTL") {
		t.Fatalf("show --all must list everything:\n%s", all)
	}

	// F2 is still a blocker: the review sends the task back, with F2 in the note
	e.ok(reviewer(id), "verdict", "fail")
	e.wantState(id, "running")
	if log := e.hcLog(); !strings.Contains(log, "- F2 [blocker] data loss on reset") || strings.Contains(log[strings.LastIndex(log, "Review round 2"):], "F1 [major]") {
		t.Errorf("fix note must list open findings only:\n%s", log)
	}
}

func TestReviewerBriefCarriesDeliveryRuleAndOpenFindings(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	if log := e.hcLog(); !strings.Contains(log, "docket delivers this work") || !strings.Contains(log, "never pushes") ||
		!strings.Contains(log, "Don't re-raise a finding already fixed") || strings.Contains(log, "still open from earlier rounds") {
		t.Fatalf("round 1 brief:\n%s", log)
	}
	e.ok(reviewer(id), "finding", "major", "cache never expires")
	e.ok(reviewer(id), "verdict", "fail")
	e.ok(worker(id), "ready", "--proof", e.proof())
	if log := e.hcLog(); !strings.Contains(log, "still open from earlier rounds:\n- F1 r1 [major] cache never expires") {
		t.Fatalf("round 2 brief lacks the open finding:\n%s", log)
	}
}

func TestMessagesToAWorkerClearItsInputLineFirst(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "major", "bug")
	e.ok(reviewer(id), "verdict", "fail")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "resolve", "F1", "fixed", "ok")
	e.ok(reviewer(id), "verdict", "pass")
	e.ok(nil, "reject", id, "more")
	log := e.hcLog()
	for _, what := range []string{"Review round 1 found", "The person sent the work back"} {
		i := strings.Index(log, "send t1 "+what)
		if i < 0 || !strings.HasSuffix(log[:i], "keys t1 ctrl+u\n") {
			t.Errorf("no ctrl+u right before %q:\n%s", what, log)
		}
	}
}

// A task stored before findings had ids and states, mid-review in round 2:
// its reviewer runs under the old brief and must still get a verdict through.
func TestAPreChangeTaskInRound2StillTakesAVerdict(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "verdict", "pass")
	e.ok(nil, "reject", id, "again")
	e.ok(worker(id), "ready", "--proof", e.proof())
	// rewrite the stored task as the old version kept it: bare findings, no id/state
	db, err := sql.Open("sqlite", e.db)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := `[{"level":"blocker","text":"old r1","round":1},{"level":"minor","text":"old r2","round":2}]`
	if _, err := db.Exec(`UPDATE tasks SET data = json_set(data, '$.findings', json(?)) WHERE id = ?`, old, id); err != nil {
		t.Fatal(err)
	}
	e.ok(reviewer(id), "verdict", "pass") // not refused
	tk := e.show(id)
	if tk.State != "ready" || tk.Findings[0].State != "fixed" || tk.Findings[1].State != "open" || tk.Findings[1].ID != 2 {
		t.Fatalf("got %+v", tk)
	}
}

func TestReadyConfirmsNewStateAndRound(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	if out := e.ok(worker(id), "ready", "--proof", e.proof()); out != id+" registered: review, round 1\n" {
		t.Fatalf("ready printed %q", out)
	}
	e.ok(reviewer(id), "verdict", "pass")

	// ready only applies to a running task: a second one fails loudly
	out, errs, code := e.run(worker(id), "ready", "--proof", e.proof())
	if code != 2 || out != "" || !strings.Contains(errs, "ready "+id+" while ready") {
		t.Fatalf("ready on a ready task: exit %d, out %q, err %q", code, out, errs)
	}

	off := e.add("y", "--start", "auto", "--review", "off")
	if out := e.ok(worker(off), "ready", "--proof", e.proof()); out != off+" registered: ready, round 0\n" {
		t.Fatalf("ready without review printed %q", out)
	}
}

func TestLsNamesTheRepoAndHintsOutsideOne(t *testing.T) {
	e := newEnv(t)
	id := e.add("x")
	real, _ := filepath.EvalSymlinks(e.repo)
	out := e.ok(nil, "ls", "--repo", e.repo)
	if !strings.HasPrefix(out, "repo "+real+"\n") || !strings.Contains(out, id) {
		t.Fatalf("ls --repo: %q, want a repo header then %s", out, id)
	}

	t.Chdir(t.TempDir()) // not a git repo
	want := "no repo here: use --repo DIR or --all\n"
	if out := e.ok(nil, "ls"); out != want {
		t.Fatalf("ls outside a repo: %q, want %q", out, want)
	}
	// a plain folder that holds tasks is a repo too: list them, no hint
	plain := t.TempDir()
	t.Chdir(plain)
	pid := strings.TrimSpace(e.ok(nil, "add", "plain task"))
	if out := e.ok(nil, "ls"); strings.Contains(out, "no repo here") || !strings.Contains(out, pid) || !strings.HasPrefix(out, "repo ") {
		t.Fatalf("ls in a plain folder with tasks: %q", out)
	}
	if out := e.ok(nil, "ls", "--all"); !strings.Contains(out, id) || strings.Contains(out, "no repo here") {
		t.Fatalf("ls --all: %q", out)
	}
}

func TestSendTypesIntoWorkerOrReviewerAndRefusesFinished(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	wterm := e.show(id).Terminal
	if out := e.ok(nil, "send", id, "use the v2 endpoint"); out != "sent to "+id+"'s worker ("+wterm+")\n" {
		t.Fatalf("send printed %q", out)
	}
	if want := "send " + wterm + " use the v2 endpoint\n"; !strings.Contains(e.hcLog(), want) {
		t.Fatalf("hc log lacks %q:\n%s", want, e.hcLog())
	}

	if _, errs, code := e.run(nil, "send", id, "hi", "--reviewer"); code == 0 || !strings.Contains(errs, "no reviewer terminal") {
		t.Fatalf("--reviewer before review: exit %d, %q", code, errs)
	}
	e.ok(worker(id), "ready", "--proof", e.proof())
	rev := e.show(id).Reviewer
	e.ok(nil, "send", id, "check the cache", "--reviewer")
	if !strings.Contains(e.hcLog(), "send "+rev+" check the cache\n") {
		t.Fatalf("reviewer got nothing:\n%s", e.hcLog())
	}

	os.WriteFile(filepath.Join(e.hc, "dead-"+wterm), nil, 0o644)
	before := e.hcLog()
	if _, errs, code := e.run(nil, "send", id, "hello?"); code == 0 || !strings.Contains(errs, "terminal "+wterm+" is finished") {
		t.Fatalf("send to a finished terminal: exit %d, %q", code, errs)
	}
	if strings.Contains(strings.TrimPrefix(e.hcLog(), before), "send ") {
		t.Fatal("typed into a finished terminal")
	}
	if _, _, code := e.run(nil, "send", "FP-99", "hi"); code == 0 {
		t.Fatal("send to an unknown task succeeded")
	}
}

func TestAfterHoldsATaskUntilItsDependenciesAreDone(t *testing.T) {
	e := newEnv(t)
	a := e.add("first", "--start", "auto", "--review", "off")
	b := e.add("second", "--start", "auto", "--after", a)
	n := e.add("third", "--start", "next", "--after", a+","+b)
	e.wantState(b, "queued") // free slots, yet it waits
	e.wantState(n, "queued")

	var tk struct {
		WaitingOn []string `json:"waiting_on"`
	}
	json.Unmarshal([]byte(e.ok(nil, "show", n, "--json")), &tk)
	if strings.Join(tk.WaitingOn, ",") != a+","+b {
		t.Fatalf("waiting_on %v", tk.WaitingOn)
	}
	if out := e.ok(nil, "show", b); !strings.Contains(out, "waiting on "+a+"\n") {
		t.Fatalf("show: %q", out)
	}
	if out := e.ok(nil, "ls", "--repo", e.repo); !strings.Contains(out, "second") || !strings.Contains(out, "(waiting on "+a+")") {
		t.Fatalf("ls: %q", out)
	}

	e.ok(worker(a), "ready", "--proof", e.proof())
	e.wantState(b, "queued") // ready is not accepted yet
	e.ok(nil, "accept", a)
	e.wantState(b, "running")
	e.wantState(n, "queued") // still waits on b
	if out := e.ok(nil, "show", n); !strings.Contains(out, "waiting on "+b+"\n") {
		t.Fatalf("show after a: %q", out)
	}
	if !strings.Contains(e.ok(nil, "ls", "--repo", e.repo), "second") {
		t.Fatal("ls lost b")
	}

	if _, errs, code := e.run(nil, "add", "--repo", e.repo, "x", "--after", "FP-99"); code == 0 || !strings.Contains(errs, "FP-99") {
		t.Fatalf("--after unknown task: exit %d, %q", code, errs)
	}
}

func TestCancelOrRejectOfADependencyKeepsTheTaskWaiting(t *testing.T) {
	e := newEnv(t)
	a := e.add("first", "--start", "auto", "--review", "off")
	b := e.add("second", "--start", "auto", "--after", a)
	if out := e.ok(nil, "cancel", a); !strings.Contains(out, b+" still waiting on "+a+" (cancelled)") {
		t.Fatalf("cancel printed %q", out)
	}
	e.wantState(b, "queued")
	if out := e.ok(nil, "show", b); !strings.Contains(out, "waiting on "+a+" (cancelled)") {
		t.Fatalf("show: %q", out)
	}
	e.ok(nil, "tick")
	e.wantState(b, "queued")

	c := e.add("third", "--start", "auto", "--review", "off")
	d := e.add("fourth", "--start", "auto", "--after", c)
	e.ok(worker(c), "ready", "--proof", e.proof())
	if out := e.ok(nil, "reject", c, "redo"); !strings.Contains(out, d+" still waiting on "+c+"\n") {
		t.Fatalf("reject printed %q", out)
	}
	e.wantState(d, "queued")
}

func TestAfterRefusesACancelledDependencyAndShowsHowOutWhenCancelledLater(t *testing.T) {
	e := newEnv(t)
	a := e.add("first")
	e.ok(nil, "cancel", a)
	if _, errs, code := e.run(nil, "add", "--repo", e.repo, "x", "--after", a); code == 0 || !strings.Contains(errs, a+" is cancelled") {
		t.Fatalf("--after a cancelled task: exit %d, %q", code, errs)
	}

	b := e.add("second", "--start", "auto", "--review", "off")
	c := e.add("third", "--start", "auto", "--after", b)
	e.ok(nil, "cancel", b)
	if out := e.ok(nil, "show", c); !strings.Contains(out, "waiting on "+b+" (cancelled)") || !strings.Contains(out, "add it again without --after") {
		t.Fatalf("show: %q", out)
	}
}

func TestReadyReportsTheStateAfterAnAutoMerge(t *testing.T) {
	e := newEnv(t)
	e.config(`merge = "auto"`)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	if out := e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree)); out != id+" registered: done, round 0\n" {
		t.Fatalf("ready printed %q, want done (auto-merged)", out)
	}
}

// The worker's last words must not outlive the state they were about.
func TestStatusNeverContradictsTheState(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "status", "writing the tests")
	for _, step := range []struct {
		do    func()
		state string
		want  string
	}{
		{func() { e.ok(worker(id), "ready", "--proof", e.proof()) }, "review", "in review, round 1"},
		{func() { e.ok(reviewer(id), "finding", "major", "x"); e.ok(reviewer(id), "verdict", "fail") }, "running", "fixing review round 1"},
		{func() { e.ok(worker(id), "ready", "--proof", e.proof()) }, "review", "in review, round 2"},
		{func() { e.ok(reviewer(id), "resolve", "F1", "fixed", "ok"); e.ok(reviewer(id), "verdict", "pass") }, "ready", "ready to accept"},
		{func() { e.ok(nil, "reject", id, "more") }, "running", "sent back: more"},
		{func() { e.ok(worker(id), "ready", "--proof", e.proof()); e.ok(reviewer(id), "verdict", "pass") }, "ready", "ready to accept"},
		{func() { e.ok(nil, "accept", id) }, "done", "accepted"},
	} {
		step.do()
		if tk := e.show(id); tk.State != step.state || tk.Status != step.want {
			t.Fatalf("got %s %q, want %s %q", tk.State, tk.Status, step.state, step.want)
		}
	}
	id2 := e.add("y", "--start", "auto")
	e.ok(nil, "cancel", id2)
	if tk := e.show(id2); tk.Status != "cancelled" {
		t.Fatalf("cancelled task status %q", tk.Status)
	}
}

func TestSendRefusesReadyAndDone(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "verdict", "pass")
	e.wantState(id, "ready")
	before := e.hcLog()
	_, errs, code := e.run(nil, "send", id, "one more thing")
	if code == 0 || !strings.Contains(errs, "is ready: a message changes nothing") || !strings.Contains(errs, `docket reject `+id+` "<feedback>"`) {
		t.Fatalf("send on ready: exit %d, %q", code, errs)
	}
	e.ok(nil, "accept", id)
	_, errs, code = e.run(nil, "send", id, "thanks", "--reviewer")
	if code == 0 || !strings.Contains(errs, "is done: a message changes nothing") || strings.Contains(errs, "reject") {
		t.Fatalf("send on done: exit %d, %q", code, errs)
	}
	if strings.Contains(strings.TrimPrefix(e.hcLog(), before), "send ") {
		t.Fatal("a refused send reached a terminal")
	}
}

func TestAutoMergeLeavesATaskWithOpenMustFixFindingsToThePerson(t *testing.T) {
	for _, merge := range []string{`merge = "auto"`, "pr = true\nmerge = \"checks\""} {
		t.Run(merge, func(t *testing.T) {
			e := newEnv(t)
			e.config(merge + "\n[review]\nrounds = 0\n")
			e.gitRepo()
			origin := filepath.Join(e.dir, "origin.git")
			e.git(e.dir, "init", "-q", "--bare", origin)
			e.git(e.repo, "remote", "add", "origin", origin)
			e.git(e.repo, "push", "-q", "origin", "main")
			os.WriteFile(filepath.Join(e.hc, "checks"), []byte(`[{"name":"test","bucket":"pass"}]`), 0o644) // green CI
			id := e.add("x", "--start", "auto")
			tk := e.show(id)
			e.commit(tk.Worktree, "feature.txt", "done")
			e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
			e.ok(reviewer(id), "finding", "blocker", "breaks login")
			e.ok(reviewer(id), "verdict", "fail") // no fix round left
			e.ok(nil, "tick")
			e.wantState(id, "ready")
			if n := e.read("notified"); !strings.Contains(n, "needs you: 1 must-fix finding left") {
				t.Errorf("not told: %q", n)
			}
		})
	}
}

func TestAPassWithAnOpenMustFixFindingIsRefused(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "major", "cache never expires")
	if _, _, code := e.run(reviewer(id), "verdict", "pass"); code == 0 {
		t.Fatal("pass accepted over an open major finding")
	}
	e.wantState(id, "review")
}

func TestReviewLoopsUpToFiveFixRoundsByDefault(t *testing.T) {
	if s := newEnv(t).settings(); s["review.rounds"].Value != "5" {
		t.Fatalf("review.rounds default %+v, want 5", s["review.rounds"])
	}
}
