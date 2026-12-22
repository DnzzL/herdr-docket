package gate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/config"
)

// gitIn runs a git command in dir and returns its trimmed stdout.
func gitIn(t *testing.T, dir string, args ...string) string {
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

// setupRepo creates a repo on main with one commit, plus a linked worktree
// on a task branch, like a started task has. It returns the repo, the
// worktree, and the commit both start at.
func setupRepo(t *testing.T) (repo, wt, head string) {
	t.Helper()
	repo = t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "config", "user.name", "test")
	gitIn(t, repo, "config", "user.email", "test@test")
	// Exclude .docket/ like act.excludeDocketDir does, so proof files do not
	// show up as uncommitted changes. info/exclude applies to every worktree.
	excludeDir := filepath.Join(repo, ".git", "info")
	if err := os.MkdirAll(excludeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(excludeDir, "exclude"), []byte(".docket/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "initial")
	head = gitIn(t, repo, "rev-parse", "HEAD")
	wt = filepath.Join(t.TempDir(), "wt")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "task", wt)
	return repo, wt, head
}

// target builds the Check target for a task worktree merging into main.
func target(wt, proof, head string) Target {
	return Target{Worktree: wt, Proof: proof, Head: head, Base: "main"}
}

// writeProof writes a proof file in the worktree referencing head.
func writeProof(t *testing.T, wt, head string, extra string) string {
	t.Helper()
	p := filepath.Join(wt, ".docket", "proof.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "## What you should now know\n\nNothing new.\n\nTested at " + head + "\n" + extra
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// commitFile writes body to file in dir and commits it; it returns the new
// HEAD sha.
func commitFile(t *testing.T, dir, file, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", file)
	gitIn(t, dir, "commit", "-q", "-m", file)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func allOn() config.Config {
	c := config.Default()
	c.Gate = config.Gate{On: true, CleanTree: true, HeadTested: true, ProofSynced: true, RefsExist: true, NoSecrets: true, NoAmend: true}
	return c
}

// failuresNamed returns the check names in res.
func failuresNamed(res Result) map[string]bool {
	named := map[string]bool{}
	for _, f := range res.Failures {
		named[f.Check] = true
	}
	return named
}

func TestCheck_CleanTree(t *testing.T) {
	_, wt, head := setupRepo(t)
	proof := writeProof(t, wt, head, "")
	cfg := allOn()

	// Clean worktree: passes.
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if !res.OK() {
		t.Errorf("clean worktree: expected OK, got %v", res.Error())
	}

	// Dirty worktree: fails with gate.clean_tree.
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = Check(context.Background(), cfg, target(wt, proof, head))
	if !failuresNamed(res)["gate.clean_tree"] {
		t.Errorf("dirty worktree: expected gate.clean_tree failure, got %v", res.Error())
	}
}

func TestCheck_HeadTested(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()

	// Proof references HEAD: passes.
	proof := writeProof(t, wt, head, "")
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if failuresNamed(res)["gate.head_tested"] {
		t.Errorf("proof references HEAD: unexpected head_tested failure: %v", res.Error())
	}

	// Proof references a different sha: fails.
	proof2 := writeProof(t, wt, "deadbeefdeadbeef", "")
	res = Check(context.Background(), cfg, target(wt, proof2, head))
	if !failuresNamed(res)["gate.head_tested"] {
		t.Errorf("stale proof: expected gate.head_tested failure, got %v", res.Error())
	}
}

func TestCheck_ProofSynced(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()

	// Proof references HEAD: passes.
	proof := writeProof(t, wt, head, "")
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if failuresNamed(res)["gate.proof_synced"] {
		t.Errorf("fresh proof: unexpected proof_synced failure: %v", res.Error())
	}

	// Proof references an earlier commit: fails, whatever its mtime.
	proof2 := writeProof(t, wt, "deadbeefdeadbeef", "")
	res = Check(context.Background(), cfg, target(wt, proof2, head))
	if !failuresNamed(res)["gate.proof_synced"] {
		t.Errorf("stale proof content: expected gate.proof_synced failure, got %v", res.Error())
	}

	// A shape.md that does not reference HEAD fails too.
	proof3 := writeProof(t, wt, head, "")
	shape := filepath.Join(filepath.Dir(proof3), "shape.md")
	if err := os.WriteFile(shape, []byte("# Shape\n\nNo commit named here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = Check(context.Background(), cfg, target(wt, proof3, head))
	if !failuresNamed(res)["gate.proof_synced"] {
		t.Errorf("stale shape.md: expected gate.proof_synced failure, got %v", res.Error())
	}

	// A shape.md that references HEAD passes.
	if err := os.WriteFile(shape, []byte("# Shape\n\nTested at "+head+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = Check(context.Background(), cfg, target(wt, proof3, head))
	if failuresNamed(res)["gate.proof_synced"] {
		t.Errorf("synced shape.md: unexpected proof_synced failure: %v", res.Error())
	}
}

func TestCheck_RefsExist(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()

	// Proof references an existing file: passes.
	proof := writeProof(t, wt, head, "See main.go for details.\n")
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if failuresNamed(res)["gate.refs_exist"] {
		t.Errorf("existing ref: unexpected refs_exist failure: %v", res.Error())
	}

	// A bare name that lives in a subdirectory: passes.
	sub := filepath.Join(wt, "cmd", "tool")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "helper.go"), []byte("package tool\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proof = writeProof(t, wt, head, "See helper.go for details.\n")
	res = Check(context.Background(), cfg, target(wt, proof, head))
	if failuresNamed(res)["gate.refs_exist"] {
		t.Errorf("bare name in subdirectory: unexpected refs_exist failure: %v", res.Error())
	}

	// Proof references a missing file: fails.
	proof2 := writeProof(t, wt, head, "See missing-file.go for details.\n")
	res = Check(context.Background(), cfg, target(wt, proof2, head))
	if !failuresNamed(res)["gate.refs_exist"] {
		t.Errorf("missing ref: expected gate.refs_exist failure, got %v", res.Error())
	}

	// A file named inside a fenced code block is not a reference.
	proof3 := writeProof(t, wt, head, "```sh\necho \"package main\" > ghost.go\n```\n")
	res = Check(context.Background(), cfg, target(wt, proof3, head))
	if failuresNamed(res)["gate.refs_exist"] {
		t.Errorf("code block: unexpected refs_exist failure: %v", res.Error())
	}

	// An absolute path outside the worktree is skipped.
	proof4 := writeProof(t, wt, head, "See /nonexistent-dir-xyz/ghost.go for details.\n")
	res = Check(context.Background(), cfg, target(wt, proof4, head))
	if failuresNamed(res)["gate.refs_exist"] {
		t.Errorf("absolute path outside: unexpected refs_exist failure: %v", res.Error())
	}

	// An absolute path inside the worktree that misses: fails.
	proof5 := writeProof(t, wt, head, "See "+filepath.Join(wt, "ghost.go")+" for details.\n")
	res = Check(context.Background(), cfg, target(wt, proof5, head))
	if !failuresNamed(res)["gate.refs_exist"] {
		t.Errorf("absolute path inside: expected gate.refs_exist failure, got %v", res.Error())
	}
}

func TestCheck_NoSecrets(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, wt, head, "")

	// Clean branch: passes.
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if failuresNamed(res)["gate.no_secrets"] {
		t.Errorf("clean branch: unexpected no_secrets failure: %v", res.Error())
	}

	// A secret committed on the task branch: fails. The fixture is built by
	// concatenation so this test file itself matches no pattern.
	secret := "api_key = " + "\"sk-" + strings.Repeat("a", 24) + "\"\n"
	newHead := commitFile(t, wt, "secret.go", secret)
	proof = writeProof(t, wt, newHead, "")
	res = Check(context.Background(), cfg, target(wt, proof, newHead))
	if !failuresNamed(res)["gate.no_secrets"] {
		t.Errorf("committed secret: expected gate.no_secrets failure, got %v", res.Error())
	}
}

func TestCheck_NoSecrets_NoBase(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, wt, head, "")

	// No base recorded: fail closed rather than guess the repo's current
	// branch, which can be the task branch itself or "HEAD" on a detached
	// checkout — both silently void the committed-diff scan.
	tg := target(wt, proof, head)
	tg.Base = ""
	res := Check(context.Background(), cfg, tg)
	if !failuresNamed(res)["gate.no_secrets"] {
		t.Errorf("no base: expected gate.no_secrets failure, got %v", res.Error())
	}
}

func TestCheck_NoSecrets_BaseIsOwnBranch(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, wt, head, "")

	// A base that is the task's own branch, or "HEAD" from a detached
	// checkout: merge-base..HEAD would be empty, so the check fails closed.
	for _, base := range []string{"task", "HEAD"} {
		tg := target(wt, proof, head)
		tg.Base = base
		res := Check(context.Background(), cfg, tg)
		if !failuresNamed(res)["gate.no_secrets"] {
			t.Errorf("base %q: expected gate.no_secrets failure, got %v", base, res.Error())
		}
	}
}

func TestCheck_NoSecrets_UnresolvableBase(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, wt, head, "")

	// A base that does not exist: merge-base errors, and the check fails
	// closed instead of skipping the branch scan.
	tg := target(wt, proof, head)
	tg.Base = "no-such-branch"
	res := Check(context.Background(), cfg, tg)
	if !failuresNamed(res)["gate.no_secrets"] {
		t.Errorf("unresolvable base: expected gate.no_secrets failure, got %v", res.Error())
	}
}

// fakeGit puts a git shim first in PATH that fails one subcommand and
// delegates the rest, to prove the gate fails closed on git errors.
func fakeGit(t *testing.T, failSub string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = \"" + failSub + "\" ]; then\n" +
		"  echo \"fatal: fake " + failSub + " failure\" >&2\n  exit 128\nfi\nexec \"" + real + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCheck_NoSecrets_GitErrorsFailClosed(t *testing.T) {
	for _, sub := range []string{"merge-base", "diff", "status"} {
		t.Run(sub, func(t *testing.T) {
			_, wt, head := setupRepo(t)
			cfg := allOn()
			proof := writeProof(t, wt, head, "")
			fakeGit(t, sub)

			res := Check(context.Background(), cfg, target(wt, proof, head))
			if !failuresNamed(res)["gate.no_secrets"] {
				t.Errorf("git %s errors: expected gate.no_secrets failure, got %v", sub, res.Error())
			}
		})
	}
}

func TestCheck_NoSecrets_DirtyDiff(t *testing.T) {
	_, wt, head := setupRepo(t)
	cfg := allOn()
	proof := writeProof(t, wt, head, "")

	// Uncommitted change containing a secret-shaped string.
	secret := "password = " + "\"" + strings.Repeat("s", 20) + "\"\n"
	if err := os.WriteFile(filepath.Join(wt, "leak.go"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}

	res := Check(context.Background(), cfg, target(wt, proof, head))
	// clean_tree will also fire; we only care that no_secrets fires too.
	if !failuresNamed(res)["gate.no_secrets"] {
		t.Errorf("dirty diff with secret: expected gate.no_secrets failure, got %v", res.Error())
	}
}

func TestCheck_DisabledGate(t *testing.T) {
	_, wt, head := setupRepo(t)
	proof := writeProof(t, wt, head, "")
	cfg := allOn()
	cfg.Gate.On = false

	// Dirty worktree but gate is off: passes.
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if !res.OK() {
		t.Errorf("gate off: expected OK, got %v", res.Error())
	}
}

func TestCheck_IndividualToggle(t *testing.T) {
	_, wt, head := setupRepo(t)
	proof := writeProof(t, wt, head, "")
	cfg := allOn()
	cfg.Gate.CleanTree = false

	// Dirty worktree but clean_tree is off: passes.
	if err := os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), cfg, target(wt, proof, head))
	if failuresNamed(res)["gate.clean_tree"] {
		t.Errorf("clean_tree off: unexpected clean_tree failure: %v", res.Error())
	}
}

func TestCheckNoAmend(t *testing.T) {
	_, wt, head := setupRepo(t)

	// Same head: passes.
	if f := CheckNoAmend(context.Background(), wt, head); f != nil {
		t.Errorf("same head: expected nil, got %v", f)
	}

	// Empty ready head: passes (nothing to compare).
	if f := CheckNoAmend(context.Background(), wt, ""); f != nil {
		t.Errorf("empty ready head: expected nil, got %v", f)
	}

	// Different head: fails.
	commitFile(t, wt, "new.go", "package main\n")

	f := CheckNoAmend(context.Background(), wt, head)
	if f == nil {
		t.Error("amended head: expected failure, got nil")
	}
	if f != nil && f.Check != "gate.no_amend" {
		t.Errorf("amended head: expected gate.no_amend, got %s", f.Check)
	}
}

func TestCheck_EmptyWorktree(t *testing.T) {
	// No worktree (worked in place): every check skips.
	cfg := allOn()
	dir := t.TempDir()
	proof := filepath.Join(dir, "proof.md")
	if err := os.WriteFile(proof, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), cfg, Target{Proof: proof})
	if !res.OK() {
		t.Errorf("empty worktree: expected OK, got %v", res.Error())
	}
}
