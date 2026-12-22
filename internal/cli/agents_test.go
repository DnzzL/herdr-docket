package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/store"
	dt "github.com/DnzzL/herdr-docket/internal/task"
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
	var doc struct {
		Agents []struct {
			Name    string   `json:"name"`
			Models  []string `json:"models"`
			Model   bool     `json:"model"`
			Efforts []string `json:"efforts"`
		} `json:"agents"`
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "agents", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	agents := doc.Agents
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
	piModels := "," + strings.Join(agents[got["pi"]].Models, ",") + ","
	for _, want := range []string{"mistral-5-flash", "nano"} {
		if !strings.Contains(piModels, ","+want+",") {
			t.Errorf("pi models lack %q: %+v", want, agents[got["pi"]].Models)
		}
	}
}

// claudeBlock restates the default claude agent: mentioning [agents.claude]
// in the file replaces the default entry, so a tiers table comes after it.
const claudeBlock = "[agents.claude]\ncommand = [\"claude\", \"--model\", \"{model}\", \"--effort\", \"{effort}\"]\nmodels = [\"opus\", \"sonnet\", \"haiku\", \"fable\"]\n"

// [agents.<name>.tiers] labels models for display: docket agents shows the
// label next to the model and prints the repo's role defaults, and --json
// carries both next to the fields it always had.
func TestAgentsTiersAndRoleDefaults(t *testing.T) {
	e := newEnv(t)
	real, _ := filepath.EvalSymlinks(e.repo)
	e.config(claudeBlock + "[agents.claude.tiers]\nopus = \"premium\"\nhaiku = \"cheap\"\n" +
		fmt.Sprintf("[repos.%q]\nworker.model = \"haiku\"\n", real))

	out := e.ok(nil, "agents", "--repo", e.repo)
	for _, want := range []string{
		"models: opus (premium), sonnet, haiku (cheap), fable  effort: yes",
		"roles for " + real + ":",
		"claude·haiku·medium",
		"(worker.agent, worker.model, worker.effort)",
		"claude·opus·high",
		"(review.agent, review.model, review.effort)",
		"claude·sonnet·low",
		"(captain.agent, captain.model, captain.effort)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("agents output lacks %q:\n%s", want, out)
		}
	}

	var doc struct {
		Agents []struct {
			Name    string            `json:"name"`
			Models  []string          `json:"models"`
			Model   bool              `json:"model"`
			Efforts []string          `json:"efforts"`
			Tiers   map[string]string `json:"tiers"`
		} `json:"agents"`
		Roles map[string]struct {
			Agent  string            `json:"agent"`
			Model  string            `json:"model"`
			Effort string            `json:"effort"`
			Keys   map[string]string `json:"keys"`
		} `json:"roles"`
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "agents", "--repo", e.repo, "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	byName := map[string]int{}
	for i, a := range doc.Agents {
		byName[a.Name] = i
	}
	claude := doc.Agents[byName["claude"]]
	if len(claude.Models) != 4 || !claude.Model || len(claude.Efforts) == 0 {
		t.Errorf("claude lost its old fields: %+v", claude)
	}
	if claude.Tiers["opus"] != "premium" || claude.Tiers["haiku"] != "cheap" || claude.Tiers["sonnet"] != "" {
		t.Errorf("claude tiers: %+v", claude.Tiers)
	}
	if vibe := doc.Agents[byName["vibe"]]; vibe.Model || len(vibe.Efforts) != 0 || len(vibe.Tiers) != 0 {
		t.Errorf("vibe takes neither model nor effort nor tiers: %+v", vibe)
	}
	if w := doc.Roles["worker"]; w.Agent != "claude" || w.Model != "haiku" || w.Effort != "medium" ||
		w.Keys["agent"] != "worker.agent" || w.Keys["model"] != "worker.model" || w.Keys["effort"] != "worker.effort" {
		t.Errorf("worker role: %+v", w)
	}
	if r := doc.Roles["review"]; r.Agent != "claude" || r.Model != "opus" || r.Effort != "high" || r.Keys["model"] != "review.model" {
		t.Errorf("review role: %+v", r)
	}
	if c := doc.Roles["captain"]; c.Model != "sonnet" || c.Effort != "low" || c.Keys["effort"] != "captain.effort" {
		t.Errorf("captain role: %+v", c)
	}
}

// A tier is a short one-line string: over 24 chars or with a newline is
// rejected at config load, an unknown key inside [agents.*] still is, and no
// docket settings key touches tiers.
func TestAgentTiersAreValidatedAndFileOnly(t *testing.T) {
	e := newEnv(t)
	e.config(claudeBlock + "[agents.claude.tiers]\nopus = \"" + strings.Repeat("x", 25) + "\"\n")
	if _, errs, code := e.run(nil, "agents"); code == 0 || !strings.Contains(errs, "agents.claude.tiers.opus") || !strings.Contains(errs, "24") {
		t.Fatalf("25-char tier accepted: exit %d, %q", code, errs)
	}
	e.config(claudeBlock + "[agents.claude.tiers]\nopus = \"a\\nb\"\n")
	if _, errs, code := e.run(nil, "agents"); code == 0 || !strings.Contains(errs, "agents.claude.tiers.opus") || !strings.Contains(errs, "newline") {
		t.Fatalf("newline tier accepted: exit %d, %q", code, errs)
	}
	e.config(claudeBlock + "[agents.claude.tiers]\nopus = \"" + strings.Repeat("x", 24) + "\"\n") // 24 chars is fine
	if out := e.ok(nil, "agents"); !strings.Contains(out, "opus ("+strings.Repeat("x", 24)+")") {
		t.Fatalf("24-char tier rejected:\n%s", out)
	}
	e.config(claudeBlock + "tier = \"premium\"\n") // a typo stays an unknown key
	if _, errs, code := e.run(nil, "agents"); code == 0 || !strings.Contains(errs, "unknown keys agents.claude.tier") {
		t.Fatalf("unknown key in [agents.*] accepted: exit %d, %q", code, errs)
	}
	e.config(claudeBlock + "[agents.claude.tiers]\nopus = \"premium\"\n")
	if _, errs, code := e.run(nil, "settings", "set", "agents.claude.tiers.opus", "cheap"); code == 0 || !strings.Contains(errs, "unknown setting") {
		t.Fatalf("settings accepted a tier: exit %d, %q", code, errs)
	}
}

// docket show prints one agent/model/effort line when the task has them, and
// no agent line when it has none.
func TestShowPrintsTheAgentLine(t *testing.T) {
	e := newEnv(t)
	id := e.add("x", "--agent", "claude", "--model", "opus", "--effort", "high")
	if out := e.ok(nil, "show", id); !strings.Contains(out, "agent: claude  model: opus  effort: high\n") {
		t.Fatalf("show lacks the agent line:\n%s", out)
	}
	id2 := e.add("y", "--agent", "pi") // no model, no effort
	if out := e.ok(nil, "show", id2); !strings.Contains(out, "\nagent: pi\n") {
		t.Fatalf("show for an agent without a model:\n%s", out)
	}
	id3 := e.add("z")
	if out := e.ok(nil, "show", id3); strings.Contains(out, "agent:") {
		t.Fatalf("show prints an agent line for a task without one:\n%s", out)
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

// An agent whose command has no {model} or {effort} takes none: a task that
// supplies one fails loudly instead of dropping it. An agent with the
// placeholder keeps free-form values.
func TestAddFailsLoudWhenModelOrEffortGoUnused(t *testing.T) {
	e := newEnv(t)
	if _, errs, code := e.run(nil, "add", "--repo", e.repo, "x", "--agent", "vibe", "--model", "foo"); code == 0 ||
		!strings.Contains(errs, "vibe") || !strings.Contains(errs, "takes no model flag") {
		t.Fatalf("add --agent vibe --model foo: exit %d, %q", code, errs)
	}
	if _, errs, code := e.run(nil, "add", "--repo", e.repo, "x", "--agent", "vibe", "--effort", "high"); code == 0 ||
		!strings.Contains(errs, "takes no effort flag") {
		t.Fatalf("add --agent vibe --effort high: exit %d, %q", code, errs)
	}
	id := e.add("x", "--agent", "claude", "--model", "foo") // a free-form model is kept
	if tk := e.show(id); tk.Agent != "claude" || tk.Model != "foo" {
		t.Fatalf("claude --model foo not kept: %+v", tk)
	}
	id = e.add("y", "--model", "bar") // no --agent: the worker's agent takes it
	if tk := e.show(id); tk.Model != "bar" {
		t.Fatalf("default agent's --model bar not kept: %+v", tk)
	}
	e.config("[worker]\nagent = \"vibe\"\n") // the worker's agent takes no model
	if _, errs, code := e.run(nil, "add", "--repo", e.repo, "z", "--model", "foo"); code == 0 ||
		!strings.Contains(errs, "takes no model flag") {
		t.Fatalf("add --model foo with worker vibe: exit %d, %q", code, errs)
	}
}

// A role whose agent's command has no {model} cannot hold a model: the config
// file and docket settings are both refused, loudly, and nothing is stored.
func TestRoleModelTheAgentCannotTakeIsRejected(t *testing.T) {
	e := newEnv(t)
	e.config("[worker]\nagent = \"vibe\"\nmodel = \"opus\"\n") // both in one file table
	if _, errs, code := e.run(nil, "settings", "--everywhere"); code == 0 ||
		!strings.Contains(errs, "worker") || !strings.Contains(errs, "takes no model flag") {
		t.Fatalf("file worker vibe+model: exit %d, %q", code, errs)
	}
	e.config("")
	e.ok(nil, "settings", "set", "worker.agent", "vibe", "--everywhere") // alone: the default model is dropped
	if _, errs, code := e.run(nil, "settings", "set", "worker.model", "opus", "--everywhere"); code == 0 ||
		!strings.Contains(errs, "takes no model flag") {
		t.Fatalf("settings set worker.model with vibe: exit %d, %q", code, errs)
	}
	if s := e.settings("--everywhere"); s["worker.model"].Value != "" {
		t.Fatalf("worker.model stored anyway: %+v", s["worker.model"])
	}
	e.config("[repos.\"" + e.repo + "\"]\nworker.agent = \"vibe\"\nworker.model = \"opus\"\n") // a repo table too
	if _, errs, code := e.run(nil, "settings", "--repo", e.repo); code == 0 ||
		!strings.Contains(errs, "takes no model flag") {
		t.Fatalf("repo table vibe+model: exit %d, %q", code, errs)
	}
}

// Argv is the one choke point every caller goes through (add, replay,
// validate, and the act launch path): a supplied model/effort the agent's
// command cannot take is an error there, whatever the caller. An empty one
// drops its flag and means the agent's own default.
func TestArgvRefusesWhatTheAgentCannotTake(t *testing.T) {
	e := newEnv(t) // default agents: claude takes {model}/{effort}, vibe takes neither
	cfg, err := config.Load(e.cfg, e.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent, model, effort string
		wantErr              []string // substrings the error must contain; nil: argv must be built
		wantArgv             string
	}{
		{"claude", "", "", nil, "claude"},
		{"claude", "foo", "", nil, "claude --model foo"},
		{"claude", "", "high", nil, "claude --effort high"},
		{"claude", "foo", "high", nil, "claude --model foo --effort high"},
		{"vibe", "", "", nil, "vibe --trust --agent auto-approve"},
		{"vibe", "foo", "", []string{"takes no model flag", `"foo"`}, ""},
		{"vibe", "", "high", []string{"takes no effort flag", `"high"`}, ""},
		{"vibe", "foo", "high", []string{"takes no model flag", "takes no effort flag"}, ""},
		{"nope", "foo", "", []string{"no [agents.nope] command"}, ""},
	} {
		argv, err := cfg.Argv(tc.agent, tc.model, tc.effort)
		if tc.wantErr == nil {
			if err != nil || strings.Join(argv, " ") != tc.wantArgv {
				t.Errorf("Argv(%s, %q, %q) = %q, %v; want %q", tc.agent, tc.model, tc.effort, strings.Join(argv, " "), err, tc.wantArgv)
			}
			continue
		}
		if err == nil {
			t.Errorf("Argv(%s, %q, %q) = %q, nil; want an error", tc.agent, tc.model, tc.effort, strings.Join(argv, " "))
			continue
		}
		for _, w := range tc.wantErr {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("Argv(%s, %q, %q) error %q lacks %q", tc.agent, tc.model, tc.effort, err, w)
			}
		}
	}
}

// A task row stored before HD-9's add-check (main accepted
// "add --agent vibe --model foo") still fails closed at spawn: the launch
// path goes through Argv too, so the task fails with the clear message
// instead of running on the agent's own model while show prints the other.
func TestStoredRowWithUnusableModelFailsClosedAtLaunch(t *testing.T) {
	e := newEnv(t)
	e.gitRepo()
	insert := func(agent, model, effort string) string {
		e.t.Helper()
		st, err := store.Open(e.t.Context(), e.db)
		if err != nil {
			e.t.Fatal(err)
		}
		defer st.Close() //nolint:errcheck
		var id string
		if err := st.Do(e.t.Context(), func(x *store.Tx) error {
			tk, err := x.Add(dt.Prefix(filepath.Base(e.repo)), dt.Task{
				Repo: e.repo, Title: "old row", State: dt.Todo, Start: dt.Manual,
				Agent: agent, Model: model, Effort: effort,
			})
			id = tk.ID
			return err
		}); err != nil {
			e.t.Fatal(err)
		}
		return id
	}
	bad := insert("vibe", "foo", "")
	if _, errs, code := e.run(nil, "start", bad); code == 0 || !strings.Contains(errs, "agent vibe takes no model flag") {
		t.Fatalf("start on the stored vibe+foo row: exit %d, %q", code, errs)
	}
	if tk := e.show(bad); tk.State != "failed" || !strings.Contains(tk.Status, "agent vibe takes no model flag") {
		t.Fatalf("stored vibe+foo row: state %s status %q", tk.State, tk.Status)
	}
	if strings.Contains(e.hcLog(), "vibe --trust") {
		t.Fatalf("the agent was spawned anyway:\n%s", e.hcLog())
	}
	// controls: what the agent can take launches, and so does no model at all
	good, plain := insert("claude", "foo", "high"), insert("vibe", "", "")
	e.ok(nil, "start", good)
	e.ok(nil, "start", plain)
	e.wantState(good, "running")
	e.wantState(plain, "running")
	log := e.hcLog()
	for _, want := range []string{"claude --model foo --effort high", "vibe --trust --agent auto-approve"} {
		if !strings.Contains(log, want) {
			t.Errorf("hc log lacks %q:\n%s", want, log)
		}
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

func TestWorkerBriefSaysShapeListsEveryTouchedFile(t *testing.T) {
	e := newEnv(t)
	e.add("x", "--start", "auto")
	for _, want := range []string{"shape.md lists EVERY file the change touches, not a representative subset", "reconcile it against git diff before ready", "the reviewer checks shape against the diff"} {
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
