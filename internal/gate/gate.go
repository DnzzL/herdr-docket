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

// Target is what the checks run against: the task's worktree, proof, and
// the commits they compare.
type Target struct {
	Worktree string // the task's worktree; "" when the task works in place
	Proof    string // path to the proof file
	Head     string // the branch's current commit; "" outside git
	Base     string // the branch the work merges into; "" when unset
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

// Check runs every enabled pre-ready check against the target. It returns
// every failure found; an empty Result means ready may proceed. The caller
// decides what to do with the failures.
//
// Git-dependent checks (clean_tree, no_secrets) are skipped when the
// worktree is not inside a git repo: a task that works in place outside git
// has no HEAD to compare against. Inside a repo they fail closed: any git
// error fails the check, never skips it. The HEAD checks run whenever a head
// is known, which already implies git.
func Check(ctx context.Context, cfg config.Config, tg Target) Result {
	var r Result
	g := cfg.Gate
	if !g.On {
		return r
	}

	inGit := tg.Worktree != "" && isGit(ctx, tg.Worktree)

	if g.CleanTree && inGit {
		if f := checkCleanTree(ctx, tg.Worktree); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.HeadTested && tg.Head != "" {
		if f := checkHeadTested(tg.Proof, tg.Head); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.ProofSynced && tg.Head != "" {
		if f := checkProofSynced(tg); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.RefsExist && tg.Worktree != "" {
		if f := checkRefsExist(tg); f != nil {
			r.Failures = append(r.Failures, *f)
		}
	}
	if g.NoSecrets && inGit {
		if f := checkNoSecrets(ctx, tg); f != nil {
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

// checkProofSynced fails when proof.md or shape.md does not reference the
// current HEAD commit, meaning they describe an earlier state. Content, not
// mtime: a touched file with stale content still fails, and a file written
// just before the final commit passes when it names that commit. shape.md is
// optional; a missing file is skipped.
func checkProofSynced(tg Target) *Failure {
	for _, p := range []string{tg.Proof, filepath.Join(filepath.Dir(tg.Proof), "shape.md")} {
		data, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return &Failure{Check: "gate.proof_synced", Reason: fmt.Sprintf("cannot read %s: %v", filepath.Base(p), err)}
		}
		if !strings.Contains(string(data), tg.Head) && !strings.Contains(string(data), short(tg.Head)) {
			return &Failure{
				Check:  "gate.proof_synced",
				Reason: fmt.Sprintf("%s does not reference HEAD %s; update it to match", filepath.Base(p), short(tg.Head)),
			}
		}
	}
	return nil
}

// checkRefsExist fails when a file path referenced by the proof's prose does
// not exist in the worktree. Fenced code blocks are skipped: commands and
// test output name files that are not references. A bare file name passes
// when it exists anywhere in the worktree, not only at its root. An absolute
// path outside the worktree is skipped: it makes no claim about the worktree.
func checkRefsExist(tg Target) *Failure {
	data, err := os.ReadFile(tg.Proof)
	if err != nil {
		return &Failure{Check: "gate.refs_exist", Reason: fmt.Sprintf("cannot read proof: %v", err)}
	}
	fail := func(m string) *Failure {
		return &Failure{
			Check:  "gate.refs_exist",
			Reason: fmt.Sprintf("proof references %s but it does not exist in the worktree", m),
		}
	}
	// Match paths that look like repo files: word characters, dots, slashes,
	// dashes, underscores. Skip URLs and bare words.
	refRe := regexp.MustCompile(`[a-zA-Z0-9_./-]+\.(?:go|md|ts|tsx|js|jsx|py|rb|rs|toml|yaml|yml|json|sh|sql|html|css)`)
	seen := map[string]bool{}
	for _, m := range refRe.FindAllString(stripFenced(string(data)), -1) {
		if seen[m] || strings.Contains(m, "://") {
			continue
		}
		seen[m] = true
		switch {
		case filepath.IsAbs(m):
			if !within(tg.Worktree, m) {
				continue
			}
			if !exists(m) {
				return fail(m)
			}
		case strings.Contains(m, "/"):
			if !exists(filepath.Join(tg.Worktree, m)) {
				return fail(m)
			}
		default:
			if !exists(filepath.Join(tg.Worktree, m)) && !findBase(tg.Worktree, m) {
				return fail(m)
			}
		}
	}
	return nil
}

// stripFenced drops fenced code blocks: their commands and output name files
// that are not references.
func stripFenced(s string) string {
	var b strings.Builder
	in := false
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			in = !in
			continue
		}
		if !in {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// exists reports whether p stats without error.
func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// within reports whether p lies inside root.
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// findBase reports whether a file named name exists anywhere under root,
// skipping .git.
func findBase(root, name string) bool {
	found := false
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == name {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// checkNoSecrets fails when the branch diff (base..HEAD) or the uncommitted
// changes contain something that looks like a secret. Only added lines are
// scanned: context lines already live on the base. It fails closed inside a
// git repo: an unset base, a base that is the task's own branch or a
// detached HEAD, an unresolvable base, or any git error fails the check with
// a message naming what to fix — the scan is never silently skipped. Only a
// worktree outside git skips it (see Check).
func checkNoSecrets(ctx context.Context, tg Target) *Failure {
	fail := func(format string, args ...any) *Failure {
		return &Failure{Check: "gate.no_secrets", Reason: fmt.Sprintf(format, args...)}
	}
	if tg.Base == "" {
		return fail("no base branch recorded; the committed diff cannot be scanned — re-add the task with --base, or disable gate.no_secrets")
	}
	own, err := git(ctx, tg.Worktree, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return fail("cannot read the current branch: %v", err)
	}
	if tg.Base == own || tg.Base == "HEAD" {
		return fail("base %q is the task's own branch or a detached HEAD; the committed diff would be empty — check the task's base branch, or disable gate.no_secrets", tg.Base)
	}
	mb, err := git(ctx, tg.Worktree, "merge-base", "HEAD", tg.Base)
	if err != nil {
		return fail("cannot resolve base %s: %v — check the task's base branch, or disable gate.no_secrets", tg.Base, err)
	}
	diff, err := git(ctx, tg.Worktree, "diff", "--unified=0", mb+"..HEAD")
	if err != nil {
		return fail("cannot read the committed diff %s..HEAD: %v", tg.Base, err)
	}
	if m := matchSecret(addedLines(diff)); m != "" {
		return fail("committed diff %s..HEAD contains a possible secret: %q", tg.Base, truncate(m, 40))
	}
	// Uncommitted changes: the added lines of the diff against HEAD, plus
	// every untracked file, which git diff does not show.
	var content strings.Builder
	udiff, err := git(ctx, tg.Worktree, "diff", "--unified=0", "HEAD")
	if err != nil {
		return fail("cannot read the uncommitted diff: %v", err)
	}
	content.WriteString(addedLines(udiff))
	status, err := git(ctx, tg.Worktree, "status", "--porcelain")
	if err != nil {
		return fail("cannot read git status: %v", err)
	}
	for _, line := range strings.Split(status, "\n") {
		if !strings.HasPrefix(line, "?? ") {
			continue
		}
		p := strings.TrimPrefix(line, "?? ")
		full := filepath.Join(tg.Worktree, p)
		if fi, err := os.Stat(full); err == nil && !fi.IsDir() {
			if data, err := os.ReadFile(full); err == nil {
				content.Write(data)
				content.WriteString("\n")
			}
		}
	}
	if m := matchSecret(content.String()); m != "" {
		return fail("uncommitted changes contain a possible secret: %q", truncate(m, 40))
	}
	return nil
}

// addedLines keeps only the added lines of a diff: what the branch introduces.
func addedLines(diff string) string {
	var b strings.Builder
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			b.WriteString(line[1:])
			b.WriteString("\n")
		}
	}
	return b.String()
}

// matchSecret returns the first secret-shaped match in content, or "".
func matchSecret(content string) string {
	for _, re := range secretPatterns {
		if m := re.FindString(content); m != "" {
			return m
		}
	}
	return ""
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
