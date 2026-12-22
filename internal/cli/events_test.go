package cli_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DnzzL/herdr-docket/internal/cli"
	dt "github.com/DnzzL/herdr-docket/internal/task"
)

// lines are the events printed, without their timestamp.
func (e *env) events(args ...string) []string {
	e.t.Helper()
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(e.ok(nil, append([]string{"events", "--repo", e.repo}, args...)...)), "\n") {
		if _, rest, ok := strings.Cut(l, " "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func TestEveryTransitionIsAnEvent(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "major", "cache never expires")
	e.ok(reviewer(id), "verdict", "fail")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "resolve", "F1", "fixed", "ok")
	e.ok(reviewer(id), "verdict", "pass")
	e.ok(nil, "reject", id, "also the empty list")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "minor", "naming")
	e.ok(reviewer(id), "verdict", "fail")
	e.ok(nil, "accept", id)
	id2 := e.add("y", "--start", "auto")
	e.ok(nil, "cancel", id2)

	want := []string{
		"FP-1 queued→running r0 worker started",
		"FP-1 running→review r1 worker ready, review started",
		"FP-1 review→running r1 1 must-fix findings sent to the worker",
		"FP-1 running→review r2 worker ready, review started",
		"FP-1 review→ready r2 review passed",
		"FP-1 ready→running r2 sent back: also the empty list",
		"FP-1 running→review r3 worker ready, review started",
		"FP-1 review→ready r3 review ended with 1 findings left to you",
		"FP-1 ready→done r3 accepted",
		"FP-2 queued→running r0 worker started",
		"FP-2 running→cancelled r0 cancelled",
	}
	got := e.events()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAFailedWorkerIsAnEventWithItsReason(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(nil, "tick") // alive: nothing
	if err := writeFile(e.hc, "dead-t1"); err != nil {
		t.Fatal(err)
	}
	e.ok(nil, "tick")
	e.wantState(id, "failed")
	got := e.events()
	if last := got[len(got)-1]; last != "FP-1 running→failed r0 the worker ended before finishing" {
		t.Fatalf("last event %q", last)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestFollowPrintsOnlyTheTransitionsToCome(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	ctx, stop := context.WithCancel(t.Context())
	out := &syncBuf{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		getenv := func(k string) string {
			return map[string]string{"DOCKET_DB": e.db, "DOCKET_CONFIG": e.cfg, "DOCKET_BIN": "/opt/docket"}[k]
		}
		cli.Run(ctx, []string{"events", "--repo", e.repo, "--follow"}, getenv, out, out)
	}()
	time.Sleep(300 * time.Millisecond) // let it read where the stream stands
	e.ok(worker(id), "ready", "--proof", e.proof())
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "running→review") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	stop()
	<-done
	got := out.String()
	if !strings.Contains(got, "FP-1 running→review r1") || strings.Contains(got, "queued→running") {
		t.Fatalf("followed:\n%s", got)
	}
}

func writeFile(dir, name string) error { return os.WriteFile(filepath.Join(dir, name), nil, 0o644) }

func TestAnIdleWorkerOnARunningTaskNeedsYou(t *testing.T) {
	e := newEnv(t)
	e.config(`idle_after = "1h"`)
	id := e.add("x", "--start", "auto")
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("idle for a moment only: needs you %q", *tk.NeedsYou)
	}

	e.config(`idle_after = "0s"`)
	e.ok(nil, "tick")
	tk := e.show(id)
	if tk.State != "running" || tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want running, needs you idle", tk)
	}
	if !strings.Contains(e.ok(nil, "show", id), "needs you: idle") || !strings.Contains(e.ok(nil, "ls", "--repo", e.repo), "[needs you: idle]") {
		t.Error("show and ls must say idle")
	}
	if got := e.events(); !strings.HasPrefix(got[len(got)-1], "FP-1 running→idle r0 worker idle since") {
		t.Fatalf("events: %v", got)
	}
	if !strings.Contains(e.read("notified"), "FP-1 worker idle") {
		t.Errorf("not notified: %q", e.read("notified"))
	}
	n := len(e.events())
	e.ok(nil, "tick")
	if len(e.events()) != n {
		t.Error("a second tick must not repeat the event")
	}

	// the worker busy again, or speaking: no longer idle
	writeFile(e.hc, "busy-t1")
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("working again: needs you %q", *tk.NeedsYou)
	}
}

func TestAFixReachesAnIdleWorkerWithNoHumanStep(t *testing.T) {
	e := newEnv(t) // the fake worker is idle (hc status "idle") the whole time
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "blocker", "data loss")
	e.ok(reviewer(id), "verdict", "fail")
	if log := e.hcLog(); !strings.Contains(log, "send t1 Review round 1 found:\n- F1 [blocker] data loss") {
		t.Fatalf("worker not told:\n%s", log)
	}
	if tk := e.show(id); tk.State != "running" || tk.Status != "fixing review round 1" {
		t.Fatalf("got %+v", tk)
	}
}

// The verdict command runs inside the reviewer's terminal, and hc kill ends
// the caller too: everything must be delivered and saved before it.
func TestVerdictSurvivesItsReviewerBeingKilled(t *testing.T) {
	e := newEnv(t)
	bin := filepath.Join(t.TempDir(), "docket")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/DnzzL/herdr-docket/cmd/docket").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	verdict := func(id string, args ...string) error {
		cmd := exec.Command(bin, append([]string{"verdict"}, args...)...)
		cmd.Env = append(os.Environ(), "DOCKET_DB="+e.db, "DOCKET_CONFIG="+e.cfg, "DOCKET_TASK="+id, "DOCKET_ROLE=reviewer")
		return cmd.Run()
	}

	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "major", "cache never expires")
	if err := writeFile(e.hc, "selfkill"); err != nil {
		t.Fatal(err)
	}
	if verdict(id, "fail") == nil {
		t.Fatal("the fake hc kill should have ended docket")
	}
	log := e.hcLog()
	send, kill := strings.Index(log, "send t1 Review round 1 found:\n- F1 [major] cache never expires"), strings.Index(log, "kill t2")
	if send < 0 || kill < 0 || send > kill {
		t.Fatalf("the findings must reach the worker before the reviewer is killed:\n%s", log)
	}
	if tk := e.show(id); tk.State != "running" || tk.Status != "fixing review round 1" {
		t.Fatalf("got %+v", tk)
	}
	if got := e.events(); !strings.Contains(got[len(got)-1], "review→running r1 1 must-fix") {
		t.Fatalf("events: %v", got)
	}

	// a pass: the person is notified and the state saved before the kill
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "resolve", "F1", "fixed", "ok")
	if verdict(id, "pass") == nil {
		t.Fatal("the fake hc kill should have ended docket")
	}
	e.wantState(id, "ready")
	if !strings.Contains(e.read("notified"), "FP-1 ready to accept") {
		t.Errorf("not notified: %q", e.read("notified"))
	}
}

func TestAMergedOrClosedPRNeedsYouWithoutMovingTheTask(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")

	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "f.txt", "v1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(nil, "reject", id, "more") // running again, its PR kept
	e.wantState(id, "running")

	// no forge answer: silent
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("unknown PR: needs you %q", *tk.NeedsYou)
	}

	os.WriteFile(filepath.Join(e.hc, "pr-state"), []byte("MERGED\n"), 0o644)
	os.WriteFile(filepath.Join(e.hc, "pr-head"), []byte(e.git(tk.Worktree, "rev-parse", "HEAD")), 0o644)
	e.ok(nil, "tick")
	tk = e.show(id)
	if tk.State != "running" || tk.NeedsYou == nil || *tk.NeedsYou != "accept" {
		t.Fatalf("merged: got %s, %v", tk.State, tk.NeedsYou)
	}
	if !strings.Contains(e.ok(nil, "ls", "--repo", e.repo), "[needs you: accept]") {
		t.Error("ls must say accept")
	}
	got := e.events()
	if !strings.Contains(got[len(got)-1], "running→pr-merged") {
		t.Fatalf("events: %v", got)
	}
	if only := e.events("--only", "pr-merged"); len(only) != 1 || !strings.Contains(only[0], "running→pr-merged") {
		t.Fatalf("--only pr-merged: %v", only)
	}
	n := len(got)
	e.ok(nil, "tick")
	if len(e.events()) != n {
		t.Error("a second tick must not repeat the event")
	}

	os.WriteFile(filepath.Join(e.hc, "pr-state"), []byte("CLOSED\n"), 0o644)
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou == nil || *tk.NeedsYou != "closed" {
		t.Fatalf("closed: %v", tk.NeedsYou)
	}
	e.wantState(id, "running")

	// merged elsewhere, but the worker committed after: accept refuses, deletes nothing
	os.WriteFile(filepath.Join(e.hc, "pr-state"), []byte("MERGED\n"), 0o644)
	os.WriteFile(filepath.Join(e.hc, "pr-head"), []byte(e.git(tk.Worktree, "rev-parse", "HEAD")), 0o644)
	e.ok(nil, "tick")
	e.commit(tk.Worktree, "later.txt", "v2")
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou == nil || *tk.NeedsYou != "newer" {
		t.Fatalf("merged PR, newer commits: needs you %v, want newer", tk.NeedsYou)
	}
	if _, _, code := e.run(nil, "accept", id); code == 0 {
		t.Fatal("accept with unpublished commits: exit 0")
	}
	e.wantState(id, "running")
	if _, err := os.Stat(filepath.Join(tk.Worktree, "later.txt")); err != nil {
		t.Fatalf("commit lost: %v", err)
	}
	if e.git(e.repo, "branch", "--list", tk.Branch) == "" {
		t.Fatal("branch deleted")
	}

	// the same commit, published by a ready on the merged PR's branch: still refused
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(nil, "tick")
	if _, _, code := e.run(nil, "accept", id); code == 0 {
		t.Fatal("accept of a ready task past the merged head: exit 0")
	}
	e.wantState(id, "ready")
	if _, err := os.Stat(filepath.Join(tk.Worktree, "later.txt")); err != nil {
		t.Fatalf("commit lost: %v", err)
	}
	if e.git(e.repo, "branch", "--list", tk.Branch) == "" {
		t.Fatal("branch deleted")
	}

	// nothing past the merged head: rewind, then say ready again at the
	// rewound head — the gate refuses an accept while HEAD moved after
	// ready — and the person can accept
	e.git(tk.Worktree, "reset", "-q", "--hard", "HEAD~1")
	e.ok(nil, "reject", id, "rewound")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou == nil || *tk.NeedsYou != "accept" {
		t.Fatalf("tip == merged head: needs you %v, want accept", tk.NeedsYou)
	}
	// the live read fails while "merged" is stored: nothing is deleted
	os.Rename(filepath.Join(e.hc, "pr-state"), filepath.Join(e.hc, "pr-state.off"))
	if _, _, code := e.run(nil, "accept", id); code == 0 {
		t.Fatal("accept with gh failing: exit 0")
	}
	if _, err := os.Stat(tk.Worktree); err != nil {
		t.Fatalf("worktree lost: %v", err)
	}
	os.Rename(filepath.Join(e.hc, "pr-state.off"), filepath.Join(e.hc, "pr-state"))
	e.ok(nil, "accept", id)
	e.wantState(id, "done")
	if strings.Contains(e.read("hc/gh.log"), "pr merge") {
		t.Error("merged PR: gh pr merge must not run")
	}
}

// Whatever verdict tick stored on a task's PR, an accept that can't read the
// PR live deletes nothing. A new PRState value must join this table.
func TestAcceptFailsClosedForEveryStoredPRState(t *testing.T) {
	cases := map[string]struct{ ghState, head string }{
		"merged": {"MERGED", "tip"},
		"newer":  {"MERGED", "old"},
		"closed": {"CLOSED", "tip"},
	}
	if len(cases) != len(dt.PRStates) {
		t.Fatalf("table has %d states, dt.PRStates %v", len(cases), dt.PRStates)
	}
	for _, st := range dt.PRStates {
		c, ok := cases[st]
		if !ok {
			t.Fatalf("PRState %q is not in the table", st)
		}
		t.Run(st, func(t *testing.T) {
			e := newEnv(t)
			e.config("pr = true\n")
			e.gitRepo()
			origin := filepath.Join(e.dir, "origin.git")
			e.git(e.dir, "init", "-q", "--bare", origin)
			e.git(e.repo, "remote", "add", "origin", origin)
			e.git(e.repo, "push", "-q", "origin", "main")
			id := e.add("x", "--start", "auto", "--review", "off")
			tk := e.show(id)
			e.commit(tk.Worktree, "f.txt", "v1")
			e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
			e.commit(tk.Worktree, "later.txt", "v2")
			head := e.git(tk.Worktree, "rev-parse", "HEAD")
			if c.head == "old" {
				head = e.git(tk.Worktree, "rev-parse", "HEAD~1")
			}
			os.WriteFile(filepath.Join(e.hc, "pr-state"), []byte(c.ghState+"\n"), 0o644)
			os.WriteFile(filepath.Join(e.hc, "pr-head"), []byte(head), 0o644)
			e.ok(nil, "tick")
			if got := e.show(id).PRState; got != st {
				t.Fatalf("stored %q, want %q", got, st)
			}
			os.Remove(filepath.Join(e.hc, "pr-state")) // the live read fails
			if _, _, code := e.run(nil, "accept", id); code == 0 {
				t.Fatal("accept with gh failing: exit 0")
			}
			if _, err := os.Stat(filepath.Join(tk.Worktree, "later.txt")); err != nil {
				t.Fatalf("commit lost: %v", err)
			}
			if e.git(e.repo, "branch", "--list", tk.Branch) == "" {
				t.Fatal("branch deleted")
			}
		})
	}
}

func TestEventsOnlyKeepsTheNamedTargets(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "verdict", "pass")
	e.ok(nil, "accept", id)

	if got := strings.Join(e.events("--only", "ready,done"), "\n"); got !=
		"FP-1 review→ready r1 review passed\nFP-1 ready→done r1 accepted" {
		t.Fatalf("--only ready,done:\n%s", got)
	}
	if got := e.events("--only", "failed"); len(got) != 0 {
		t.Fatalf("--only failed printed %q, want nothing", got)
	}
	if len(e.events()) != 4 {
		t.Fatal("default must print every transition")
	}
	if _, errs, code := e.run(nil, "events", "--repo", e.repo, "--only", "ready,bogus"); code == 0 || !strings.Contains(errs, `"bogus"`) {
		t.Fatalf("unknown state: exit %d, %q", code, errs)
	}
}

// A worker session with no progress and no child processes is flagged idle
// once watchdog.stall_after passes. The flag surfaces as "needs you: idle",
// an event, and a notification — the task stays running, never failed.
func TestWatchdogFlagsAStalledWorker(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"0s\"\n")
	id := e.add("x", "--start", "auto")

	// First tick: sets the watchdog baseline, no flag yet
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("first tick: needs you %q", *tk.NeedsYou)
	}

	// Second tick: no progress, no children, stall_after=0s → flagged
	e.ok(nil, "tick")
	tk := e.show(id)
	if tk.State != "running" || tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want running, needs you idle", tk)
	}
	if got := e.events(); !strings.HasPrefix(got[len(got)-1], "FP-1 running→idle r0 watchdog: stall") {
		t.Fatalf("events: %v", got)
	}
	if !strings.Contains(e.read("notified"), "FP-1 watchdog: stall") {
		t.Errorf("not notified: %q", e.read("notified"))
	}

	// A second tick must not repeat the event
	n := len(e.events())
	e.ok(nil, "tick")
	if len(e.events()) != n {
		t.Error("a second tick must not repeat the event")
	}

	// Progress (worker speaks): the idle flag clears
	e.ok(worker(id), "status", "still working")
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("after status: needs you %q", *tk.NeedsYou)
	}
}

// A progressing session — the agent state changes between ticks — is never
// flagged, even past the stall threshold.
func TestWatchdogDoesNotFlagAProgressingSession(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"0s\"\n")
	id := e.add("x", "--start", "auto")

	// First tick: baseline (agent idle)
	e.ok(nil, "tick")

	// Agent starts working: signature changes → progress
	writeFile(e.hc, "busy-t1")
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("agent working: needs you %q", *tk.NeedsYou)
	}

	// Agent goes back to idle: signature changes again → progress
	os.Remove(filepath.Join(e.hc, "busy-t1"))
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("agent idle again: needs you %q", *tk.NeedsYou)
	}
}

// A session with child processes running in the worktree (a build, a test
// suite) is never flagged as stalled, even with no other progress.
func TestWatchdogDoesNotFlagWhenChildProcessesRun(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"0s\"\n")
	e.gitRepo()
	id := e.add("x", "--start", "auto")
	tk := e.show(id)

	// Start a long-running process in the worktree: a build stand-in
	cmd := exec.Command("sleep", "30")
	cmd.Dir = tk.Worktree
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	// First tick: baseline
	e.ok(nil, "tick")
	// Second tick: no signature change, but child process runs → not stalled
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("child process running: needs you %q", *tk.NeedsYou)
	}
}

// The worker.timeout setting caps a session's wall-clock budget. Past it, the
// task is flagged idle (timeout), not failed. The threshold is configurable.
func TestWatchdogWorkerTimeoutIsConfigurable(t *testing.T) {
	e := newEnv(t)
	// Default 2h: a fresh session is nowhere near it
	id := e.add("x", "--start", "auto")
	e.ok(nil, "tick")
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("default timeout: needs you %q", *tk.NeedsYou)
	}

	// Set worker.timeout to 0s via docket settings: the session is immediately over budget
	e.ok(nil, "settings", "set", "worker.timeout", "0s", "--repo", e.repo)
	// The config change alters the signature (different timeout → same sig actually,
	// but SessionStart was set on an earlier tick). Next tick flags it.
	e.ok(nil, "tick")
	tk := e.show(id)
	if tk.State != "running" || tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want running, needs you idle", tk)
	}
	if got := e.events(); !strings.Contains(got[len(got)-1], "watchdog: timeout") {
		t.Fatalf("events: %v", got)
	}
}

// review.timeout caps a review session. A review past its budget is flagged.
func TestWatchdogReviewTimeout(t *testing.T) {
	e := newEnv(t)
	e.config("[review]\ntimeout = \"0s\"\n[watchdog]\nstall_after = \"1h\"\n")
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.wantState(id, "review")

	// First tick in review: sets baseline
	e.ok(nil, "tick")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("first review tick: needs you %q", *tk.NeedsYou)
	}

	// Second tick: session start was set on the first tick, timeout=0s already passed
	// But the signature hasn't changed and stall_after=1h hasn't passed.
	// The timeout check uses SessionStart which was set on the first tick.
	// With timeout=0s, now.Sub(sessionStart) >= 0 is always true.
	e.ok(nil, "tick")
	tk := e.show(id)
	if tk.State != "review" || tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want review, needs you idle", tk)
	}
	if got := e.events(); !strings.Contains(got[len(got)-1], "watchdog: timeout") {
		t.Fatalf("events: %v", got)
	}
}

// watchdog.auto_restart restarts a stalled review: the old reviewer is killed
// and a fresh one started. The task stays in review — never accepted, merged
// or marked done.
func TestWatchdogAutoRestartStalledReview(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"0s\"\nauto_restart = true\n[review]\ntimeout = \"1h\"\n")
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	tk := e.show(id)
	oldReviewer := tk.Reviewer
	e.wantState(id, "review")

	// First tick: baseline
	e.ok(nil, "tick")
	// Second tick: stalled (no progress, no children, stall_after=0s) → flag + restart
	e.ok(nil, "tick")

	tk = e.show(id)
	if tk.State != "review" {
		t.Fatalf("state %q, want review (never accepted/merged/done)", tk.State)
	}
	if tk.Reviewer == oldReviewer {
		t.Fatal("reviewer was not restarted")
	}
	if tk.NeedsYou != nil {
		t.Fatalf("after restart: needs you %q (restart clears the idle flag)", *tk.NeedsYou)
	}
	if log := e.hcLog(); !strings.Contains(log, "kill "+oldReviewer) {
		t.Fatalf("old reviewer not killed:\n%s", log)
	}
}

// A session past its budget is flagged even while it progresses: the timeout
// is wall-clock, independent of the signature. Progress must not hide it.
func TestWatchdogFlagsProgressingSessionPastTimeout(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"1h\"\n") // only the timeout may fire
	id := e.add("x", "--start", "auto")
	e.ok(nil, "tick") // baseline: SessionStart set

	// Budget exhausted: worker.timeout 0s means immediately over budget.
	e.ok(nil, "settings", "set", "worker.timeout", "0s", "--repo", e.repo)

	// The agent works (the signature changes) — progress, yet the timeout fires.
	writeFile(e.hc, "busy-t1")
	e.ok(nil, "tick")
	tk := e.show(id)
	if tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want needs you idle (timeout fires through progress)", tk)
	}
	if got := e.events(); !strings.Contains(got[len(got)-1], "watchdog: timeout") {
		t.Fatalf("events: %v", got)
	}
}

// A status update must not reset the session budget: SetStatus clears the
// watchdog tracking, and the next ticks must keep the original SessionStart.
func TestWatchdogStatusUpdateKeepsSessionBudget(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"1h\"\n")
	id := e.add("x", "--start", "auto")
	e.ok(nil, "tick") // baseline: SessionStart = now

	// Let the session age past a 1s budget, then speak.
	time.Sleep(1100 * time.Millisecond)
	e.ok(nil, "settings", "set", "worker.timeout", "1s", "--repo", e.repo)
	e.ok(worker(id), "status", "still working")

	// The tick after the status re-baselines the signature; the next one
	// evaluates the kept SessionStart against the budget and flags.
	e.ok(nil, "tick")
	e.ok(nil, "tick")
	tk := e.show(id)
	if tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want needs you idle (a status must not reset the budget)", tk)
	}
	if got := e.events(); !strings.Contains(got[len(got)-1], "watchdog: timeout") {
		t.Fatalf("events: %v", got)
	}
}

// auto_restart never starts a second reviewer when the kill of the old one
// fails: two reviewers on one task would both write findings. The task stays
// flagged and the person is told why no restart happened.
func TestWatchdogAutoRestartSkipsWhenKillFails(t *testing.T) {
	e := newEnv(t)
	e.config("[watchdog]\nstall_after = \"0s\"\nauto_restart = true\n[review]\ntimeout = \"1h\"\n")
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	tk := e.show(id)
	oldReviewer := tk.Reviewer
	e.wantState(id, "review")

	e.ok(nil, "tick") // baseline

	// The kill of the old reviewer fails: it would still be running.
	os.WriteFile(filepath.Join(e.hc, "kill-fails"), nil, 0o644)
	runs := strings.Count(e.hcLog(), "run ")

	e.ok(nil, "tick") // stalled → flag + restart attempted, kill fails

	tk = e.show(id)
	if tk.State != "review" {
		t.Fatalf("state %q, want review", tk.State)
	}
	if tk.Reviewer != oldReviewer {
		t.Fatalf("reviewer %q, want the old %q (no second reviewer on a failed kill)", tk.Reviewer, oldReviewer)
	}
	if tk.NeedsYou == nil || *tk.NeedsYou != "idle" {
		t.Fatalf("got %+v, want still flagged idle", tk)
	}
	if got := strings.Count(e.hcLog(), "run "); got != runs {
		t.Fatalf("hc run count %d → %d: a second reviewer was started on a failed kill", runs, got)
	}
	if !strings.Contains(e.read("notified"), "restart skipped") {
		t.Errorf("not notified of the skipped restart: %q", e.read("notified"))
	}
}

