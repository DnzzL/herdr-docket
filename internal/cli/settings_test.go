package cli_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type setting struct{ Key, Value, Source string }

func (e *env) settings(args ...string) map[string]setting {
	e.t.Helper()
	var out struct{ Settings []setting }
	if err := json.Unmarshal([]byte(e.ok(nil, append([]string{"settings", "--json"}, args...)...)), &out); err != nil {
		e.t.Fatal(err)
	}
	m := map[string]setting{}
	for _, s := range out.Settings {
		m[s.Key] = s
	}
	return m
}

func TestSettingsLayerInOrder(t *testing.T) {
	e := newEnv(t)
	e.config(fmt.Sprintf("max_running = 3\n[repos.%q]\nreview.rounds = 2\n", e.repo))
	repo := []string{"--repo", e.repo}

	s := e.settings(repo...)
	if s["max_running"] != (setting{"max_running", "3", "file"}) || s["review.rounds"] != (setting{"review.rounds", "2", "file (repo)"}) ||
		s["merge"] != (setting{"merge", "ask", "default"}) {
		t.Fatalf("before: %+v %+v %+v", s["max_running"], s["review.rounds"], s["merge"])
	}

	e.ok(nil, "settings", "set", "max_running", "5", "--everywhere")
	e.ok(nil, "settings", "set", "review.rounds", "4", "--everywhere") // the repo's file still wins
	e.ok(nil, append([]string{"settings", "set", "review.must_fix", "blocker"}, repo...)...)
	s = e.settings(repo...)
	for key, want := range map[string]setting{
		"max_running":     {"max_running", "5", "everywhere"},
		"review.rounds":   {"review.rounds", "2", "file (repo)"},
		"review.must_fix": {"review.must_fix", "blocker", "repo"},
	} {
		if s[key] != want {
			t.Errorf("%s: %+v, want %+v", key, s[key], want)
		}
	}
	if g := e.settings("--everywhere"); g["review.rounds"] != (setting{"review.rounds", "4", "everywhere"}) {
		t.Errorf("everywhere view: %+v", g["review.rounds"])
	}

	e.ok(nil, append([]string{"settings", "unset", "review.must_fix"}, repo...)...)
	if s := e.settings(repo...); s["review.must_fix"] != (setting{"review.must_fix", "blocker,major", "default"}) {
		t.Errorf("after unset: %+v", s["review.must_fix"])
	}
}

func TestSettingsShapeNewTasks(t *testing.T) {
	e := newEnv(t)
	repo := []string{"--repo", e.repo}
	e.ok(nil, append([]string{"settings", "set", "review.on", "off"}, repo...)...)
	e.ok(nil, append([]string{"settings", "set", "max_running", "1"}, repo...)...)
	e.ok(nil, append([]string{"settings", "set", "worker.model", "haiku"}, repo...)...)
	a := e.add("a", "--start", "auto")
	b := e.add("b", "--start", "auto")
	e.wantState(b, "queued")
	e.ok(worker(a), "ready", "--proof", e.proof())
	e.wantState(a, "ready") // review off: no reviewer
	if !strings.Contains(e.hcLog(), "claude --model haiku --effort medium You work on docket task FP-1") {
		t.Errorf("worker model not used:\n%s", e.hcLog())
	}
}

func TestBadSettingsAreRefusedAndNotStored(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{
		{"settings", "set", "merge", "checks", "--everywhere"}, // needs pr
		{"settings", "set", "max_running", "zero", "--everywhere"},
		{"settings", "set", "review.must_fix", "critical", "--everywhere"},
		{"settings", "set", "worker.agent", "nope", "--everywhere"},
		{"settings", "set", "color", "blue", "--everywhere"},
	} {
		if _, _, code := e.run(nil, args...); code == 0 {
			t.Errorf("%v: accepted", args)
		}
	}
	for k, s := range e.settings("--everywhere") {
		if s.Source != "default" {
			t.Errorf("%s stored anyway: %+v", k, s)
		}
	}
}
