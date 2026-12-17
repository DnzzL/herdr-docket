package cli_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeFeed stands in for an external work list (gh issue list --json ...):
// two well-formed "id<TAB>title" items among blank and malformed lines.
const fakeFeed = `#!/bin/sh
printf '101\tFirst inbound item\n'
printf '\n'
printf 'no tab on this line\n'
printf '\tonly a tab, empty id\n'
printf '202\t\n'
printf '102\tSecond inbound item\n'
`

// feed puts an executable script on the PATH (the fake hc's folder is first).
func (e *env) feed(name, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.hc, name), []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

// automationConfig is the config extra for one automation of e.repo.
func (e *env) automationConfig(name, body string) string {
	real, _ := filepath.EvalSymlinks(e.repo)
	return fmt.Sprintf("[automations.%s]\nrepo = %q\n%s\n", name, real, body)
}

// sourcedTask is the part of ls --json / show --json the automation tests read.
type sourcedTask struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Start  string `json:"start"`
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
	Source string `json:"source"`
	Agent  string `json:"agent"`
	Model  string `json:"model"`
}

func (e *env) list() []sourcedTask {
	e.t.Helper()
	var out []sourcedTask
	if err := json.Unmarshal([]byte(e.ok(nil, "ls", "--repo", e.repo, "--json")), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// One tick runs the configured command and adds one task per new item, with
// the Source set; a second tick adds nothing. Malformed feed lines are skipped.
func TestTickRunsAnAutomationAndDedupesBySource(t *testing.T) {
	e := newEnv(t)
	e.feed("feed", fakeFeed)
	e.config(e.automationConfig("factory",
		"command = \"feed\"\nprompt = \"Work on #{id}: {title}\"\n"))

	e.ok(nil, "tick")
	tasks := e.list()
	if len(tasks) != 2 {
		t.Fatalf("got %d tasks, want 2 (blank/malformed lines skipped): %+v", len(tasks), tasks)
	}
	want := []sourcedTask{
		{ID: "FP-1", State: "todo", Start: "manual", Title: "First inbound item",
			Prompt: "Work on #101: First inbound item", Source: "automation:factory/101"},
		{ID: "FP-2", State: "todo", Start: "manual", Title: "Second inbound item",
			Prompt: "Work on #102: Second inbound item", Source: "automation:factory/102"},
	}
	for i, w := range want {
		if got := tasks[i]; got != w {
			t.Errorf("task %d: got %+v, want %+v", i, got, w)
		}
	}
	if out := e.ok(nil, "ls", "--repo", e.repo); !strings.Contains(out, "[source: automation:factory/101]") {
		t.Errorf("ls lacks the source: %q", out)
	}
	out := e.ok(nil, "show", "FP-1")
	if !strings.Contains(out, "source: automation:factory/101\n") || !strings.Contains(out, "prompt: Work on #101: First inbound item\n") {
		t.Errorf("show lacks the source/prompt lines: %q", out)
	}

	e.ok(nil, "tick") // again: the same items are not added twice
	if got := len(e.list()); got != 2 {
		t.Fatalf("after a second tick: %d tasks, want 2", got)
	}
}

// A failing command (non-zero exit) records an event to "automation" and a
// notify, and tick goes on with the other automations, exiting 0.
func TestFailingAutomationCommandRecordsEventAndNotifyAndTickContinues(t *testing.T) {
	e := newEnv(t)
	e.feed("feed", fakeFeed)
	real, _ := filepath.EvalSymlinks(e.repo)
	e.config(fmt.Sprintf("[automations.broken]\nrepo = %q\ncommand = \"echo boom >&2; exit 3\"\n"+
		"[automations.factory]\nrepo = %q\ncommand = \"feed\"\nprompt = \"Work on #{id}: {title}\"\n", real, real))

	e.ok(nil, "tick") // the failure is recorded, not returned: tick exits 0
	if got := len(e.list()); got != 2 {
		t.Fatalf("the other automation did not run: %d tasks, want 2", got)
	}
	evs := e.events("--only", "automation")
	if len(evs) != 1 || !strings.Contains(evs[0], "→automation") ||
		!strings.Contains(evs[0], "broken") || !strings.Contains(evs[0], "boom") {
		t.Fatalf("events: %v", evs)
	}
	if n := e.read("notified"); !strings.Contains(n, "automation broken") {
		t.Fatalf("no notify for the failed automation: %q", n)
	}
}

// start = "auto" (configured) queues the new tasks and tick starts them in
// free slots, with the automation's agent and model.
func TestAutomationWithStartAutoStartsItsTasks(t *testing.T) {
	e := newEnv(t)
	e.feed("feed", fakeFeed)
	e.config(e.automationConfig("urgent", "command = \"feed\"\nstart = \"auto\"\nagent = \"pi\"\nmodel = \"gpt-6\"\n"))

	e.ok(nil, "tick")
	tasks := e.list()
	if len(tasks) != 2 || tasks[0].State != "running" || tasks[1].State != "running" {
		t.Fatalf("start auto: %+v", tasks)
	}
	if tk := tasks[0]; tk.Start != "auto" || tk.Agent != "pi" || tk.Model != "gpt-6" {
		t.Fatalf("start/agent/model: %+v", tk)
	}
	if !strings.Contains(e.hcLog(), "pi --model gpt-6") {
		t.Errorf("the automation's agent did not start the worker:\n%s", e.hcLog())
	}
}

// docket automations lists the configured automations and how many tasks each
// created; --repo filters to one repo, --json prints them.
func TestAutomationsCommandListsThemWithTaskCounts(t *testing.T) {
	e := newEnv(t)
	if out := e.ok(nil, "automations"); out != "" {
		t.Fatalf("no automations configured: %q", out)
	}
	e.feed("feed", fakeFeed)
	other := t.TempDir()
	otherReal, _ := filepath.EvalSymlinks(other)
	real, _ := filepath.EvalSymlinks(e.repo)
	e.config(fmt.Sprintf("[automations.factory]\nrepo = %q\ncommand = \"feed\"\nprompt = \"P\"\n"+
		"[automations.other]\nrepo = %q\ncommand = \"true\"\nstart = \"next\"\nagent = \"claude\"\nmodel = \"opus\"\n", real, otherReal))

	if out := e.ok(nil, "automations"); !strings.Contains(out, "factory") || !strings.Contains(out, "other") ||
		!strings.Contains(out, "start next") || !strings.Contains(out, "agent claude") || !strings.Contains(out, "tasks 0") {
		t.Fatalf("automations before any tick: %q", out)
	}
	e.ok(nil, "tick")
	out := e.ok(nil, "automations")
	if !strings.Contains(out, "factory") || !strings.Contains(out, "tasks 2") || !strings.Contains(out, "other") {
		t.Fatalf("automations after tick: %q", out)
	}
	if out := e.ok(nil, "automations", "--repo", e.repo); strings.Contains(out, "other") || !strings.Contains(out, "factory") {
		t.Fatalf("automations --repo: %q", out)
	}
	var views []struct {
		Name  string `json:"name"`
		Repo  string `json:"repo"`
		Start string `json:"start"`
		Agent string `json:"agent"`
		Model string `json:"model"`
		Tasks int    `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "automations", "--json")), &views); err != nil {
		t.Fatal(err)
	}
	byName := map[string]int{}
	for _, v := range views {
		byName[v.Name] = v.Tasks
		if v.Name == "other" && (v.Start != "next" || v.Agent != "claude" || v.Model != "opus" || v.Repo != otherReal) {
			t.Errorf("other: %+v", v)
		}
	}
	if byName["factory"] != 2 || byName["other"] != 0 {
		t.Fatalf("json task counts: %v", byName)
	}
}

// An automation whose repo is not on this machine is skipped silently.
func TestAutomationWhoseRepoIsMissingIsSkipped(t *testing.T) {
	e := newEnv(t)
	e.feed("feed", fakeFeed)
	e.config(fmt.Sprintf("[automations.factory]\nrepo = %q\ncommand = \"feed\"\n",
		filepath.Join(e.dir, "gone")))
	e.ok(nil, "tick")
	if got := len(e.list()); got != 0 {
		t.Fatalf("got %d tasks, want 0", got)
	}
}

// [automations] is strict and machine-file only: unknown keys rejected, no
// docket settings key, no per-repo table, repo/command required, start and
// agent validated.
func TestAutomationsConfigIsStrictAndFileOnly(t *testing.T) {
	e := newEnv(t)
	real, _ := filepath.EvalSymlinks(e.repo)

	e.config(fmt.Sprintf("[automations.x]\nrepo = %q\ncommand = \"true\"\nbogus = 1\n", real))
	if _, errs, code := e.run(nil, "ls", "--repo", e.repo); code == 0 || !strings.Contains(errs, "unknown keys automations.x.bogus") {
		t.Fatalf("unknown key inside an automation: exit %d, %q", code, errs)
	}
	e.config(fmt.Sprintf("[automations.x]\nrepo = %q\ncommand = \"true\"\n", real))
	if _, errs, code := e.run(nil, "settings", "set", "automations.x.command", "false"); code == 0 || !strings.Contains(errs, "unknown setting") {
		t.Fatalf("settings accepted an automation key: exit %d, %q", code, errs)
	}
	e.config("[automations.x]\ncommand = \"true\"\n")
	if _, errs, code := e.run(nil, "ls", "--repo", e.repo); code == 0 || !strings.Contains(errs, "repo is required") {
		t.Fatalf("missing repo: exit %d, %q", code, errs)
	}
	e.config(fmt.Sprintf("[automations.x]\nrepo = %q\n", real))
	if _, errs, code := e.run(nil, "ls", "--repo", e.repo); code == 0 || !strings.Contains(errs, "command is required") {
		t.Fatalf("missing command: exit %d, %q", code, errs)
	}
	e.config(fmt.Sprintf("[automations.x]\nrepo = %q\ncommand = \"true\"\nstart = \"sometimes\"\n", real))
	if _, errs, code := e.run(nil, "ls", "--repo", e.repo); code == 0 || !strings.Contains(errs, "start is manual, next or auto") {
		t.Fatalf("bad start: exit %d, %q", code, errs)
	}
	e.config(fmt.Sprintf("[automations.x]\nrepo = %q\ncommand = \"true\"\nagent = \"nosuch\"\n", real))
	if _, errs, code := e.run(nil, "ls", "--repo", e.repo); code == 0 || !strings.Contains(errs, "nosuch") {
		t.Fatalf("bad agent: exit %d, %q", code, errs)
	}
	e.config(fmt.Sprintf("[automations.x]\nrepo = %q\ncommand = \"true\"\n[repos.%q]\nautomations = {}\n", real, real))
	if _, errs, code := e.run(nil, "add", "--repo", e.repo, "y"); code == 0 || !strings.Contains(errs, "machine-level") {
		t.Fatalf("a [repos] table accepted automations: exit %d, %q", code, errs)
	}
}

// A task stored before Source existed (a JSON blob without the key) loads
// fine: no source line, and the automation dedupe does not match it.
func TestATaskStoredWithoutSourceStillLoads(t *testing.T) {
	e := newEnv(t)
	id := e.add("plain task")
	db, err := sql.Open("sqlite", e.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE tasks SET data = json_remove(data, '$.source') WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if out := e.ok(nil, "show", id); strings.Contains(out, "source:") {
		t.Fatalf("show prints a source for an old row: %q", out)
	}
	var v struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "show", id, "--json")), &v); err != nil {
		t.Fatal(err)
	}
	if v.Source != "" {
		t.Fatalf("source %q, want empty for an old row", v.Source)
	}
	e.feed("feed", fakeFeed)
	e.config(e.automationConfig("factory", "command = \"feed\"\nprompt = \"P\"\n"))
	e.ok(nil, "tick")
	if got := len(e.list()); got != 3 { // the old row plus the feed's two items
		t.Fatalf("got %d tasks, want 3", got)
	}
}

// shellQuote quotes s as one POSIX shell single-quoted word, so a feed script
// can print any line verbatim (TABs included).
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// feedIDTable is the parseFeed table over id values: a feed line is
// "<id>\t<title>". A line whose id is empty or contains '/' or TAB is malformed
// and yields no item, so no two automations can ever build the same Source.
var feedIDTable = []struct {
	id string
	ok bool // accepted as an item
}{
	{"1", true},
	{"b/1", false},  // the F2 collider: automation a + "b/1" == automation "a/b" + "1"
	{"", false},     // empty id
	{"a b", true},   // a space is not a separator
	{"a\tb", false}, // a TAB in the id: the line would carry two TABs
	{"héllo", true}, // unicode is fine
}

// The feed rules, through the CLI: two differently-named automations run the
// same feed; only the accepted ids become tasks, each under its own
// "automation:<name>/<id>", every Source has exactly one '/', and docket
// automations counts each automation's tasks exactly.
func TestFeedIdsCannotMakeSourcesCollide(t *testing.T) {
	e := newEnv(t)
	var b strings.Builder
	b.WriteString("#!/bin/sh\nprintf '%s\\n'")
	want := map[string]bool{} // source -> must exist
	accepted := 0
	for _, row := range feedIDTable {
		fmt.Fprintf(&b, " %s", shellQuote(row.id+"\tTitle of "+row.id))
		if row.ok {
			accepted++
			want["automation:a/"+row.id] = true
			want["automation:a-b/"+row.id] = true
		}
	}
	b.WriteString("\n")
	e.feed("feed", b.String())
	real, _ := filepath.EvalSymlinks(e.repo)
	e.config(fmt.Sprintf("[automations.%q]\nrepo = %q\ncommand = \"feed\"\nprompt = \"P {id}\"\n"+
		"[automations.%q]\nrepo = %q\ncommand = \"feed\"\nprompt = \"P {id}\"\n", "a", real, "a-b", real))

	e.ok(nil, "tick")
	tasks := e.list()
	if len(tasks) != len(want) {
		t.Fatalf("got %d tasks, want %d (%d accepted ids x 2 automations): %+v", len(tasks), len(want), accepted, tasks)
	}
	seen := map[string]bool{}
	for _, tk := range tasks {
		if !want[tk.Source] {
			t.Errorf("unexpected task source %q (title %q)", tk.Source, tk.Title)
		}
		if seen[tk.Source] {
			t.Errorf("two tasks share source %q", tk.Source)
		}
		seen[tk.Source] = true
		if n := strings.Count(tk.Source, "/"); n != 1 {
			t.Errorf("source %q has %d '/', want exactly 1", tk.Source, n)
		}
	}
	var views []struct {
		Name  string `json:"name"`
		Tasks int    `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "automations", "--json")), &views); err != nil {
		t.Fatal(err)
	}
	byName := map[string]int{}
	for _, v := range views {
		byName[v.Name] = v.Tasks
	}
	if byName["a"] != accepted || byName["a-b"] != accepted {
		t.Fatalf("task counts: %v, want a=%d a-b=%d", byName, accepted, accepted)
	}
	e.ok(nil, "tick") // dedupe still holds: nothing added twice
	if got := len(e.list()); got != len(want) {
		t.Fatalf("after a second tick: %d tasks, want %d", got, len(want))
	}
}

// An automation's name must match ^[a-z0-9][a-z0-9_-]*$ (the same rule the Open
// Factory Spec gives path-derived identities): with no '/' in a name, the
// prefix "automation:<name>/" matches exactly one automation's tasks. Anything
// else is rejected at config load.
func TestAutomationNamesAreValidated(t *testing.T) {
	e := newEnv(t)
	real, _ := filepath.EvalSymlinks(e.repo)
	for _, name := range []string{"a", "a1", "a-b", "a_b", "9lives", "factory"} {
		e.config(fmt.Sprintf("[automations.%q]\nrepo = %q\ncommand = \"true\"\n", name, real))
		if _, errs, code := e.run(nil, "ls", "--repo", e.repo); code != 0 {
			t.Errorf("valid name %q rejected: exit %d, %q", name, code, errs)
		}
	}
	for _, name := range []string{"a/b", "A", "a.b", "-a", "_a", "a b", "é"} {
		e.config(fmt.Sprintf("[automations.%q]\nrepo = %q\ncommand = \"true\"\n", name, real))
		_, errs, code := e.run(nil, "ls", "--repo", e.repo)
		if code == 0 {
			t.Errorf("invalid name %q accepted", name)
		} else if !strings.Contains(errs, "name must match ^[a-z0-9][a-z0-9_-]*$") {
			t.Errorf("invalid name %q: unclear error: exit %d, %q", name, code, errs)
		}
	}
}

// The F2 config itself fails closed at load: an automation named "a/b" is
// rejected, so the Source "automation:a/b/1" can never be built by two
// different automations (a feeding "b/1" and a/b feeding "1").
func TestSlashInAutomationNameIsRejected(t *testing.T) {
	e := newEnv(t)
	e.feed("feedA", "#!/bin/sh\nprintf 'b/1\\tItem from a\\n'")
	e.feed("feedB", "#!/bin/sh\nprintf '1\\tItem from a/b\\n'")
	real, _ := filepath.EvalSymlinks(e.repo)
	e.config(fmt.Sprintf("[automations.%q]\nrepo = %q\ncommand = \"feedA\"\n"+
		"[automations.%q]\nrepo = %q\ncommand = \"feedB\"\n", "a", real, "a/b", real))
	_, errs, code := e.run(nil, "tick")
	if code == 0 {
		t.Fatalf("config with automation name %q ticked fine; want a load error", "a/b")
	}
	if !strings.Contains(errs, `automations."a/b"`) || !strings.Contains(errs, "name must match") {
		t.Fatalf("unclear error: exit %d, %q", code, errs)
	}
}

// Two automations whose Sources look overlapping — "a" with id "b-1" and
// "a-b" with id "1" give "automation:a/b-1" vs "automation:a-b/1" — create
// separate tasks and are counted separately; the colliding-looking id "b/1"
// is a malformed feed line and creates nothing.
func TestOverlappingLookingAutomationsGetSeparateTasksAndCounts(t *testing.T) {
	e := newEnv(t)
	e.feed("feedA", "#!/bin/sh\nprintf 'b/1\\tColliding-looking\\nb-1\\tReal item of a\\n'")
	e.feed("feedB", "#!/bin/sh\nprintf '1\\tItem of a-b\\n'")
	real, _ := filepath.EvalSymlinks(e.repo)
	e.config(fmt.Sprintf("[automations.%q]\nrepo = %q\ncommand = \"feedA\"\nprompt = \"P {id}\"\n"+
		"[automations.%q]\nrepo = %q\ncommand = \"feedB\"\nprompt = \"P {id}\"\n", "a", real, "a-b", real))

	e.ok(nil, "tick")
	tasks := e.list()
	want := map[string]bool{"automation:a/b-1": true, "automation:a-b/1": true}
	if len(tasks) != len(want) {
		t.Fatalf("got %d tasks, want %d: %+v", len(tasks), len(want), tasks)
	}
	for _, tk := range tasks {
		if !want[tk.Source] {
			t.Errorf("unexpected task source %q (title %q)", tk.Source, tk.Title)
		}
	}
	var views []struct {
		Name  string `json:"name"`
		Tasks int    `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(e.ok(nil, "automations", "--json")), &views); err != nil {
		t.Fatal(err)
	}
	byName := map[string]int{}
	for _, v := range views {
		byName[v.Name] = v.Tasks
	}
	if byName["a"] != 1 || byName["a-b"] != 1 {
		t.Fatalf("task counts: %v, want a=1 a-b=1", byName)
	}
	e.ok(nil, "tick")
	if got := len(e.list()); got != len(want) {
		t.Fatalf("after a second tick: %d tasks, want %d", got, len(want))
	}
}
