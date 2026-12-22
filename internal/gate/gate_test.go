package gate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DnzzL/herdr-docket/internal/config"
)

// setupRepo creates a git repo in a temp dir with one commit and returns
// the repo path and the HEAD sha.
func setupRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "LC_ALL=C",
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.name", "test")
	run("config", "user.email", "test@test")
	// Exclude .docket/ like act.excludeDocketDir does, so proof files do not
	// show up as uncommitted changes.
	excludeDir := filepath.Join(dir, ".git", "info")
	if err := os.MkdirAll(excludeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(excludeDir, "exclude"), []byte(".docket/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "initial")
	head := run("rev-parse", "HEAD")
	return dir, head
}

// writeProof writes a proof file in dir referencing head.
func writeProof(t *testing.T, dir, head string, extra string) string {
	t.Helper()
	p := filepath.Join(dir, ".docket", "proof.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "## What you should now know\n\nNothing new.\n\nTested at " + head + "\n" + extra
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ensure the proof is newer than the HEAD commit.
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	return p
}

func allOn() config.Config {
	c := config.Default()
	c.Gate = config.Gate{On: true, CleanTree: true, HeadTested: true, ProofSynced: true, RefsExist: true, NoSecrets: true, NoAmend: true}
	return c
}

func TestCheck_CleanTree(t *testing.T) {
	dir, head := setupRepo(t)
	proof := writeProof(t, dir, head, "")
	cfg := allOn()

	// Clean worktree: passes.
	res := Check(context.Background(), cfg, dir, proof, head)
	if !res.OK() {
		t.Errorf("clean worktree: expected OK, got %v", res.Error())
	}

	// Dirty worktree: fails with gate.clean_tree.
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = Check(context.Background(), cfg, dir, proof, head)
	if res.OK() {
		t.Error("dirty worktree: expected failure, got OK")
	}
	found := false
	for _, f := range res.Failures {
		if f.Check == "gate.clean_tree" {
			found = true
		}
	}
	if !found {
		t.Errorf("dirty worktree: expected gate.clean_tree failure, got %v", res.Error())
	}
}

func TestCheck_HeadTested(t *testing.T) {
	dir, head := setupRepo(t)
	cfg := allOn()

	// Proof references HEAD: passes.
	proof := writeProof(t, dir, head, "")
	res := Check(context.Background(), cfg, dir, proof, head)
	for _, f := range res.Failures {
		if f.Check == "gate.head_tested" {
			t.Errorf("proof references HEAD: unexpected head_tested failure: %v", f)
		}
	}

	// Proof references a different sha: fails.
	proof2 := writeProof(t, dir, "deadbeefdeadbeef", "")
	res = Check(context.Background(), cfg, dir, proof2, head)
	found := false
	for _, f := range res.Failures {
		if f.Check == "gate.head_tested" {
			found = true
		}
	}
	if !found {
		t.Errorf("stale proof: expected gate.head_tested failure, got %v", res.Error())
	}
}

func TestCheck_ProofSynced(t *testing.T) {
	dir, head := setupRepo(t)
	cfg := allOn()

	// Proof newer than HEAD: passes.
	proof := writeProof(t, dir, head, "")
	res := Check(context.Background(), cfg, dir, proof, head)
	for _, f := range res.Failures {
		if f.Check == "gate.proof_synced" {
			t.Errorf("fresh proof: unexpected proof_synced failure: %v", f)
		}
	}

	// Proof older than HEAD: fails. Set mtime to the past.
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(proof, past, past); err != nil {
		t.Fatal(err)
	}
	res = Check(context.Background(), cfg, dir, proof, head)
	found := false
	for _, f := range res.Failures {
		if f.Check == "gate.proof_synced" {
			found = true
		}
	}
	if !found {
		t.Errorf("stale proof mtime: expected gate.proof_synced failure, got %v", res.Error())
	}
}

func TestCheck_RefsExist(t *testing.T) {
	dir, head := setupRepo(t)
	cfg := allOn()

	// Proof references an existing file: passes.
	proof := writeProof(t, dir, head, "See main.go for details.\n")
	res := Check(context.Background(), cfg, dir, proof, head)
	for _, f := range res.Failures {
		if f.Check == "gate.refs_exist" {
			t.Errorf("existing ref: unexpected refs_exist failure: %v", f)
		}
	}

	// Proof references a missing file: fails.
	proof2 := writeProof(t, dir, head, "See missing-file.go for details.\n")
	res = Check(context.Background(), cfg, dir, proof2, head)
	found := false
	for _, f := range res.Failures {
		if f.Check == "gate.refs_exist" {
			found = true
		}
	}
	if !found {
		t.Errorf("missing ref: expected gate.refs_exist failure, got %v", res.Error())
	}
}

func TestCheck_NoSecrets(t *testing.T) {
	dir, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, dir, head, "")

	// Clean diff: passes.
	res := Check(context.Background(), cfg, dir, proof, head)
	for _, f := range res.Failures {
		if f.Check == "gate.no_secrets" {
			t.Errorf("clean diff: unexpected no_secrets failure: %v", f)
		}
	}

	// Commit a file with a secret-shaped string, then check the diff.
	secret := "api_key = \"sk-abcdefghijklmnopqrstuvwxyz1234\"\n"
	if err := os.WriteFile(filepath.Join(dir, "secret.go"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", ".")
	cmd.Dir = dir
	cmd.Run()
	cmd = exec.Command("git", "commit", "-q", "-m", "add secret")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test")
	cmd.Run()
	newHead, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	newHeadStr := strings.TrimSpace(string(newHead))

	// The diff between the old HEAD and the new HEAD contains the secret.
	// But checkNoSecrets looks at `git diff HEAD` (uncommitted) which is now
	// clean. So this test verifies the check does NOT false-positive on a
	// clean worktree even when history has secrets — the check is about the
	// uncommitted diff at ready time.
	res = Check(context.Background(), cfg, dir, proof, newHeadStr)
	for _, f := range res.Failures {
		if f.Check == "gate.no_secrets" {
			t.Errorf("clean worktree after secret commit: unexpected no_secrets failure: %v", f)
		}
	}
}

func TestCheck_NoSecrets_DirtyDiff(t *testing.T) {
	dir, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, dir, head, "")

	// Uncommitted change containing a secret-shaped string.
	secret := "password = \"supersecretpassword123\"\n"
	if err := os.WriteFile(filepath.Join(dir, "leak.go"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}

	res := Check(context.Background(), cfg, dir, proof, head)
	// clean_tree will also fire; we only care that no_secrets fires too.
	found := false
	for _, f := range res.Failures {
		if f.Check == "gate.no_secrets" {
			found = true
		}
	}
	if !found {
		t.Errorf("dirty diff with secret: expected gate.no_secrets failure, got %v", res.Error())
	}
}

func TestCheck_DisabledGate(t *testing.T) {
	dir, head := setupRepo(t)
	proof := writeProof(t, dir, head, "")
	cfg := allOn()
	cfg.Gate.On = false

	// Dirty worktree but gate is off: passes.
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), cfg, dir, proof, head)
	if !res.OK() {
		t.Errorf("gate off: expected OK, got %v", res.Error())
	}
}

func TestCheck_IndividualToggle(t *testing.T) {
	dir, head := setupRepo(t)
	proof := writeProof(t, dir, head, "")
	cfg := allOn()
	cfg.Gate.CleanTree = false

	// Dirty worktree but clean_tree is off: passes.
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), cfg, dir, proof, head)
	for _, f := range res.Failures {
		if f.Check == "gate.clean_tree" {
			t.Errorf("clean_tree off: unexpected clean_tree failure: %v", f)
		}
	}
}

func TestCheckNoAmend(t *testing.T) {
	dir, head := setupRepo(t)

	// Same head: passes.
	if f := CheckNoAmend(context.Background(), dir, head); f != nil {
		t.Errorf("same head: expected nil, got %v", f)
	}

	// Empty ready head: passes (nothing to compare).
	if f := CheckNoAmend(context.Background(), dir, ""); f != nil {
		t.Errorf("empty ready head: expected nil, got %v", f)
	}

	// Different head: fails.
	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", ".")
	cmd.Dir = dir
	cmd.Run()
	cmd = exec.Command("git", "commit", "-q", "-m", "amend")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test")
	cmd.Run()

	f := CheckNoAmend(context.Background(), dir, head)
	if f == nil {
		t.Error("amended head: expected failure, got nil")
	}
	if f != nil && f.Check != "gate.no_amend" {
		t.Errorf("amended head: expected gate.no_amend, got %s", f.Check)
	}
}

func TestCheck_EmptyWorktree(t *testing.T) {
	// No worktree (worked in place): clean_tree and no_secrets skip.
	cfg := allOn()
	dir := t.TempDir()
	proof := filepath.Join(dir, "proof.md")
	if err := os.WriteFile(proof, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), cfg, "", proof, "")
	if !res.OK() {
		t.Errorf("empty worktree: expected OK, got %v", res.Error())
	}
}
