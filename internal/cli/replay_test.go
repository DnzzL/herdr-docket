package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// replay runs docket replay and returns the new task's id.
func (e *env) replay(args ...string) string {
	e.t.Helper()
	return strings.TrimSpace(e.ok(nil, append([]string{"replay"}, args...)...))
}

// A replay pins the commit the original started from (merge-base of its
// branch and its base, while the branch exists) on docket/replay/<id>-<n>,
// and records bench_of, the copied prompt, a "replay:" title and pr off.
func TestReplayPinsTheStartCommitAndRecordsBenchOf(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("Cache the lists", "--start", "auto", "--review", "off", "--prompt", "5 min TTL")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done") // work lands on the branch
	start := e.git(e.repo, "rev-parse", "main")
	e.commit(e.repo, "other.txt", "main moved on") // the base moves after the branch point

	rep := e.replay(id)
	rtk := e.show(rep)
	if rtk.BenchOf != id {
		t.Fatalf("bench_of %q, want %s", rtk.BenchOf, id)
	}
	if want := "docket/replay/" + id + "-1"; rtk.Base != want {
		t.Fatalf("base %q, want the pin branch %s", rtk.Base, want)
	}
	if rtk.PR != "" {
		t.Fatalf("replay carries a pull request %q: pr must be off", rtk.PR)
	}
	if rtk.Title != "replay: Cache the lists" || rtk.Prompt != "5 min TTL" {
		t.Fatalf("title %q prompt %q", rtk.Title, rtk.Prompt)
	}
	if rtk.State != "todo" || rtk.Start != "manual" {
		t.Fatalf("a replay defaults to manual: state %s start %s", rtk.State, rtk.Start)
	}
	want := e.git(e.repo, "merge-base", tk.Branch, "main")
	if want != start {
		t.Fatalf("merge-base %s, want the start commit %s", want, start)
	}
	if got := e.git(e.repo, "rev-parse", "docket/replay/"+id+"-1"); got != want {
		t.Fatalf("pin branch at %s, want %s (merge-base %s main)", got, want, tk.Branch)
	}

	// the original is untouched
	if o := e.show(id); o.State != "running" || o.BenchOf != "" || o.Base != "main" {
		t.Fatalf("original changed: %+v", o)
	}

	// started, the replay's worktree sits on the pin, not on the base tip
	e.ok(nil, "start", rep)
	rtk = e.show(rep)
	if rtk.State != "running" {
		t.Fatalf("replay state %s", rtk.State)
	}
	if got := e.git(rtk.Worktree, "rev-parse", "HEAD"); got != want {
		t.Fatalf("replay worktree at %s, want the pin %s", got, want)
	}
	if got := e.git(rtk.Worktree, "rev-parse", "--abbrev-ref", "HEAD"); got != rtk.Branch {
		t.Fatalf("replay branch %q", got)
	}
}

// accept on a replay exits 2 with the refusal and merges nothing; cancel
// still works.
func TestReplayAcceptIsRefusedAndMergesNothing(t *testing.T) {
	e := newEnv(t)
	e.config("[review]\non = false\n")
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	rep := e.replay(id, "--start", "auto")
	rtk := e.show(rep)
	e.commit(rtk.Worktree, "again.txt", "v2")

	before := e.git(e.repo, "rev-parse", "main")
	want := rep + " is a replay of " + id + ", it is never merged; cancel it when you are done comparing"
	// refused while running…
	_, errs, code := e.run(nil, "accept", rep)
	if code != 2 || !strings.Contains(errs, want) {
		t.Fatalf("accept on a running replay: exit %d, %q", code, errs)
	}
	e.ok(worker(rep), "ready", "--proof", e.proofIn(rtk.Worktree))
	// …and while ready
	_, errs, code = e.run(nil, "accept", rep)
	if code != 2 || !strings.Contains(errs, want) {
		t.Fatalf("accept on a ready replay: exit %d, %q", code, errs)
	}
	if after := e.git(e.repo, "rev-parse", "main"); after != before {
		t.Fatalf("main moved: %s -> %s: the replay was merged", before, after)
	}
	if _, err := os.Stat(rtk.Worktree); err != nil {
		t.Fatalf("replay worktree gone: %v", err)
	}
	e.wantState(rep, "ready")
	e.wantState(id, "ready") // the original is untouched too

	e.ok(nil, "cancel", rep)
	e.wantState(rep, "cancelled")
}

// replays lists the original then every replay of it, with the agent·model·
// effort that worked each, its state, round, open findings and creation.
func TestReplaysListsTheOriginalAndItsReplays(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("Cache the lists", "--start", "auto") // review on
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(reviewer(id), "finding", "minor", "naming")
	e.ok(reviewer(id), "verdict", "fail") // minor is not must-fix: ready with 1 open
	e.wantState(id, "ready")

	r1 := e.replay(id, "--agent", "codex", "--model", "o3", "--effort", "high")
	r2 := e.replay(id, "--agent", "pi") // no model/effort: the config's worker defaults
	r3 := e.replay(id, "--title", "try again differently")

	out := e.ok(nil, "replays", id)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("replays printed %d lines, want 4:\n%s", len(lines), out)
	}
	for i, want := range []string{
		id + "  -  ready  r1  1 open  ", // added by hand: no agent recorded
		r1 + "  codex·o3·high  todo  r0  0 open  ",
		r2 + "  pi·sonnet·medium  todo  r0  0 open  ",
		r3 + "  claude·sonnet·medium  todo  r0  0 open  ",
	} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("line %d is %q, want prefix %q", i, lines[i], want)
		}
		if tk := e.show(strings.Fields(lines[i])[0]); tk.Created == "" {
			t.Errorf("line %d lacks the created time: %q", i, lines[i])
		}
	}
	if tk := e.show(r3); tk.Title != "try again differently" {
		t.Errorf("--title not honored: %q", tk.Title)
	}
	// each replay got the next pin number, as its base
	for i, r := range []string{r1, r2, r3} {
		want := fmt.Sprintf("docket/replay/%s-%d", id, i+1)
		if tk := e.show(r); tk.Base != want {
			t.Errorf("%s base %q, want %s", r, tk.Base, want)
		}
	}
	if b := e.git(e.repo, "branch", "--list", "docket/replay/"+id+"-*"); !strings.Contains(b, "docket/replay/"+id+"-3") {
		t.Errorf("pin branches: %q", b)
	}

	var vs []task
	if err := json.Unmarshal([]byte(e.ok(nil, "replays", id, "--json")), &vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) != 4 || vs[0].ID != id || vs[1].BenchOf != id || vs[3].BenchOf != id {
		t.Fatalf("replays --json: %+v", vs)
	}

	if _, _, code := e.run(nil, "replays", "FP-99"); code == 0 {
		t.Fatal("replays of an unknown task succeeded")
	}
}

// With pr = true the original is pushed and gets a pull request; the replay
// never is: no push, no pull request, and the pin branch stays local.
func TestReplayNeverPushesWhenPRIsOn(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")

	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "v1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	if tk = e.show(id); tk.PR == "" {
		t.Fatal("the original got no pull request")
	}

	rep := e.replay(id, "--start", "auto")
	rtk := e.show(rep)
	e.commit(rtk.Worktree, "again.txt", "v2")
	e.ok(worker(rep), "ready", "--proof", e.proofIn(rtk.Worktree))
	rtk = e.show(rep)
	if rtk.PR != "" {
		t.Fatalf("the replay opened a pull request %q", rtk.PR)
	}
	if n := strings.Count(e.read("hc/gh.log"), "pr create"); n != 1 {
		t.Fatalf("%d pull requests created, want 1 (the original's only):\n%s", n, e.read("hc/gh.log"))
	}
	for _, ref := range []string{rtk.Branch, "docket/replay/" + id + "-1"} {
		if out, err := exec.Command("git", "-C", origin, "show-ref", "--heads", ref).Output(); err == nil {
			t.Errorf("%s was pushed to origin: %s", ref, out)
		}
	}
	if b := e.git(e.repo, "branch", "--list", "docket/replay/"+id+"-1"); b == "" {
		t.Error("the pin branch is not local")
	}
}

// Once the original's branch is gone (accepted), the pin is its recorded
// base head, not the base tip now.
func TestReplayFallsBackToBaseHeadWhenTheBranchIsGone(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(nil, "accept", id)
	e.wantState(id, "done")
	baseHead := e.show(id).BaseHead
	if baseHead == "" {
		t.Fatal("no base head recorded at ready")
	}
	if b := e.git(e.repo, "branch", "--list", tk.Branch); b != "" {
		t.Fatalf("branch still there: %q", b)
	}
	rep := e.replay(id)
	if rtk := e.show(rep); rtk.BenchOf != id {
		t.Fatalf("bench_of %q", rtk.BenchOf)
	}
	if got := e.git(e.repo, "rev-parse", "docket/replay/"+id+"-1"); got != baseHead {
		t.Fatalf("pin at %s, want the recorded base head %s", got, baseHead)
	}
	if now := e.git(e.repo, "rev-parse", "main"); now == baseHead {
		t.Fatal("test setup: main did not move past the recorded base head")
	}
}

// A task that never started has no branch and no base head: the pin is the
// base tip now.
func TestReplayOfANeverStartedTaskPinsTheBaseTipNow(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("an idea") // todo
	e.commit(e.repo, "later.txt", "moved on")
	e.replay(id)
	want := e.git(e.repo, "rev-parse", "main")
	if got := e.git(e.repo, "rev-parse", "docket/replay/"+id+"-1"); got != want {
		t.Fatalf("pin at %s, want the base tip %s", got, want)
	}
}

// ls marks a replay; show prints its bench_of and its agent/model/effort line.
func TestLsMarksAReplayAndShowPrintsBenchOfAndAgent(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	e.commit(e.show(id).Worktree, "f.txt", "1")
	rep := e.replay(id, "--agent", "codex", "--model", "o3", "--effort", "high")

	out := e.ok(nil, "ls", "--repo", e.repo)
	if !strings.Contains(out, rep+" ") || !strings.Contains(out, "[replay of "+id+"]") {
		t.Fatalf("ls must mark the replay:\n%s", out)
	}
	show := e.ok(nil, "show", rep)
	if !strings.Contains(show, "bench_of: "+id+"\n") || !strings.Contains(show, "agent: codex  model: o3  effort: high\n") {
		t.Fatalf("show must print bench_of and the agent line:\n%s", show)
	}
	var tk task
	if err := json.Unmarshal([]byte(e.ok(nil, "show", rep, "--json")), &tk); err != nil {
		t.Fatal(err)
	}
	if tk.BenchOf != id || tk.Agent != "codex" || tk.Model != "o3" || tk.Effort != "high" {
		t.Fatalf("json: %+v", tk)
	}
	// a plain task shows neither line
	show1 := e.ok(nil, "show", id)
	if strings.Contains(show1, "bench_of") || strings.Contains(show1, "agent:") {
		t.Fatalf("show of a plain task:\n%s", show1)
	}
}

// replay refuses what it cannot pin: an unknown task, a bad flag, a repo
// that is not git.
func TestReplayRefusesBadInput(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x")
	if _, errs, code := e.run(nil, "replay", "FP-99"); code == 0 || !strings.Contains(errs, "FP-99") {
		t.Fatalf("unknown task: exit %d, %q", code, errs)
	}
	if _, _, code := e.run(nil, "replay", id, "--effort", "huge"); code != 64 {
		t.Fatalf("bad --effort: exit %d, want 64", code)
	}
	if _, _, code := e.run(nil, "replay", id, "--agent", "nope"); code != 64 {
		t.Fatalf("bad --agent: exit %d, want 64", code)
	}
	if _, errs, code := e.run(nil, "replay", id, "--agent", "vibe", "--model", "foo"); code != 64 ||
		!strings.Contains(errs, "takes no model flag") {
		t.Fatalf("replay --agent vibe --model foo: exit %d, %q", code, errs)
	}
	if _, _, code := e.run(nil, "replay", id, "--start", "whenever"); code != 64 {
		t.Fatalf("bad --start: exit %d, want 64", code)
	}
	plain := t.TempDir() // not a git repo
	pid := strings.TrimSpace(e.ok(nil, "add", "--repo", plain, "y"))
	if _, errs, code := e.run(nil, "replay", pid); code == 0 || !strings.Contains(errs, "not a git repo") {
		t.Fatalf("replay outside git: exit %d, %q", code, errs)
	}
	// nothing was pinned for the refused ones
	if b := e.git(e.repo, "branch", "--list", "docket/replay/*"); b != "" {
		t.Fatalf("a refused replay left a pin branch: %q", b)
	}
}
