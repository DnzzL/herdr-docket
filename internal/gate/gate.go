// Package gate runs the pre-ready freshness checks: before a task enters
// review, its worktree is clean, its proof matches the current HEAD, and
// nothing was amended after ready. It decides nothing about state; the
// caller blocks the transition when a check fails.
package gate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/DnzzL/herdr-docket/internal/config"
)

// Failure is one check that did not pass, naming the check and why.
type Failure struct {
	Check  string // the setting key, e.g. "gate.clean_tree"
	Reason string // what the person must fix
}

func (f Failure) Error() string {
	return fmt.Sprintf("%s: %s", f.Check, f.Reason)
}

// Result is the outcome of running every enabled check.
type Result struct {
	Failures []Failure
}

// OK reports whether every enabled check passed.
func (r Result) OK() bool { return len(r.Failures) == 0 }

// Error joins every failure into one message, one per line.
func (r Result) Error() string {
	lines := make([]string, len(r.Failures))
	for i, f := range r.Failures {
		lines[i] = f.Error()
	}
	return strings.Join(lines, "\n")
}

// secretPatterns are the shapes that must never appear in a diff.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(api[_-]?key|secret|password|token)\s*[:=]\s*['"][^'"]{8,}['"]`),
	regexp.MustCompile(`(?i)-----BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)bearer\s+[a-z0-9._-]{16,}`),
	regexp.MustCompile(`(?i)gh[pousr]_[a-z0-9]{20,}`),
	regexp.MustCompile(`(?i)sk-[a-z0-9]{20,}`),
	regexp.MustCompile(`(?i)xox[baprs]-[a-z0-9-]{10,}`),
}

// git runs a git command in dir and returns its trimmed stdout.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Check runs every enabled pre-ready check against the task's worktree and
// proof. It returns every failure found; an empty Result means ready may
// proceed. The caller decides what to do with the failures.
//
// Git-dependent checks (clean_tree, head_tested, proof_synced, no_secrets)
// are skipped when the worktree is not inside a git repo: a task that works
// in place outside git has no HEAD to compare against.
func Check(ctx context.Context, cfg config.Config, worktree, proofPath, head string) Result {
	var r Result
	g := cfg.Gate
	if !g.On {
		return r
	}

	inGit := worktree != "" && isGit(ctx, worktree)

	if g.CleanTree && inGit {
		if f := checkCleanTree(ctx, worktree); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.HeadTested && inGit && head != "" {
		if f := checkHeadTested(proofPath, head); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.ProofSynced && inGit && head != "" {
		if f := checkProofSynced(ctx, worktree, proofPath, head); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.RefsExist {
		if f := checkRefsExist(worktree, proofPath); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.NoSecrets && inGit {
		if f := checkNoSecrets(ctx, worktree); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	return r
}

// isGit reports whether dir is inside a git repo.
func isGit(ctx context.Context, dir string) bool {
	_, err := git(ctx, dir, "rev-parse", "--git-dir")
	return err == nil
}

// CheckNoAmend compares the head recorded at ready with the worktree's
// current head. It runs at accept time, not at ready time. Outside a git
// repo there is no HEAD to compare; the check is skipped.
func CheckNoAmend(ctx context.Context, worktree, readyHead string) *Failure {
	if readyHead == "" || worktree == "" || !isGit(ctx, worktree) {
		return nil
	}
	now, err := git(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return &Failure{Check: "gate.no_amend", Reason: fmt.Sprintf("cannot read HEAD: %v", err)}
	}
	if now != readyHead {
		return &Failure{
			Check:  "gate.no_amend",
			Reason: fmt.Sprintf("HEAD moved from %s to %s after ready; say ready again", short(readyHead), short(now)),
		}
	}
	return nil
}

// checkCleanTree fails when the worktree has uncommitted changes.
func checkCleanTree(ctx context.Context, worktree string) *Failure {
	if worktree == "" {
		return nil // worked in place or never started; nothing to check
	}
	st, err := git(ctx, worktree, "status", "--porcelain")
	if err != nil {
		return &Failure{Check: "gate.clean_tree", Reason: fmt.Sprintf("cannot read git status: %v", err)}
	}
	if st != "" {
		lines := strings.Split(st, "\n")
		return &Failure{
			Check:  "gate.clean_tree",
			Reason: fmt.Sprintf("worktree has %d uncommitted change(s); commit or discard them before ready", len(lines)),
		}
	}
	return nil
}

// checkHeadTested fails when the proof does not reference the current HEAD
// commit, meaning the final state was never tested.
func checkHeadTested(proofPath, head string) *Failure {
	data, err := os.ReadFile(proofPath)
	if err != nil {
		return &Failure{Check: "gate.head_tested", Reason: fmt.Sprintf("cannot read proof: %v", err)}
	}
	if !strings.Contains(string(data), head) && !strings.Contains(string(data), short(head)) {
		return &Failure{
			Check:  "gate.head_tested",
			Reason: fmt.Sprintf("proof does not reference HEAD %s; the final commit was not tested", short(head)),
		}
	}
	return nil
}

// checkProofSynced fails when proof.md or shape.md was last modified before
// the HEAD commit, meaning they describe an earlier state.
func checkProofSynced(ctx context.Context, worktree, proofPath, head string) *Failure {
	commitTime, err := git(ctx, worktree, "log", "-1", "--format=%ct", head)
	if err != nil {
		return &Failure{Check: "gate.proof_synced", Reason: fmt.Sprintf("cannot read HEAD commit time: %v", err)}
	}
	var ct int64
	if _, err := fmt.Sscanf(commitTime, "%d", &ct); err != nil {
		return &Failure{Check: "gate.proof_synced", Reason: fmt.Sprintf("cannot parse commit time %q", commitTime)}
	}
	for _, p := range []string{proofPath, filepath.Join(filepath.Dir(proofPath), "shape.md")} {
		fi, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue // shape.md is optional
			}
			return &Failure{Check: "gate.proof_synced", Reason: fmt.Sprintf("cannot stat %s: %v", p, err)}
		}
		if fi.ModTime().Unix() < ct {
			return &Failure{
				Check:  "gate.proof_synced",
				Reason: fmt.Sprintf("%s was last modified before HEAD %s; update it to match", filepath.Base(p), short(head)),
			}
		}
	}
	return nil
}

// checkRefsExist fails when a file path referenced by the proof does not
// exist in the worktree.
func checkRefsExist(worktree, proofPath string) *Failure {
	data, err := os.ReadFile(proofPath)
	if err != nil {
		return &Failure{Check: "gate.refs_exist", Reason: fmt.Sprintf("cannot read proof: %v", err)}
	}
	// Match paths that look like repo files: word characters, dots, slashes,
	// dashes, underscores. Skip URLs and bare words.
	refRe := regexp.MustCompile(`[a-zA-Z0-9_./-]+\.(?:go|md|ts|tsx|js|jsx|py|rb|rs|toml|yaml|yml|json|sh|sql|html|css)`)
	seen := map[string]bool{}
	for _, m := range refRe.FindAllString(string(data), -1) {
		if seen[m] || strings.Contains(m, "://") {
			continue
		}
		seen[m] = true
		// Resolve relative to the worktree; skip absolute paths outside it.
		p := m
		if !filepath.IsAbs(p) {
			p = filepath.Join(worktree, p)
		}
		if _, err := os.Stat(p); err != nil {
			return &Failure{
				Check:  "gate.refs_exist",
				Reason: fmt.Sprintf("proof references %s but it does not exist in the worktree", m),
			}
		}
	}
	return nil
}

// checkNoSecrets fails when the uncommitted diff or any untracked file
// contains something that looks like a secret.
func checkNoSecrets(ctx context.Context, worktree string) *Failure {
	if worktree == "" {
		return nil
	}
	// Tracked changes: the diff between the working tree and HEAD.
	diff, err := git(ctx, worktree, "diff", "HEAD")
	if err != nil {
		diff = ""
	}
	// Untracked files: git diff does not show them; read each one.
	status, err := git(ctx, worktree, "status", "--porcelain")
	if err != nil {
		return nil
	}
	var untracked strings.Builder
	for _, line := range strings.Split(status, "\n") {
		if !strings.HasPrefix(line, "?? ") {
			continue
		}
		p := strings.TrimPrefix(line, "?? ")
		full := filepath.Join(worktree, p)
		if fi, err := os.Stat(full); err == nil && !fi.IsDir() {
			if data, err := os.ReadFile(full); err == nil {
				untracked.Write(data)
				untracked.WriteString("\n")
			}
		}
	}
	content := diff + "\n" + untracked.String()
	for _, re := range secretPatterns {
		if m := re.FindString(content); m != "" {
			return &Failure{
				Check:  "gate.no_secrets",
				Reason: fmt.Sprintf("uncommitted changes contain a possible secret: %q", truncate(m, 40)),
			}
		}
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
