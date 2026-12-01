package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pilot struct {
	On        bool   `json:"on"`
	Every     string `json:"every"`
	Direction string `json:"direction"`
	Captain   string `json:"captain"`
	Progress  string `json:"progress"`
	LastWake  string `json:"last_wake"`
	Pending   []string
}

func (e *env) pilot() pilot {
	e.t.Helper()
	var p pilot
	if err := json.Unmarshal([]byte(e.ok(nil, "autopilot", "--repo", e.repo, "--json")), &p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func captain(repo string) map[string]string {
	return map[string]string{"DOCKET_ROLE": "captain", "DOCKET_REPO": repo}
}

func TestCaptainIsStartedOnceAndRestartedWhenGone(t *testing.T) {
	e := newEnv(t)
	addr := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo))
	if !strings.Contains(e.hcLog(), "Write titles and prompts in English") {
		t.Errorf("captain brief doesn't ask for English")
	}
	if addr != "t1" || !strings.Contains(e.hcLog(), "--name captain-fp --cwd "+realpath(t, e.repo)) {
		t.Fatalf("captain %q:\n%s", addr, e.hcLog())
	}
	if again := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo)); again != "t1" {
		t.Fatalf("second call started %q, want the same t1", again)
	}
	os.WriteFile(filepath.Join(e.hc, "dead-t1"), nil, 0o644)
	if again := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo)); again != "t2" {
		t.Fatalf("after its end: %q, want a new captain", again)
	}
}

func TestAutopilotWakesTheCaptainOnScheduleAndOnEvents(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "autopilot", "on", "--repo", e.repo, "--every", "1h", "--direction", "Ship the login fixes")
	e.ok(nil, "tick") // first wake: starts the captain with the wake in its brief
	p := e.pilot()
	if !p.On || p.Captain != "t1" || p.LastWake == "" {
		t.Fatalf("after first tick: %+v", p)
	}
	if !strings.Contains(e.hcLog(), "Direction: Ship the login fixes") {
		t.Fatalf("no direction in the wake:\n%s", e.hcLog())
	}

	before := e.hcLog()
	e.ok(nil, "tick") // not due, nothing happened
	if d := strings.TrimPrefix(e.hcLog(), before); strings.Contains(d, "send") || strings.Contains(d, "run ") {
		t.Fatalf("woke without a reason:\n%s", d)
	}

	id := e.add("x", "--start", "auto", "--review", "off")
	e.ok(worker(id), "ready", "--proof", e.proof())
	os.WriteFile(filepath.Join(e.hc, "busy-t1"), nil, 0o644)
	e.ok(nil, "tick") // captain busy: the wake waits
	if strings.Contains(strings.TrimPrefix(e.hcLog(), before), "send t1") {
		t.Fatalf("sent to a busy captain")
	}
	os.Remove(filepath.Join(e.hc, "busy-t1"))
	e.ok(nil, "tick")
	after := strings.TrimPrefix(e.hcLog(), before)
	if !strings.Contains(after, "send t1 Autopilot wake: FP-1 ready") || !strings.Contains(after, "Waiting on the person: FP-1 ready") {
		t.Fatalf("event wake missing:\n%s", after)
	}
	if strings.Contains(after, "keys ") { // the captain's input line is where the person types
		t.Fatalf("a wake cleared the captain's input line:\n%s", after)
	}

	e.ok(captain(realpath(t, e.repo)), "autopilot", "note", "FP-1 shipped; next: rate limits")
	if p := e.pilot(); p.Progress != "FP-1 shipped; next: rate limits" {
		t.Fatalf("progress %q", p.Progress)
	}
	if _, _, code := e.run(map[string]string{"DOCKET_ROLE": "worker", "DOCKET_REPO": realpath(t, e.repo)}, "autopilot", "note", "x"); code == 0 {
		t.Fatalf("a worker could write the captain's note")
	}

	e.ok(nil, "autopilot", "off", "--repo", e.repo, "--every", "1ns") // due at once, yet off
	before = e.hcLog()
	os.WriteFile(filepath.Join(e.hc, "dead-t1"), nil, 0o644)
	e.ok(nil, "tick")
	if strings.Contains(strings.TrimPrefix(e.hcLog(), before), "--name captain-fp") {
		t.Fatalf("autopilot off still started a captain")
	}
}

func TestMergeAutoAcceptsWhenReady(t *testing.T) {
	e := newEnv(t)
	e.config(`merge = "auto"`)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.wantState(id, "done")
	if _, err := os.Stat(filepath.Join(e.repo, "feature.txt")); err != nil {
		t.Fatalf("not merged: %v", err)
	}
}

func TestMergeAutoLeavesReadyWhenMergeFails(t *testing.T) {
	e := newEnv(t)
	e.config(`merge = "auto"`)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "README.md", "theirs")
	if err := os.WriteFile(filepath.Join(e.repo, "README.md"), []byte("my edit"), 0o644); err != nil { // in the way
		t.Fatal(err)
	}
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.wantState(id, "ready")
	if !strings.Contains(e.read("notified"), "FP-1 auto-merge failed") {
		t.Fatalf("not told: %q", e.read("notified"))
	}
}

func TestMergeChecksWaitsForCIThenAcceptsOrSendsBack(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\nmerge = \"checks\"\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")
	checks := filepath.Join(e.hc, "checks")

	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "v1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	os.WriteFile(checks, []byte(`[{"name":"test","bucket":"pending"}]`), 0o644)
	e.ok(nil, "tick")
	e.wantState(id, "ready")

	os.WriteFile(checks, []byte(`[{"name":"test","bucket":"fail"}]`), 0o644)
	e.ok(nil, "tick")
	if tk := e.show(id); tk.State != "running" || len(tk.Feedback) != 1 || !strings.Contains(tk.Feedback[0], "test") {
		t.Fatalf("red checks: %+v", tk)
	}

	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	os.WriteFile(checks, []byte(`[{"name":"test","bucket":"pass"}]`), 0o644)
	e.ok(nil, "tick")
	e.wantState(id, "done")
}

func TestMergeChecksNeedsPR(t *testing.T) {
	e := newEnv(t)
	e.config(`merge = "checks"`)
	if _, errs, code := e.run(nil, "ls"); code == 0 || !strings.Contains(errs, "pr = true") {
		t.Fatalf("exit %d %q", code, errs)
	}
}

func realpath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCaptainIsPerSpace(t *testing.T) {
	e := newEnv(t)
	cap := func(space string) string {
		return strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", space))
	}
	a, b := cap("sp-a"), cap("sp-b")
	if a == b {
		t.Fatalf("two spaces share captain %s", a)
	}
	if cap("sp-a") != a || cap("sp-b") != b {
		t.Fatalf("a space got another captain on the second call")
	}
	os.WriteFile(filepath.Join(e.hc, "dead-"+a), nil, 0o644)
	if again := cap("sp-a"); again == a || again == b {
		t.Fatalf("dead captain %s: got %s, want a new one", a, again)
	}
	if cap("sp-b") != b {
		t.Fatalf("restarting sp-a disturbed sp-b")
	}
}

func TestCaptainFromBeforeSpacesGoesToTheSpaceItRunsIn(t *testing.T) {
	e := newEnv(t)
	old := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo)) // no space: as before
	// space B asks first, the panel says the old captain runs in A
	b := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-b", "--claim", "sp-a"))
	a := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-a"))
	if a != old || b == old {
		t.Fatalf("old %s, space A %s, space B %s", old, a, b)
	}
	if p := e.pilot(); p.Captain != old {
		t.Fatalf("autopilot captain %s, want %s", p.Captain, old)
	}
}

func TestCaptainNameFitsHcWithARealSpaceId(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "captain", "--repo", e.repo, "--space", "sp10a07b990b40bfdd15aa6dba1a495c16")
	for _, l := range strings.Split(e.hcLog(), "\n") {
		if _, rest, ok := strings.Cut(l, "--name "); ok {
			if n := strings.Fields(rest)[0]; len(n) > 32 || strings.Trim(n, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
				t.Errorf("bad hc name %q", n)
			}
		}
	}
}

// a captain never starts in the home directory; a non-git folder is fine
func TestCaptainRefusesHomeOnly(t *testing.T) {
	e := newEnv(t)
	home := filepath.Join(e.dir, "home")
	os.Mkdir(home, 0o755)
	t.Setenv("HOME", home)
	project := filepath.Join(e.dir, "project")
	os.Mkdir(project, 0o755)
	e.git(project, "init", "-q", "-b", "main")
	e.commit(project, "README.md", "hi")
	other := filepath.Join(e.dir, "other") // a second repo
	os.Mkdir(other, 0o755)
	e.git(other, "init", "-q", "-b", "main")

	refused := func(args ...string) string {
		t.Helper()
		out, errs, code := e.run(nil, args...)
		if code == 0 || out != "" {
			t.Fatalf("docket %v: exit %d, out %q; want a refusal", args, code, out)
		}
		if strings.Contains(e.hcLog(), "run ") {
			t.Fatalf("a captain was started:\n%s", e.hcLog())
		}
		return errs
	}
	const want = "folder is ~, not a repo: open the space in the project folder"

	if errs := refused("captain", "--repo", home); !strings.Contains(errs, want) || strings.Contains(errs, "terminal of this space") {
		t.Errorf("home: %q", errs)
	}
	if errs := refused("autopilot", "on", "--repo", home); !strings.Contains(errs, want) {
		t.Errorf("autopilot on in home: %q", errs)
	}
	if errs := refused("captain", "--repo", home, "--hint", project, "--hint", filepath.Join(project, "sub"), "--hint", e.dir); !strings.Contains(errs, "terminal of this space is in "+realpath(t, project)) {
		t.Errorf("no suggestion: %q", errs)
	}
	if errs := refused("captain", "--repo", home, "--hint", project, "--hint", other); strings.Contains(errs, "terminal of this space") {
		t.Errorf("guessed between two repos: %q", errs)
	}
	var p pilot
	if err := json.Unmarshal([]byte(e.ok(nil, "autopilot", "--repo", home, "--json")), &p); err != nil || p.On || p.Captain != "" {
		t.Errorf("state written for home: %+v %v", p, err)
	}

	// a folder outside git works as before
	e.ok(nil, "captain", "--repo", e.repo)
	if !strings.Contains(e.hcLog(), "--cwd "+realpath(t, e.repo)) {
		t.Errorf("no captain in the non-git folder:\n%s", e.hcLog())
	}
	// a subfolder of a repo resolves to the root
	sub := filepath.Join(project, "sub")
	os.Mkdir(sub, 0o755)
	e.ok(nil, "captain", "--repo", sub)
	if !strings.Contains(e.hcLog(), "--cwd "+realpath(t, project)) {
		t.Errorf("captain not at the repo root:\n%s", e.hcLog())
	}
}

// a pilot stored for home before the guard never wakes a captain
func TestTickDoesNotWakeAStalePilotKeyedToHome(t *testing.T) {
	e := newEnv(t)
	t.Setenv("HOME", realpath(t, e.repo))
	e.ok(nil, "autopilot", "--repo", e.repo, "--json") // reads only
	// plant the stale state the way an old docket would have: on, via a HOME elsewhere
	t.Setenv("HOME", filepath.Join(e.dir, "elsewhere"))
	e.ok(nil, "autopilot", "on", "--repo", e.repo)
	t.Setenv("HOME", realpath(t, e.repo))
	e.run(nil, "tick")
	if strings.Contains(e.hcLog(), "run ") {
		t.Fatalf("a stale pilot started a captain:\n%s", e.hcLog())
	}
}
