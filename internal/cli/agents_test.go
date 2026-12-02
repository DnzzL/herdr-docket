package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddWithAgentModelAndEffort(t *testing.T) {
	e := newEnv(t)
	e.add("x", "--start", "auto", "--agent", "pi", "--model", "gpt-6", "--effort", "high")
	if !strings.Contains(e.hcLog(), "pi --model gpt-6 --thinking high You work") {
		t.Fatalf("pi argv:\n%s", e.hcLog())
	}
	e.add("y", "--start", "auto", "--agent", "vibe") // no model, no effort
	if !strings.Contains(e.hcLog(), "vibe --trust --agent auto-approve You work on docket task FP-2") {
		t.Fatalf("vibe argv:\n%s", e.hcLog())
	}
	e.add("w", "--start", "auto", "--agent", "pi") // no model: pi's own, and no --model flag
	if !strings.Contains(e.hcLog(), "DOCKET_BIN=/opt/docket pi --thinking medium You work on docket task FP-3") {
		t.Fatalf("pi without a model:\n%s", e.hcLog())
	}
	if _, _, code := e.run(nil, "add", "--repo", e.repo, "z", "--effort", "huge"); code == 0 {
		t.Fatalf("bad effort accepted")
	}
}

func TestAgentsListsModelsAndEfforts(t *testing.T) {
	e := newEnv(t)
	var agents []struct {
		Name    string
		Models  []string
		Model   bool
		Efforts []string
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "agents", "--json")), &agents); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for i, a := range agents {
		got[a.Name] = i
	}
	claude, vibe := agents[got["claude"]], agents[got["vibe"]]
	if len(claude.Models) == 0 || !claude.Model || len(claude.Efforts) == 0 {
		t.Errorf("claude: %+v", claude)
	}
	if vibe.Model || len(vibe.Efforts) != 0 {
		t.Errorf("vibe takes neither model nor effort: %+v", vibe)
	}
}

func TestTaskStepsAndPRTextReachTheWorker(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n[task]\nsetup = \"devenv shell, copy .env\"\nfinish = \"run just check\"\n")
	e.add("x", "--start", "auto")
	log := e.hcLog()
	for _, want := range []string{"Before the work: devenv shell, copy .env", "Before you say ready: run just check", "write .docket/pr.md", "pr skill"} {
		if !strings.Contains(log, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
}

func TestPRUsesTheWorkersTitleAndBody(t *testing.T) {
	e := newEnv(t)
	e.config("pr = true\n")
	e.gitRepo()
	origin := filepath.Join(e.dir, "origin.git")
	e.git(e.dir, "init", "-q", "--bare", origin)
	e.git(e.repo, "remote", "add", "origin", origin)
	e.git(e.repo, "push", "-q", "origin", "main")
	id := e.add("Cache the lists", "--start", "auto", "--review", "off")
	tk := e.show(id)
	e.commit(tk.Worktree, "f.txt", "x")
	proof := e.proofIn(tk.Worktree)
	os.WriteFile(filepath.Join(filepath.Dir(proof), "pr.md"), []byte("feat(portal): cache the lists\n\n## Summary\nTTL 5 min\n"), 0o644)
	e.ok(worker(id), "ready", "--proof", proof)
	gh := e.read("hc/gh.log")
	if !strings.Contains(gh, "--title feat(portal): cache the lists --body-file ") {
		t.Fatalf("gh: %s", gh)
	}
	body := gh[strings.Index(gh, "--body-file ")+len("--body-file "):]
	body = strings.TrimSpace(strings.Split(body, "\n")[0])
	if b, _ := os.ReadFile(body); string(b) != "## Summary\nTTL 5 min\n" {
		t.Fatalf("body %q", b)
	}
}

func TestNotifyTellsThePerson(t *testing.T) {
	e := newEnv(t)
	e.ok(map[string]string{"DOCKET_REPO": e.repo}, "notify", "needs the Stripe key")
	if !strings.Contains(e.read("notified"), "frk_portal: needs you") {
		t.Fatalf("notified: %q", e.read("notified"))
	}
}

func TestAnotherAgentDropsTheDefaultModel(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "settings", "set", "worker.agent", "pi", "--everywhere") // the default model, sonnet, is claude's
	e.add("a", "--start", "auto")
	if !strings.Contains(e.hcLog(), "DOCKET_BIN=/opt/docket pi --thinking medium You work on docket task FP-1") {
		t.Fatalf("pi from settings:\n%s", e.hcLog())
	}
	e.config("[review]\nagent = \"codex\"\n[repos.\"" + e.repo + "\"]\nworker.agent = \"vibe\"\n") // same in the file
	e.ok(nil, "settings", "unset", "worker.agent", "--everywhere")
	if s := e.settings("--repo", e.repo); s["worker.model"].Value != "" {
		t.Fatalf("the repo table's agent kept sonnet: %+v", s["worker.model"])
	}
	if s := e.settings("--everywhere"); s["review.model"].Value != "" || s["worker.model"].Value != "sonnet" {
		t.Fatalf("models: review %+v, worker %+v", s["review.model"], s["worker.model"])
	}
	e.ok(nil, "settings", "set", "review.agent", "claude", "--everywhere")
	e.ok(nil, "settings", "set", "review.model", "haiku", "--everywhere") // a model set with it stays
	if s := e.settings("--everywhere"); s["review.model"].Value != "haiku" {
		t.Fatalf("review model: %+v", s["review.model"])
	}
}

func TestWorkerIsAskedForScreenshotsOffProduction(t *testing.T) {
	e := newEnv(t)
	e.add("x", "--start", "auto")
	for _, want := range []string{"BEFORE screenshot first", ".docket/before.png", ".docket/after.png", "Before / After", "never production"} {
		if !strings.Contains(e.hcLog(), want) {
			t.Errorf("brief lacks %q", want)
		}
	}
}

func TestReviewRulesReachEveryReviewer(t *testing.T) {
	e := newEnv(t)
	e.ok(nil, "settings", "set", "review.rules", "Check every UI change has before and after screenshots.", "--everywhere")
	id := e.add("x", "--start", "auto")
	e.ok(worker(id), "ready", "--proof", e.proof())
	if !strings.Contains(e.hcLog(), "Also check: Check every UI change has before and after screenshots.") {
		t.Fatalf("reviewer brief lacks the rules:\n%s", e.hcLog())
	}
}

func TestWorkerDrawsTheShapeAndReviewerChecksIt(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--start", "auto")
	if !strings.Contains(e.hcLog(), "write .docket/shape.md") {
		t.Errorf("worker brief lacks the shape")
	}
	e.ok(worker(id), "ready", "--proof", e.proof())
	if !strings.Contains(e.hcLog(), "shape.md") || !strings.Contains(e.hcLog(), "matches the diff") {
		t.Errorf("reviewer brief doesn't check the shape:\n%s", e.hcLog())
	}
}
