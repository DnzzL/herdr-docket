package cli_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (e *env) git(dir string, args ...string) string {
	e.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.e(err, "git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *env) e(err error, format string, a ...any) {
	e.t.Helper()
	e.t.Fatalf(format+": %v", append(a, err)...)
}

// gitRepo makes e.repo a git repo on main with one commit.
func (e *env) gitRepo() {
	e.t.Helper()
	e.git(e.repo, "init", "-q", "-b", "main")
	e.commit(e.repo, "README.md", "hi")
}

func (e *env) commit(dir, file, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
	e.git(dir, "add", file)
	e.git(dir, "commit", "-q", "-m", file)
}

// proofIn writes a proof into the task's worktree, as a worker would: it
// names the head it tested, which the freshness gate requires.
func (e *env) proofIn(worktree string) string {
	e.t.Helper()
	p := filepath.Join(worktree, ".docket", "proof.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	body := "# Done"
	if out, err := exec.Command("git", "-C", worktree, "rev-parse", "HEAD").Output(); err == nil {
		body += "\nTested at " + strings.TrimSpace(string(out))
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestWorkerStartsInItsOwnWorktreeWithItsBrief(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("Cache the lists", "--start", "auto", "--prompt", "Use a 5 min TTL")
	tk := e.show(id)
	if tk.Terminal != "t1" || tk.Branch != "fp-1-cache-the-lists" {
		t.Fatalf("got %+v", tk)
	}
	if got := e.git(tk.Worktree, "rev-parse", "--abbrev-ref", "HEAD"); got != "fp-1-cache-the-lists" {
		t.Fatalf("worktree on %q", got)
	}
	log := e.hcLog()
	for _, want := range []string{
		"run --bg --json --no-notify --parent docket --outlive-parent --name fp-1 --cwd " + tk.Worktree,
		"--label docket.task=FP-1 --label docket.role=worker -- env DOCKET_ROLE=worker DOCKET_TASK=FP-1 DOCKET_DB=" + e.db,
		"claude --model sonnet --effort medium You work on docket task FP-1: Cache the lists", // the worker defaults
		"Use a 5 min TTL",
		"/opt/docket ready --proof .docket/proof.md",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("hc calls lack %q:\n%s", want, log)
		}
	}
}

func TestReviewStartsReviewerAndSendsFindingsBack(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--model", "sonnet")
	tk := e.show(id)
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	tk = e.show(id)
	if tk.Reviewer != "t2" || !strings.HasPrefix(tk.Proof, e.dir) || strings.HasPrefix(tk.Proof, tk.Worktree) {
		t.Fatalf("after ready: %+v (proof must be kept outside the worktree)", tk)
	}
	if !strings.Contains(e.hcLog(), "DOCKET_BIN=/opt/docket claude --model sonnet --effort medium You work") {
		t.Errorf("the task's model is not used:\n%s", e.hcLog())
	}
	if !strings.Contains(e.hcLog(), "--name fp-1-review-1") || !strings.Contains(e.hcLog(), "DOCKET_ROLE=reviewer") {
		t.Fatalf("no reviewer started:\n%s", e.hcLog())
	}

	e.ok(reviewer(id), "finding", "major", "cache never expires")
	e.ok(reviewer(id), "verdict", "fail")
	log := e.hcLog()
	if !strings.Contains(log, "kill t2") {
		t.Errorf("reviewer not ended:\n%s", log)
	}
	if !strings.Contains(log, "send t1 Review round 1 found:\n- F1 [major] cache never expires") {
		t.Errorf("findings not sent to the worker:\n%s", log)
	}
}

func TestFixGoesToANewWorkerWhenTheOldOneEnded(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	e.ok(reviewer(id), "finding", "blocker", "data loss")
	os.WriteFile(filepath.Join(e.hc, "dead-t1"), nil, 0o644)
	e.ok(reviewer(id), "verdict", "fail")
	if tk := e.show(id); tk.Terminal != "t3" {
		t.Fatalf("worker %q, want a new one (t3)", tk.Terminal)
	}
}

func TestFreshnessGateBlocksStaleProofDirtyTreeAndAmend(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	p := filepath.Join(tk.Worktree, ".docket", "proof.md")

	// A proof that does not name HEAD: the gate blocks ready, by default.
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# Done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errs, code := e.run(worker(id), "ready", "--proof", p); code == 0 || !strings.Contains(errs, "gate.head_tested") {
		t.Fatalf("stale proof: exit %d, errs %q", code, errs)
	}
	e.wantState(id, "running")

	// A dirty worktree blocks too, naming gate.clean_tree.
	proof := e.proofIn(tk.Worktree)
	if err := os.WriteFile(filepath.Join(tk.Worktree, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errs, code := e.run(worker(id), "ready", "--proof", proof); code == 0 || !strings.Contains(errs, "gate.clean_tree") {
		t.Fatalf("dirty worktree: exit %d, errs %q", code, errs)
	}
	e.wantState(id, "running")

	// A fresh task passes: proof names HEAD, worktree clean.
	if err := os.Remove(filepath.Join(tk.Worktree, "dirty.txt")); err != nil {
		t.Fatal(err)
	}
	if out := e.ok(worker(id), "ready", "--proof", proof); out != id+" registered: ready, round 0\n" {
		t.Fatalf("fresh ready: %q", out)
	}

	// Amending after ready blocks accept, naming gate.no_amend.
	e.commit(tk.Worktree, "later.txt", "v2")
	if _, errs, code := e.run(nil, "accept", id); code == 0 || !strings.Contains(errs, "gate.no_amend") {
		t.Fatalf("amended accept: exit %d, errs %q", code, errs)
	}
	e.wantState(id, "ready")
}

func TestAcceptFastForwardsAndCleansUp(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	if !strings.Contains(e.read("notified"), "FP-1 ready to accept") {
		t.Errorf("not notified: %q", e.read("notified"))
	}

	e.ok(nil, "accept", id)
	e.wantState(id, "done")
	if _, err := os.Stat(filepath.Join(e.repo, "feature.txt")); err != nil {
		t.Errorf("main lacks the work: %v", err)
	}
	if _, err := os.Stat(tk.Worktree); !os.IsNotExist(err) {
		t.Errorf("worktree still there: %v", err)
	}
	if b := e.git(e.repo, "branch", "--list", "fp-1-x"); b != "" {
		t.Errorf("branch still there: %q", b)
	}
	if !strings.Contains(e.hcLog(), "kill t1") {
		t.Errorf("worker not ended")
	}
	if s, _ := os.ReadFile(filepath.Join(e.repo, ".git", "info", "exclude")); !strings.Contains(string(s), ".docket/") {
		t.Errorf(".docket/ not excluded from commits")
	}
}

// readyWith makes a ready task (review off) whose branch commits file.
func (e *env) readyWith(file, body string) task {
	e.t.Helper()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, file, body)
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	return tk
}

func TestAcceptRebasesWhenBaseMovedOn(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	tk := e.readyWith("feature.txt", "done")
	e.commit(e.repo, "other.txt", "someone else")
	e.ok(nil, "accept", tk.ID)
	e.wantState(tk.ID, "done")
	for _, f := range []string{"feature.txt", "other.txt"} {
		if _, err := os.Stat(filepath.Join(e.repo, f)); err != nil {
			t.Errorf("main lacks %s: %v", f, err)
		}
	}
}

func TestAcceptRunsTheCheckOnTheRebasedTipAndMerges(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "accept.check", "test -f other.txt && test -f feature.txt", "--repo", e.repo)
	tk := e.readyWith("feature.txt", "done")
	e.commit(e.repo, "other.txt", "someone else")
	out := e.ok(nil, "accept", tk.ID)
	if strings.Contains(out, "moved on") {
		t.Errorf("review is off, nothing was reviewed: %q", out)
	}
	e.wantState(tk.ID, "done") // the check saw both files: it ran after the rebase
}

func TestAcceptSaysWhenTheBaseMovedSinceTheReview(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto") // review on
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(reviewer(id), "verdict", "pass")
	e.wantState(id, "ready")
	if out := e.ok(nil, "accept", id); strings.Contains(out, "moved on") {
		t.Errorf("base did not move: %q", out)
	}

	id = e.add("y", "--start", "auto")
	tk = e.show(id)
	e.commit(tk.Worktree, "feature2.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(reviewer(id), "verdict", "pass")
	e.commit(e.repo, "other.txt", "someone else")
	if out := e.ok(nil, "accept", id); !strings.Contains(out, "main moved on since the last review") {
		t.Errorf("not said: %q", out)
	}
}

func TestAcceptCheckIgnoresUncommittedAndUntrackedFiles(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "accept.check", "test -f feature.txt", "--repo", e.repo)
	tk := e.readyWith("other.txt", "committed")
	if err := os.WriteFile(filepath.Join(tk.Worktree, "feature.txt"), []byte("forgot git add"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.ok(nil, "accept", tk.ID)
	e.wantState(tk.ID, "running")
	if _, err := os.Stat(filepath.Join(e.repo, "other.txt")); err == nil {
		t.Errorf("merged despite the check failing")
	}
}

func TestAcceptCheckTimesOutAndKillsItsChildren(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "accept.check", "sleep 37.5 && true", "--repo", e.repo) // sh forks sleep
	e.ok(nil, "settings", "set", "accept.check_timeout", "1s", "--repo", e.repo)
	tk := e.readyWith("feature.txt", "done")
	start := time.Now()
	out := e.ok(nil, "accept", tk.ID)
	if time.Since(start) > 15*time.Second || !strings.Contains(out, "timed out") {
		t.Errorf("took %s: %q", time.Since(start), out)
	}
	e.wantState(tk.ID, "running")
	if err := exec.Command("pgrep", "-f", "sleep 37.5").Run(); err == nil {
		exec.Command("pkill", "-f", "sleep 37.5").Run()
		t.Errorf("the check's child survived the timeout")
	}
}

func TestAcceptRechecksOnceWhenTheBaseMovesDuringTheCheck(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	runs := filepath.Join(t.TempDir(), "runs")
	// the first run lands a commit on main, as a concurrent accept would
	check := fmt.Sprintf("echo x >> %[1]s; [ $(wc -l < %[1]s) -gt 1 ] || git -C %[2]s -c user.name=a -c user.email=a@a commit -q --allow-empty -m race", runs, e.repo)
	e.ok(nil, "settings", "set", "accept.check", check, "--repo", e.repo)
	tk := e.readyWith("feature.txt", "done")
	e.ok(nil, "accept", tk.ID)
	e.wantState(tk.ID, "done")
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "x") != 2 {
		t.Errorf("check ran %q, want twice", b)
	}
	if n := e.git(e.repo, "log", "--oneline", "--grep=race"); n == "" {
		t.Errorf("the racing commit is not on main")
	}
	if _, err := os.Stat(filepath.Join(e.repo, "feature.txt")); err != nil {
		t.Errorf("main lacks the work: %v", err)
	}
}

func TestAcceptStopsWithAClearMessageWhenTheBaseKeepsMoving(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "accept.check", fmt.Sprintf("git -C %s -c user.name=a -c user.email=a@a commit -q --allow-empty -m race", e.repo), "--repo", e.repo)
	tk := e.readyWith("feature.txt", "done")
	_, errs, code := e.run(nil, "accept", tk.ID)
	if code == 0 || !strings.Contains(errs, "moved again while the check ran") || strings.Contains(errs, "fatal") {
		t.Fatalf("exit %d %q", code, errs)
	}
	e.wantState(tk.ID, "ready")
}

func TestAcceptBlocksOnAFailingCheckAndSendsItToTheWorker(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "accept.check", "echo build broke; exit 3", "--repo", e.repo)
	tk := e.readyWith("feature.txt", "done")
	before := e.git(e.repo, "rev-parse", "main")
	out := e.ok(nil, "accept", tk.ID)
	if !strings.Contains(out, "build broke") {
		t.Errorf("output tail not printed: %q", out)
	}
	e.wantState(tk.ID, "running")
	if got := e.show(tk.ID).Feedback; len(got) != 1 || !strings.Contains(got[0], "build broke") {
		t.Errorf("feedback %q", got)
	}
	if after := e.git(e.repo, "rev-parse", "main"); after != before {
		t.Errorf("main moved despite the failing check")
	}
	if _, err := os.Stat(tk.Worktree); err != nil {
		t.Errorf("worktree gone: %v", err)
	}
}

func TestAcceptSendsAConflictBackToTheWorker(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	tk := e.readyWith("feature.txt", "theirs")
	e.commit(e.repo, "feature.txt", "ours")
	e.ok(nil, "accept", tk.ID)
	e.wantState(tk.ID, "running")
	if got := e.show(tk.ID).Feedback; len(got) != 1 || !strings.Contains(got[0], "rebase on main") {
		t.Errorf("feedback %q", got)
	}
	if st := e.git(tk.Worktree, "status", "--porcelain"); st != "" {
		t.Errorf("a rebase was left half done:\n%s", st)
	}
}

func TestAcceptNamesLocalChangesItWouldOverwrite(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	tk := e.readyWith("README.md", "theirs")
	if err := os.WriteFile(filepath.Join(e.repo, "README.md"), []byte("my edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errs, code := e.run(nil, "accept", tk.ID)
	if code == 0 || !strings.Contains(errs, "README.md") || !strings.Contains(errs, "commit or stash") {
		t.Fatalf("accept: exit %d %q", code, errs)
	}
	e.wantState(tk.ID, "ready")
	if b, _ := os.ReadFile(filepath.Join(e.repo, "README.md")); string(b) != "my edit" {
		t.Errorf("local edit lost: %q", b)
	}
}

func TestAcceptMovesABaseThatIsNotCheckedOut(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	tk := e.readyWith("feature.txt", "done")
	e.git(e.repo, "checkout", "-q", "-b", "other")
	e.ok(nil, "accept", tk.ID)
	e.wantState(tk.ID, "done")
	if got := e.git(e.repo, "show", "main:feature.txt"); got != "done" {
		t.Errorf("main has %q", got)
	}
	if head := e.git(e.repo, "rev-parse", "--abbrev-ref", "HEAD"); head != "other" {
		t.Errorf("checkout moved to %s", head)
	}
}

func TestTickFailsDeadWorkerAndStartsTheNext(t *testing.T) {
	e := newEnv(t)
	e.config(fmt.Sprintf("[repos.%q]\nmax_running = 1\n", e.repo))
	a := e.add("a", "--start", "auto")
	b := e.add("b", "--start", "auto")
	e.wantState(b, "queued") // the repo's own limit, not the global 4

	e.ok(nil, "tick")
	e.wantState(a, "running") // alive: left alone

	os.WriteFile(filepath.Join(e.hc, "dead-t1"), nil, 0o644)
	e.ok(nil, "tick")
	e.wantState(a, "failed")
	e.wantState(b, "running")
	if !strings.Contains(e.read("notified"), "FP-1 failed") {
		t.Errorf("not notified: %q", e.read("notified"))
	}

	e.ok(nil, "start", a) // a failed task can be retried
	e.wantState(a, "queued")
}

func TestLaunchFailureFailsTheTask(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.hc, "fail-run"), nil, 0o644)
	out, errs, code := e.run(nil, "add", "--repo", e.repo, "x", "--start", "auto")
	if code == 0 || strings.TrimSpace(out) != "FP-1" {
		t.Fatalf("exit %d out %q err %q: want the id, then an error", code, out, errs)
	}
	if tk := e.show("FP-1"); tk.State != "failed" || !strings.Contains(tk.Status, "no such program") {
		t.Fatalf("got %+v", tk)
	}
}

func TestBadConfigIsReported(t *testing.T) {
	e := newEnv(t)
	e.config("[review]\nmust_fix = [\"critical\"]\n")
	if _, errs, code := e.run(nil, "ls"); code == 0 || !strings.Contains(errs, "critical") {
		t.Fatalf("exit %d %q", code, errs)
	}
}

func TestLsFindsTheRepoFromASubfolderOrAWorktree(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto")
	sub := filepath.Join(e.repo, "sub")
	os.Mkdir(sub, 0o755)
	for _, dir := range []string{sub, e.show(id).Worktree} {
		if out := e.ok(nil, "ls", "--repo", dir); !strings.Contains(out, id) {
			t.Errorf("ls from %s: %q, want %s", dir, out, id)
		}
	}
}

// A herdr-core that can't be asked must never look like dead agents.
func TestTickLeavesTasksAloneWhenHCFails(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	os.WriteFile(filepath.Join(e.hc, "down"), nil, 0o644)
	if _, _, code := e.run(nil, "tick"); code == 0 {
		t.Errorf("tick with hc down: exit 0, want an error")
	}
	e.wantState(id, "running")

	os.Remove(filepath.Join(e.hc, "down"))
	os.WriteFile(filepath.Join(e.hc, "gone-t1"), nil, 0o644) // unknown to the core: dead
	e.ok(nil, "tick")
	e.wantState(id, "failed")
}

func TestPROpensOnReadyAndMergesOnAccept(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")

	id := e.add("Cache the lists", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "v1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	tk = e.show(id)
	if tk.PR != "https://github.com/acme/portal/pull/7" {
		t.Fatalf("pr %q", tk.PR)
	}
	if got := e.git(origin, "rev-parse", "fp-1-cache-the-lists"); got != e.git(tk.Worktree, "rev-parse", "HEAD") {
		t.Fatalf("branch not pushed: origin has %s", got)
	}
	gh := e.read("hc/gh.log")
	if !strings.Contains(gh, "pr create --base main --head fp-1-cache-the-lists --title Cache the lists --body-file "+tk.Proof) {
		t.Fatalf("gh calls:\n%s", gh)
	}

	// sent back and ready again: the same pull request gets the new commit
	e.ok(nil, "reject", id, "more")
	e.commit(tk.Worktree, "feature.txt", "v2")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	if n := strings.Count(e.read("hc/gh.log"), "pr create"); n != 1 {
		t.Fatalf("%d pull requests opened, want 1", n)
	}
	if got := e.git(origin, "rev-parse", "fp-1-cache-the-lists"); got != e.git(tk.Worktree, "rev-parse", "HEAD") {
		t.Fatalf("second push missing")
	}

	e.ok(nil, "accept", id)
	e.wantState(id, "done")
	if !strings.Contains(e.read("hc/gh.log"), "pr merge https://github.com/acme/portal/pull/7 --squash") {
		t.Fatalf("not merged on GitHub:\n%s", e.read("hc/gh.log"))
	}
	if _, err := os.Stat(tk.Worktree); !os.IsNotExist(err) {
		t.Errorf("worktree still there")
	}
	if b := e.git(e.repo, "branch", "--list", "fp-1-cache-the-lists"); b != "" {
		t.Errorf("local branch still there")
	}
}

func TestDocketsOwnTerminalIsStartedOnceForAgents(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.hc, "gone-docket"), nil, 0o644) // not running yet
	e.add("x", "--start", "auto")
	log := e.hcLog()
	if !strings.Contains(log, "run --bg --json --keep --no-parent --no-notify --name docket -- env DOCKET_DB=") ||
		!strings.Contains(log, "sh -c while :; do '/opt/docket' tick; sleep 60; done") {
		t.Fatalf("docket's terminal not started:\n%s", log)
	}
	if !strings.Contains(log, "--parent docket --outlive-parent --name fp-1") {
		t.Fatalf("worker not its child:\n%s", log)
	}
}

func TestCancelRemovesACleanWorktreeAndKeepsUnmergedWork(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	idle := e.show(e.add("idle", "--start", "auto"))
	worked := e.show(e.add("worked", "--start", "auto"))
	e.commit(worked.Worktree, "a.txt", "work")
	dirty := e.show(e.add("dirty", "--start", "auto"))
	if err := os.WriteFile(filepath.Join(dirty.Worktree, "b.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}

	e.ok(nil, "cancel", idle.ID)
	if _, err := os.Stat(idle.Worktree); !os.IsNotExist(err) {
		t.Errorf("idle worktree kept: %v", err)
	}
	if got := e.git(e.repo, "branch", "--list", idle.Branch); got != "" {
		t.Errorf("idle branch kept: %q", got)
	}

	e.ok(nil, "cancel", worked.ID) // its commits stay on its branch
	if _, err := os.Stat(worked.Worktree); !os.IsNotExist(err) {
		t.Errorf("worked worktree kept: %v", err)
	}
	if got := e.git(e.repo, "branch", "--list", worked.Branch); got == "" {
		t.Errorf("unmerged branch %s deleted", worked.Branch)
	}

	_, warn, code := e.run(nil, "cancel", dirty.ID) // uncommitted work: nothing removed
	if code != 0 || !strings.Contains(warn, dirty.Worktree) {
		t.Errorf("dirty cancel: exit %d, warning %q", code, warn)
	}
	if _, err := os.Stat(filepath.Join(dirty.Worktree, "b.txt")); err != nil {
		t.Errorf("uncommitted work lost: %v", err)
	}
	e.wantState(dirty.ID, "cancelled")
}

func TestWorktreesUnderHomeWithoutAConfigFile(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	home := filepath.Join(e.dir, "home")
	t.Setenv("HOME", home)
	vars := map[string]string{"DOCKET_CONFIG": filepath.Join(e.dir, "none.toml")}
	id := strings.TrimSpace(e.ok(vars, "add", "--repo", e.repo, "x", "--start", "auto"))
	tk := e.show(id)
	if want := filepath.Join(home, ".herdr", "worktrees"); !strings.HasPrefix(tk.Worktree, want) {
		t.Fatalf("worktree %q, want under %s", tk.Worktree, want)
	}
}

func TestAWorktreeAlreadyAtItsPathIsReused(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	old := e.show(e.add("Cache", "--start", "auto"))
	if err := os.Remove(e.db); err != nil { // a reset database: ids start again
		t.Fatal(err)
	}
	again := e.show(e.add("Cache", "--start", "auto"))
	if again.State != "running" || again.Worktree != old.Worktree {
		t.Fatalf("got %+v, want running in %s", again, old.Worktree)
	}
}

func TestRestartingAFailedTaskTalksToItsLiveWorker(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto") // worker t1
	e.ok(worker(id), "ready", "--proof", e.proof())
	tk := e.show(id) // reviewer t2
	if err := os.WriteFile(filepath.Join(e.hc, "dead-"+tk.Reviewer), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.ok(nil, "tick")
	e.wantState(id, "failed")
	before := e.hcLog()
	e.ok(nil, "start", id)
	e.wantState(id, "running")
	if st := e.show(id).Status; st != "" {
		t.Errorf("the old failure still shows: %q", st)
	}
	log := strings.TrimPrefix(e.hcLog(), before)
	if strings.Contains(log, "run --bg") || !strings.Contains(log, "send t1") {
		t.Fatalf("restart should reach t1, not start a second worker:\n%s", log)
	}
}

func TestAFailedCommandSaysWhatFailedBriefly(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(filepath.Join(e.hc, "fail-run"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.run(nil, "add", "--repo", e.repo, "x", "--start", "auto", "--prompt", strings.Repeat("long prompt ", 100))
	tk := e.show("FP-1")
	if tk.State != "failed" || len(tk.Status) > 300 || !strings.Contains(tk.Status, "no such program") {
		t.Fatalf("%d chars: %s", len(tk.Status), tk.Status)
	}
}

func TestEachReadyRecordsTheBranchHead(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.config("[review]\non = false\n")
	tk := e.show(e.add("x", "--start", "auto"))
	e.commit(tk.Worktree, "a.txt", "1")
	e.ok(worker(tk.ID), "ready", "--proof", e.proofIn(tk.Worktree))
	first := e.git(tk.Worktree, "rev-parse", "HEAD")
	e.ok(nil, "reject", tk.ID, "more")
	e.commit(tk.Worktree, "b.txt", "2")
	e.ok(worker(tk.ID), "ready", "--proof", e.proofIn(tk.Worktree))
	second := e.git(tk.Worktree, "rev-parse", "HEAD")
	if got := e.show(tk.ID).Heads; len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("heads %v, want [%s %s]", got, first, second)
	}
}

func TestAddBaseWorksOnAFeatureBranchAndAcceptMergesIntoIt(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.git(e.repo, "branch", "feat/portal")
	id := e.add("x", "--start", "auto", "--review", "off", "--base", "feat/portal")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.commit(e.repo, "other.txt", "main moved") // main moving is no concern of the task
	e.ok(nil, "accept", id)
	e.wantState(id, "done")
	if got := e.git(e.repo, "show", "feat/portal:feature.txt"); got != "done" {
		t.Errorf("feat/portal lacks the work: %q", got)
	}
	if out := e.git(e.repo, "ls-tree", "--name-only", "main"); strings.Contains(out, "feature.txt") {
		t.Errorf("main got the work: %q", out)
	}
}

func TestAddBaseMustBeAnExistingBranch(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	_, errs, code := e.run(nil, "add", "--repo", e.repo, "x", "--base", "nope")
	if code == 0 || !strings.Contains(errs, "--base nope") {
		t.Errorf("code %d, stderr %q", code, errs)
	}
}

func TestPRPushesAFeatureBaseThatIsNotOnOrigin(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")
	e.git(e.repo, "branch", "feat/portal")

	id := e.add("x", "--start", "auto", "--review", "off", "--base", "feat/portal")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "v1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.wantState(id, "ready")
	if got := e.git(origin, "rev-parse", "feat/portal"); got != e.git(e.repo, "rev-parse", "feat/portal") {
		t.Errorf("feature base not pushed: %s", got)
	}
	if gh := e.read("hc/gh.log"); !strings.Contains(gh, "pr create --base feat/portal ") {
		t.Errorf("gh calls:\n%s", gh)
	}
}

func TestAcceptNamesABaseCheckedOutInAnotherWorktree(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.git(e.repo, "branch", "feat/portal")
	e.git(e.repo, "worktree", "add", "-q", filepath.Join(e.dir, "mine"), "feat/portal")
	id := e.add("x", "--start", "auto", "--review", "off", "--base", "feat/portal")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "v1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	_, errs, code := e.run(nil, "accept", id)
	if code == 0 || !strings.Contains(errs, "checked out in another worktree") {
		t.Errorf("code %d, stderr %q", code, errs)
	}
}

func TestPRMergeBringsTheLocalFeatureBaseUpToDate(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")
	e.git(e.repo, "branch", "feat/portal")
	e.git(e.repo, "push", "-q", "origin", "feat/portal")

	id := e.add("one", "--start", "auto", "--review", "off", "--base", "feat/portal")
	tk := e.show(id)
	e.commit(tk.Worktree, "one.txt", "1")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	// what GitHub does on "pr merge --squash": the work lands on origin's base
	merge := fmt.Sprintf("set -e; d=$(mktemp -d); git clone -q -b feat/portal %s $d; cd $d; git merge -q --squash origin/%s; "+
		"GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t git commit -q -m squash; git push -q origin feat/portal\n", origin, tk.Branch)
	if err := os.WriteFile(filepath.Join(e.hc, "on-merge"), []byte(merge), 0o644); err != nil {
		t.Fatal(err)
	}
	e.ok(nil, "accept", id)
	e.wantState(id, "done")
	if got := e.git(e.repo, "show", "feat/portal:one.txt"); got != "1" {
		t.Errorf("local feat/portal lacks task one's merge: %q", got)
	}
	// the next task of the stack starts from it
	id2 := e.add("two", "--start", "auto", "--review", "off", "--base", "feat/portal")
	if got := e.git(e.show(id2).Worktree, "show", "HEAD:one.txt"); got != "1" {
		t.Errorf("task two's worktree lacks one.txt: %q", got)
	}
}

func TestBriefsTeachThePersonAndPointAtTheRepoDomainDocs(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.commit(e.repo, "CONTEXT.md", "**Lead**: a contact not yet qualified.")
	os.MkdirAll(filepath.Join(e.repo, "docs", "adr"), 0o755)
	e.commit(e.repo, "docs/adr/0001-x.md", "# x")
	id := e.add("x", "--start", "auto")
	tk := e.show(id)
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	log := e.hcLog()
	for _, want := range []string{
		"## What you should now know",        // worker writes it
		"Read CONTEXT.md and docs/adr/",      // worker reads the domain docs
		"term that drifts from CONTEXT.md",   // reviewer checks the vocabulary
		"structural decision without an ADR", // reviewer checks decisions
	} {
		if !strings.Contains(log, want) {
			t.Errorf("briefs lack %q:\n%s", want, log)
		}
	}
}

func TestBriefsSkipDomainDocsARepoDoesNotHave(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto")
	tk := e.show(id)
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	log := e.hcLog()
	if !strings.Contains(log, "## What you should now know") {
		t.Errorf("worker brief lacks the knowledge section:\n%s", log)
	}
	for _, no := range []string{"CONTEXT.md", "docs/adr"} {
		if strings.Contains(log, no) {
			t.Errorf("briefs cite %q in a repo without it:\n%s", no, log)
		}
	}
}

func TestARejectAsksToRecordThePersonsDecision(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.ok(nil, "reject", id, "drop the backfill")
	if log := e.hcLog(); !strings.Contains(log, "a decision of the person") {
		t.Errorf("reject note does not ask to record the decision:\n%s", log)
	}
}

func TestReadyNotifiesOnceWithIdTitleAndRepo(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("Cache the lists", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	n := e.read("notified")
	lines := strings.Count(n, "\n")
	if lines != 1 {
		t.Fatalf("expected exactly 1 notification, got %d:\n%s", lines, n)
	}
	for _, want := range []string{id, "Cache the lists", e.repo} {
		if !strings.Contains(n, want) {
			t.Errorf("notification lacks %q:\n%s", want, n)
		}
	}
}

func TestReadyNotificationDoesNotFireOnOtherTransitions(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	id := e.add("x", "--start", "auto")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")

	// running → review: no ready notification
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	if n := e.read("notified"); n != "" {
		t.Fatalf("notified on running→review:\n%s", n)
	}

	// review → running (verdict fail): no ready notification
	e.ok(reviewer(id), "finding", "major", "cache never expires")
	e.ok(reviewer(id), "verdict", "fail")
	if n := e.read("notified"); n != "" {
		t.Fatalf("notified on review→running:\n%s", n)
	}

	// running → review again, then review → ready: exactly one notification
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	if n := e.read("notified"); n != "" {
		t.Fatalf("notified on second running→review:\n%s", n)
	}
	e.ok(reviewer(id), "resolve", "F1", "fixed", "ok")
	e.ok(reviewer(id), "verdict", "pass")
	n := e.read("notified")
	if lines := strings.Count(n, "\n"); lines != 1 {
		t.Fatalf("expected exactly 1 notification after ready, got %d:\n%s", lines, n)
	}
}

func TestReadyNotificationCanBeDisabled(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "notify.ready", "false", "--everywhere")
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))
	e.wantState(id, "ready")
	if n := e.read("notified"); n != "" {
		t.Fatalf("notified despite notify.ready=false:\n%s", n)
	}
}

func TestReadyNotificationCustomFormat(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "notify.ready_format", "{id} done: {title} @ {repo}", "--everywhere")
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	n := e.read("notified")
	want := id + " done: x @ " + e.repo
	if !strings.Contains(n, want) {
		t.Fatalf("custom format not applied, got %q, want substring %q", n, want)
	}
}

func TestReadyNotificationEmptyFormatStaysEmpty(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	e.ok(nil, "settings", "set", "notify.ready_format", "", "--everywhere")
	id := e.add("x", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "feature.txt", "done")
	e.ok(worker(id), "ready", "--proof", e.proofIn(tk.Worktree))

	// An explicitly empty format yields an empty headline, not the default.
	if n := e.read("notified"); n != "\n" {
		t.Fatalf("empty format must not fall back to the default, got %q", n)
	}
}
