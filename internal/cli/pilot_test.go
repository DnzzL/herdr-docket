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
	if p := e.spacePilot("sp-a"); p.Captain != old {
		t.Fatalf("space A's captain %s, want %s", p.Captain, old)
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

// a space whose folder is ~ takes its project from its terminals' cwds
func TestCaptainInHomeResolvesFromTheSpacesTerminals(t *testing.T) {
	e := newEnv(t)
	home := filepath.Join(e.dir, "home")
	project := filepath.Join(home, "project")
	other := filepath.Join(e.dir, "other")
	plain := filepath.Join(e.dir, "plain") // not a git repo: a root itself
	for _, d := range []string{project, filepath.Join(project, "sub"), other, plain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	for _, d := range []string{project, other} {
		e.git(d, "init", "-q", "-b", "main")
		e.commit(d, "README.md", "hi")
	}
	cwd := func() string {
		log := e.hcLog()
		i := strings.LastIndex(log, "--cwd ")
		if i < 0 {
			return ""
		}
		return strings.Fields(log[i+len("--cwd "):])[0]
	}
	started := func(args ...string) string {
		t.Helper()
		e.ok(nil, append([]string{"captain", "--space", "sp-" + strings.Join(args, "")[:3], "--repo", home}, args...)...)
		return cwd()
	}
	refused := func(args ...string) string {
		t.Helper()
		before := e.hcLog()
		out, errs, code := e.run(nil, append([]string{"captain", "--repo", home}, args...)...)
		if code == 0 || out != "" || e.hcLog() != before {
			t.Fatalf("captain %v: exit %d, out %q; want a refusal that starts nothing", args, code, out)
		}
		return errs
	}

	// (2) one root: subfolders and home itself dedupe
	if got := started("--hint", filepath.Join(project, "sub"), "--hint", project, "--hint", home); got != realpath(t, project) {
		t.Errorf("one root: cwd %q, want %q", got, realpath(t, project))
	}
	// a non-git folder that is not home counts as a root
	if got := started("--hint", home, "--hint", plain); got != realpath(t, plain) {
		t.Errorf("non-git root: cwd %q", got)
	}
	// (3) several roots: the focused tab's wins, else a refusal listing them
	if got := started("--hint", project, "--hint", other, "--focus", other); got != realpath(t, other) {
		t.Errorf("focus: cwd %q", got)
	}
	errs := refused("--hint", project, "--hint", other)
	if !strings.Contains(errs, "several projects") || !strings.Contains(errs, realpath(t, project)) || !strings.Contains(errs, realpath(t, other)) {
		t.Errorf("several: %q", errs)
	}
	if errs := refused("--hint", project, "--hint", other, "--focus", home); !strings.Contains(errs, "several projects") {
		t.Errorf("focus in home picked a root: %q", errs)
	}
	// (4) none: terminals in ~ only, or no terminals
	for _, args := range [][]string{{"--hint", home}, nil} {
		if errs := refused(args...); !strings.Contains(errs, "cd into the project in a tab of this space, then retry") {
			t.Errorf("none %v: %q", args, errs)
		}
	}
	if _, errs, code := e.run(nil, "autopilot", "on", "--repo", home); code == 0 || !strings.Contains(errs, "cd into the project") {
		t.Errorf("autopilot on in ~ with no project: %d %q", code, errs)
	}
	var p pilot
	if err := json.Unmarshal([]byte(e.ok(nil, "autopilot", "--repo", home, "--json")), &p); err != nil || p.On || p.Captain != "" {
		t.Errorf("state written for home: %+v %v", p, err)
	}
	// autopilot on resolves the same way
	e.ok(nil, "autopilot", "on", "--repo", home, "--hint", project)
	if got := e.ok(nil, "autopilot", "--repo", home, "--hint", project, "--json"); !strings.Contains(got, `"on":true`) || !strings.Contains(got, realpath(t, project)) {
		t.Errorf("autopilot on from terminals: %s", got)
	}

	// the project is where the person is: the space folder is only a default
	e.ok(nil, "captain", "--space", "sp-focus", "--repo", other, "--hint", other, "--hint", project, "--focus", project)
	if cwd() != realpath(t, project) {
		t.Errorf("focused tab in B, folder A: cwd %q, want %q", cwd(), realpath(t, project))
	}
	// focused terminal in ~, one other tab in B, folder A: B
	e.ok(nil, "captain", "--space", "sp-home", "--repo", other, "--hint", home, "--hint", project, "--focus", home)
	if cwd() != realpath(t, project) {
		t.Errorf("focus in ~, other tab in B: cwd %q", cwd())
	}
	// a worktree of A maps to A
	wt := filepath.Join(e.dir, "wt")
	e.git(other, "worktree", "add", "-q", "-b", "wtb", wt)
	e.ok(nil, "captain", "--space", "sp-wt", "--repo", other, "--focus", wt)
	if cwd() != realpath(t, other) {
		t.Errorf("worktree: cwd %q, want %q", cwd(), realpath(t, other))
	}
	// two roots, none focused: refused even with a usable folder
	if _, errs, code := e.run(nil, "captain", "--repo", other, "--hint", project, "--hint", plain); code == 0 || !strings.Contains(errs, "several projects") {
		t.Errorf("two roots with a folder: %d %q", code, errs)
	}
	// autopilot keys by the same resolution
	e.ok(nil, "autopilot", "on", "--repo", other, "--hint", project, "--focus", project)
	if got := e.ok(nil, "autopilot", "--repo", other, "--focus", project, "--json"); !strings.Contains(got, realpath(t, project)) {
		t.Errorf("autopilot focus: %s", got)
	}

	// ambiguous terminals: captain and "on" refuse; show and "off" still reach
	// the pilot keyed to the folder, and say why no project was picked
	amb := []string{"--repo", other, "--hint", project, "--hint", plain, "--focus", home}
	for _, args := range [][]string{{"autopilot", "on"}, {"captain"}} {
		if _, errs, code := e.run(nil, append(append([]string{}, args...), amb...)...); code == 0 || !strings.Contains(errs, "several projects") {
			t.Errorf("%v: %d %q", args, code, errs)
		}
	}
	e.ok(nil, "autopilot", "on", "--repo", other)
	if got := e.ok(nil, append([]string{"autopilot", "--json"}, amb...)...); !strings.Contains(got, `"unresolved":"this space's terminals are in several projects`) || !strings.Contains(got, `"on":true`) || !strings.Contains(got, realpath(t, other)) {
		t.Errorf("show when ambiguous: %s", got)
	}
	e.ok(nil, append([]string{"autopilot", "off"}, amb...)...)
	if got := e.ok(nil, "autopilot", "--repo", other, "--json"); !strings.Contains(got, `"on":false`) {
		t.Errorf("off when ambiguous: %s", got)
	}

	// a usable folder is used as today: outside git, and a repo subfolder → root
	e.ok(nil, "captain", "--space", "sp-plain", "--repo", e.repo)
	if cwd() != realpath(t, e.repo) {
		t.Errorf("non-git folder: cwd %q", cwd())
	}
	e.ok(nil, "captain", "--space", "sp-sub", "--repo", filepath.Join(project, "sub"))
	if cwd() != realpath(t, project) {
		t.Errorf("subfolder: cwd %q", cwd())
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

func TestBriefsCarryTheRetroRules(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "captain", "--repo", e.repo)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	log := e.hcLog()
	for _, want := range []string{
		"values you read from the live state",          // captain (a)
		"single choke point every caller goes through", // captain (b)
		"Do not reject finding by finding",
		"fail closed when unsure, and its test enumerates the states", // reviewer (c)
		"a guard that covers only some callers",
		`"needs you: <question and numbered options>"`, // worker (d)
	} {
		if !strings.Contains(log, want) {
			t.Errorf("briefs lack %q", want)
		}
	}
}

func TestAWorkerStatusNeedsYouIsAReplyNeedsYou(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(nil, "tick")
	e.ok(worker(id), "status", "needs you: 1) A 2) B?")
	if tk := e.show(id); tk.NeedsYou == nil || *tk.NeedsYou != "reply" {
		t.Fatalf("got %v, want reply", tk.NeedsYou)
	}
	e.ok(worker(id), "status", "working")
	if tk := e.show(id); tk.NeedsYou != nil {
		t.Fatalf("after another status: %q", *tk.NeedsYou)
	}
}

// The panel passes the path the person typed, a shell never expanded.
func TestCaptainRepoExpandsTheHomeShorthand(t *testing.T) {
	e := newEnv(t)
	home := filepath.Join(e.dir, "home")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	e.git(project, "init", "-q", "-b", "main")
	e.commit(project, "README.md", "hi")
	e.ok(nil, "captain", "--repo", "~/project")
	if !strings.Contains(e.hcLog(), "--cwd "+realpath(t, project)) {
		t.Fatalf("captain not started in %s:\n%s", project, e.hcLog())
	}
}

type captainRow struct {
	Repo      string `json:"repo"`
	Space     string `json:"space"`
	Captain   string `json:"captain"`
	State     string `json:"state"`
	Autopilot bool   `json:"autopilot"`
}

func (e *env) captains() []captainRow {
	e.t.Helper()
	var rows []captainRow
	if err := json.Unmarshal([]byte(e.ok(nil, "captains", "--json")), &rows); err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func (e *env) spacePilot(space string) pilot {
	e.t.Helper()
	var p pilot
	if err := json.Unmarshal([]byte(e.ok(nil, "autopilot", "--repo", e.repo, "--space", space, "--json")), &p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestCaptainsListsEveryCaptainWithItsState(t *testing.T) {
	e := newEnv(t)
	e.add("a task, so the repo is known") // a repo with tasks and no captain yet
	if rows := e.captains(); len(rows) != 1 || rows[0].State != "none" || rows[0].Captain != "" || rows[0].Space != "" {
		t.Fatalf("before any captain: %+v", rows)
	}
	e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-one")
	rows := e.captains()
	if len(rows) != 2 {
		t.Fatalf("a repo without captain and a space's: %+v", rows)
	}
	var row captainRow
	for _, r := range rows {
		if r.Space == "sp-one" {
			row = r
		}
	}
	if row.Captain != "t1" || row.State != "idle" {
		t.Fatalf("started: %+v", rows)
	}
	os.WriteFile(filepath.Join(e.hc, "busy-t1"), nil, 0o644)
	if s := stateOf(e.captains(), "sp-one"); s != "working" {
		t.Fatalf("busy captain reads %q, want working", s)
	}
	os.WriteFile(filepath.Join(e.hc, "dead-t1"), nil, 0o644)
	if s := stateOf(e.captains(), "sp-one"); s != "dead" {
		t.Fatalf("ended captain reads %q, want dead", s)
	}
	if got := e.hcLog(); strings.Count(got, "run ") != 1 {
		t.Fatalf("listing must start nothing:\n%s", got)
	}
}

func stateOf(rows []captainRow, space string) string {
	for _, r := range rows {
		if r.Space == space {
			return r.State
		}
	}
	return "missing"
}

func TestASpaceAdoptsTheLiveCaptainOfItsRepoOnlyOnce(t *testing.T) {
	e := newEnv(t)
	first := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo)) // the repo-level one
	if a := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-a")); a != first {
		t.Fatalf("sp-a got %s, want the repo's live captain %s", a, first)
	}
	if b := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-b")); b == first {
		t.Fatalf("sp-b adopted %s, already held by sp-a", b)
	}
	if again := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-a")); again != first {
		t.Fatalf("sp-a lost its captain: %s", again)
	}
}

func TestADeadCaptainIsNotAdopted(t *testing.T) {
	e := newEnv(t)
	first := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo))
	os.WriteFile(filepath.Join(e.hc, "dead-"+first), nil, 0o644)
	if a := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-a")); a == first {
		t.Fatalf("adopted the dead captain %s", a)
	}
}

func TestAutopilotIsPerSpace(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "autopilot", "on", "--repo", e.repo, "--space", "sp-a", "--every", "2h", "--direction", "Ship login")
	if p := e.spacePilot("sp-a"); !p.On || p.Every != "2h" || p.Direction != "Ship login" {
		t.Fatalf("sp-a: %+v", p)
	}
	if p := e.spacePilot("sp-b"); p.On || p.Direction != "" {
		t.Fatalf("sp-b follows sp-a: %+v", p)
	}
	if p := e.pilot(); p.On {
		t.Fatalf("the repo-level autopilot went on: %+v", p)
	}
}

func TestSwitchingASpaceOffSilencesTheLegacyRepoAutopilot(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "autopilot", "on", "--repo", e.repo) // legacy, repo-level
	e.ok(nil, "autopilot", "on", "--repo", e.repo, "--space", "sp-a")
	e.ok(nil, "autopilot", "off", "--repo", e.repo, "--space", "sp-a")
	if p := e.pilot(); p.On {
		t.Fatalf("the repo-level autopilot still wakes after the space switched off: %+v", p)
	}
	n := len(e.hcLog())
	e.ok(nil, "tick")
	if len(e.hcLog()) != n {
		t.Fatalf("a wake still went out:\n%s", e.hcLog())
	}
}

func TestAdoptingTheRepoCaptainMovesItsAutopilotToTheSpace(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "autopilot", "on", "--repo", e.repo, "--every", "3h", "--direction", "Fix bugs")
	e.ok(nil, "tick") // the repo-level pilot wakes and starts t1
	first := e.pilot().Captain
	if first == "" {
		t.Fatal("no repo-level captain after the first wake")
	}
	e.ok(nil, "captain", "--repo", e.repo, "--space", "sp-a")
	if p := e.spacePilot("sp-a"); p.Captain != first || !p.On || p.Direction != "Fix bugs" || p.Every != "3h" {
		t.Fatalf("space after adoption: %+v", p)
	}
	if p := e.pilot(); p.On || p.Captain != "" {
		t.Fatalf("repo-level pilot still wakes the same captain: %+v", p)
	}
}

func TestACaptainNotesProgressOnItsSpacesPilot(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "autopilot", "on", "--repo", e.repo, "--space", "sp-a")
	env := captain(realpath(t, e.repo))
	env["DOCKET_SPACE"] = "sp-a"
	e.ok(env, "autopilot", "note", "half done")
	if p := e.spacePilot("sp-a"); p.Progress != "half done" {
		t.Fatalf("note landed elsewhere: %+v", p)
	}
}

func TestFreshCaptainReplacesTheLiveOneAndKeepsItsAutopilot(t *testing.T) {
	for _, space := range []string{"", "sp-a"} {
		t.Run("space="+space, func(t *testing.T) {
			e := newEnv(t)
			args := func(extra ...string) []string {
				a := []string{"captain", "--repo", e.repo}
				if space != "" {
					a = append(a, "--space", space)
				}
				return append(a, extra...)
			}
			old := strings.TrimSpace(e.ok(nil, args()...))
			on := []string{"autopilot", "on", "--repo", e.repo, "--every", "1h"}
			if space != "" {
				on = append(on, "--space", space)
			}
			e.ok(nil, on...)
			fresh := strings.TrimSpace(e.ok(nil, args("--fresh")...))
			log := e.hcLog()
			if fresh == old || !strings.Contains(log, "kill "+old) {
				t.Fatalf("fresh %s, old %s:\n%s", fresh, old, log)
			}
			if strings.Count(log, "Write titles and prompts in English") != 2 || !strings.Contains(log, "fresh captain") {
				t.Errorf("the fresh captain lacks its brief or its note:\n%s", log)
			}
			p := e.pilot()
			if space != "" {
				p = e.spacePilot(space)
			}
			if p.Captain != fresh || !p.On {
				t.Fatalf("pilot %+v, want captain %s with autopilot on", p, fresh)
			}
		})
	}
}

func TestFreshCaptainStartsOneWhenNoneRuns(t *testing.T) {
	e := newEnv(t)
	if addr := strings.TrimSpace(e.ok(nil, "captain", "--repo", e.repo, "--fresh")); addr != "t1" {
		t.Fatalf("got %q, want a new captain t1", addr)
	}
}
