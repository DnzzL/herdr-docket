// Package act does what a task's state change asks of the world: git
// worktrees, agents in herdr-core terminals (hc), merges and notifications.
// It never decides a state; the caller saves what it reports.
package act

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/task"
)

type Act struct {
	Cfg    config.Config // already laid over for the task's repo
	Docket string        // absolute path of the docket binary agents call
	Env    []string      // KEY=VALUE agents need to reach the same database and config
	Data   string        // docket's data folder (proof copies)
}

// spawn builds every subprocess docket starts in this package — there is
// no other way to get an *exec.Cmd here, so no caller can forget the locale.
// git and gh translate their output, and act matches on some of it ("checked
// out", "no checks reported"), while automation commands' stdout is parsed
// (id<TAB>title) and their error text lands in events and notifies: pin
// every child to LC_ALL=C whatever the parent env says. Go's exec keeps the
// last value of a duplicated key, so this wins over any parent LC_ALL/LANG.
// dir "" leaves the caller's cwd.
func spawn(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd
}

// Spawn is spawn for callers outside this package (the model catalog's
// fetch): still the one choke point, still LC_ALL=C — no subprocess docket
// starts is built without it.
func Spawn(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	return spawn(ctx, dir, name, args...)
}

func run(ctx context.Context, dir string, name string, args ...string) (string, error) {
	cmd := spawn(ctx, dir, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	// git and gh translate their errors, and some are matched on (e.g.
	// "checked out"): run() carries every subprocess output docket matches
	// on text, so pin the child locale here. The other exec sites (lsof,
	// hc get --json, the accept check, notify, the hc exec proxy) parse
	// fixed formats or pass output through, so they stay out of scope.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		line := name + " " + strings.Join(args, " ")
		if len(line) > 80 { // an agent's whole brief can be in its arguments
			line = line[:80] + "…"
		}
		return "", fmt.Errorf("%s: %v: %s", line, err, msg)
	}
	return strings.TrimSpace(out.String()), nil
}

// RunShell runs cmdline through "sh -c" in dir and returns its trimmed
// stdout, like run("sh", "-c", cmdline) with the timeout runCheck uses: the
// command's whole process group is killed when ctx ends, and a child holding
// the pipes open can't hang the call past WaitDelay. A failing command's
// error carries the end of its stderr (or stdout), and says when ctx killed it.
func RunShell(ctx context.Context, dir, cmdline string) (string, error) {
	cmd := spawn(ctx, dir, "sh", "-c", cmdline)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) } // the whole group, not just sh
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 300 {
			msg = "…" + msg[len(msg)-300:]
		}
		if ctx.Err() != nil {
			msg += " (killed: " + ctx.Err().Error() + ")"
		}
		line := "sh -c " + cmdline
		if len(line) > 80 {
			line = line[:80] + "…"
		}
		return "", fmt.Errorf("%s: %v: %s", line, err, msg)
	}
	return strings.TrimSpace(out.String()), nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return run(ctx, dir, "git", args...)
}

// RepoRoot returns the main checkout of the git repo holding dir (from a
// worktree too), or dir itself outside git.
func RepoRoot(ctx context.Context, dir string) string {
	common, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err == nil && filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	if top, err := git(ctx, dir, "rev-parse", "--show-toplevel"); err == nil {
		return top
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

// InGit reports whether dir is inside a git repo.
func InGit(ctx context.Context, dir string) bool { return isGit(ctx, dir) }

func isGit(ctx context.Context, dir string) bool {
	_, err := git(ctx, dir, "rev-parse", "--git-dir")
	return err == nil
}

// HasBranch reports whether repo has a local branch of that name.
func (a Act) HasBranch(ctx context.Context, repo, name string) bool {
	_, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+name)
	return err == nil
}

// ReplayStart is the commit a replay of t starts from: the merge base of t's
// branch and its base when the branch still exists locally, else t's last
// recorded base head (BaseHead), else the base tip now. The base is t's Base,
// or the repo's current branch when t has none.
func (a Act) ReplayStart(ctx context.Context, t task.Task) (string, error) {
	base := t.Base
	if base == "" {
		var err error
		if base, err = git(ctx, t.Repo, "rev-parse", "--abbrev-ref", "HEAD"); err != nil {
			return "", err
		}
	}
	if t.Branch != "" && a.HasBranch(ctx, t.Repo, t.Branch) {
		return git(ctx, t.Repo, "merge-base", t.Branch, base)
	}
	if t.BaseHead != "" {
		return t.BaseHead, nil
	}
	return git(ctx, t.Repo, "rev-parse", base)
}

// PinBranch creates the local branch name at sha: a replay's base pin
// (docket/replay/<id>-<n>). It stays local: nothing pushes or merges it.
func (a Act) PinBranch(ctx context.Context, repo, name, sha string) error {
	_, err := git(ctx, repo, "branch", name, sha)
	return err
}

// Prepare gives t its worktree, branch and base the first time it runs.
// Outside git, the task works in the repo folder itself.
func (a Act) Prepare(ctx context.Context, t task.Task) (task.Task, error) {
	if t.Worktree != "" {
		if _, err := os.Stat(t.Worktree); err == nil {
			return t, nil
		}
	}
	if !isGit(ctx, t.Repo) {
		t.Worktree = t.Repo
		return t, nil
	}
	base := t.Base // asked for at add: a feature branch
	if base == "" {
		var err error
		if base, err = git(ctx, t.Repo, "rev-parse", "--abbrev-ref", "HEAD"); err != nil {
			return t, err
		}
	}
	t.Base = base
	t.Branch = strings.Trim(strings.ToLower(t.ID)+"-"+task.Slug(t.Title), "-")
	t.Worktree = filepath.Join(a.Cfg.Worktrees, filepath.Base(t.Repo), t.Branch)
	if err := os.MkdirAll(filepath.Dir(t.Worktree), 0o755); err != nil {
		return t, err
	}
	if _, err := os.Stat(t.Worktree); err == nil {
		return t, excludeDocketDir(ctx, t.Repo) // already there, from an earlier run
	}
	args := []string{"worktree", "add", "-b", t.Branch, t.Worktree, base}
	if _, err := git(ctx, t.Repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+t.Branch); err == nil {
		args = []string{"worktree", "add", t.Worktree, t.Branch} // a retry: keep its commits
	}
	if _, err := git(ctx, t.Repo, args...); err != nil {
		return t, err
	}
	return t, excludeDocketDir(ctx, t.Repo)
}

// excludeDocketDir keeps .docket/ (proofs) out of every worktree's commits.
func excludeDocketDir(ctx context.Context, repo string) error {
	common, err := git(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	p := filepath.Join(common, "info", "exclude")
	b, _ := os.ReadFile(p)
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) == ".docket/" {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		f.WriteString("\n")
	}
	_, err = f.WriteString(".docket/\n")
	return err
}

// launch starts an agent in a hidden hc terminal and returns its address.
func (a Act) launch(ctx context.Context, cwd, name, role string, extra []string, labels []string, who config.Role, brief string) (string, error) {
	argv, err := a.Cfg.Argv(who.Agent, who.Model, who.Effort)
	if err != nil {
		return "", err
	}
	home, err := a.home(ctx)
	if err != nil {
		return "", err
	}
	args := []string{"run", "--bg", "--json", "--no-notify", "--parent", home, "--outlive-parent", "--name", name, "--cwd", cwd}
	for _, l := range append(labels, "docket.role="+role) {
		args = append(args, "--label", l)
	}
	args = append(args, "--", "env", "DOCKET_ROLE="+role)
	args = append(args, extra...)
	args = append(args, a.Env...)
	args = append(args, argv...)
	args = append(args, brief)
	out, err := run(ctx, "", "hc", args...)
	if err != nil {
		return "", err
	}
	var r struct{ Address string }
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.Address == "" {
		return "", fmt.Errorf("hc run: no address in %q", out)
	}
	return r.Address, nil
}

// Home is the name of docket's own terminal on this machine: a loop running
// docket tick every minute, kept by herdr-core. Agents are its children,
// because herdr-app only gives a pane to a terminal that has a parent.
const Home = "docket"

// home starts docket's own terminal unless it runs, and returns its name.
func (a Act) home(ctx context.Context) (string, error) {
	alive, err := a.Alive(ctx, Home)
	if err != nil || alive {
		return Home, err
	}
	loop := fmt.Sprintf("while :; do %s tick; sleep 60; done", shellQuote(a.Docket))
	args := []string{"run", "--bg", "--json", "--keep", "--no-parent", "--no-notify", "--name", Home, "--", "env"}
	args = append(args, a.Env...)
	args = append(args, "sh", "-c", loop)
	_, err = run(ctx, "", "hc", args...)
	return Home, err
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (a Act) launchFor(ctx context.Context, t task.Task, role, name string, who config.Role, brief string) (string, error) {
	return a.launch(ctx, t.Worktree, name, role, []string{"DOCKET_TASK=" + t.ID},
		[]string{"docket.task=" + t.ID}, who, brief)
}

// StartCaptain starts repo's captain for herdr space ("" : none) with its
// brief, then note if any.
func (a Act) StartCaptain(ctx context.Context, repo, space, prefix, note string) (string, error) {
	brief := captainBrief(a.Docket)
	if note != "" {
		brief += "\n\n" + note
	}
	// hc names are 1-32 of a-z 0-9 and dashes: the space is a short hash.
	name := "captain-" + strings.ToLower(prefix)
	if len(name) > 22 {
		name = name[:22]
	}
	if space != "" {
		name += fmt.Sprintf("-%x", sha1.Sum([]byte(space)))[:7]
	}
	env := []string{"DOCKET_REPO=" + repo}
	if space != "" {
		env = append(env, "DOCKET_SPACE="+space)
	}
	return a.launch(ctx, repo, name, "captain",
		env, []string{"docket.repo=" + repo},
		a.Cfg.Captain, brief)
}

// Send types text into the terminal at addr and presses enter. It leaves the
// input line alone: the captain's is where the person types.
func (a Act) Send(ctx context.Context, addr, text string) error {
	_, err := run(ctx, "", "hc", "send", addr, text)
	return err
}

// StartWorker starts the task's worker with its brief, plus note if any.
func (a Act) StartWorker(ctx context.Context, t task.Task, note string) (task.Task, error) {
	who := config.Role{Agent: t.Agent, Model: t.Model, Effort: t.Effort}
	if who.Agent == "" {
		who.Agent = a.Cfg.Worker.Agent
		if who.Model == "" {
			who.Model = a.Cfg.Worker.Model
		}
	}
	// An inherited default the agent's command cannot take is the agent's
	// own default, so don't pass it: Argv would (rightly) refuse it. A value
	// stored on the task row is passed as-is and fails there, loudly.
	if who.Effort == "" && a.Cfg.Takes(who.Agent, "{effort}") {
		who.Effort = a.Cfg.Worker.Effort
	}
	brief := a.workerBrief(t)
	if note != "" {
		brief += "\n\n" + note
	}
	addr, err := a.launchFor(ctx, t, "worker", strings.ToLower(t.ID), who, brief)
	if err != nil {
		return t, err
	}
	t.Terminal = addr
	return t, nil
}

// Tell sends note to the worker, starting a new one in the same worktree when
// the old one has ended.
func (a Act) Tell(ctx context.Context, t task.Task, note string) (task.Task, error) {
	if t.Terminal != "" {
		alive, err := a.Alive(ctx, t.Terminal)
		if err != nil {
			return t, err
		}
		if alive {
			// A worker's input line is nobody's: clear a half-typed draft (ctrl+u) so it
			// is never submitted with the note. A failed clear still lets the note go.
			run(ctx, "", "hc", "keys", t.Terminal, "ctrl+u") //nolint:errcheck // best effort
			return t, a.Send(ctx, t.Terminal, note)
		}
	}
	return a.StartWorker(ctx, t, note)
}

func (a Act) StartReviewer(ctx context.Context, t task.Task) (task.Task, error) {
	name := fmt.Sprintf("%s-review-%d", strings.ToLower(t.ID), t.Round)
	who := config.Role{Agent: a.Cfg.Review.Agent, Model: a.Cfg.Review.Model, Effort: a.Cfg.Review.Effort}
	addr, err := a.launchFor(ctx, t, "reviewer", name, who, a.reviewerBrief(t))
	if err != nil {
		return t, err
	}
	t.Reviewer = addr
	return t, nil
}

// Alive reports whether the terminal at addr still runs its program.
func (a Act) Alive(ctx context.Context, addr string) (bool, error) {
	alive, _, err := a.State(ctx, addr)
	return alive, err
}

// State reports whether the terminal at addr runs its program and whether
// its agent is busy (working, or waiting on someone). A terminal herdr-core
// doesn't know (exit 3) or that finished is not alive; any other failure (hc
// missing, core down) is an error, never a death.
func (a Act) State(ctx context.Context, addr string) (alive, busy bool, err error) {
	alive, agent, err := a.Agent(ctx, addr)
	return alive, agent == "working" || agent == "blocked", err
}

// Agent is State's source: whether the terminal lives, and what hc says its
// agent is doing ("working", "blocked", "idle", "done"; "" when it doesn't say).
func (a Act) Agent(ctx context.Context, addr string) (alive bool, agent string, err error) {
	out, err := spawn(ctx, "", "hc", "get", addr, "--json").Output()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() == 3 {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("hc get %s: %v", addr, err)
	}
	var r struct {
		State  string
		Status *struct{ State string }
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return false, "", fmt.Errorf("hc get %s: %v", addr, err)
	}
	if r.Status != nil {
		agent = r.Status.State
	}
	return r.State == "live", agent, nil
}

// HasChildren reports whether any process runs with its working directory in
// the task's worktree: a build, a test suite, a dev server. Their presence
// means work is happening, so the watchdog must not flag a stall. An
// inconclusive scan fails closed: unknown means maybe children, and a flag —
// let alone a kill — must never rest on a failed scan.
func (a Act) HasChildren(ctx context.Context, worktree string) bool {
	if worktree == "" {
		return false
	}
	pids, conclusive := processesIn(ctx, worktree)
	return childrenPresent(pids, conclusive)
}

// childrenPresent is HasChildren's pure decision, table-tested.
func childrenPresent(pids []int, conclusive bool) bool { return !conclusive || len(pids) > 0 }

// ProgressSig computes a signature of the task's observable state. Any change
// between two ticks means progress: a new commit, a file edit, a status update,
// an agent state change, a child process started or finished. The watchdog
// flags a stall only when the signature is unchanged and no child process runs.
func (a Act) ProgressSig(ctx context.Context, t task.Task, agentState string) string {
	var b strings.Builder
	b.WriteString(string(t.State))
	b.WriteString("\x00")
	b.WriteString(agentState)
	b.WriteString("\x00")
	b.WriteString(a.Head(ctx, t))
	b.WriteString("\x00")
	if t.Worktree != "" {
		st, _ := git(ctx, t.Worktree, "status", "--porcelain")
		h := sha1.Sum([]byte(st))
		fmt.Fprintf(&b, "%x", h)
	}
	b.WriteString("\x00")
	if pids, conclusive := processesIn(ctx, t.Worktree); conclusive {
		fmt.Fprintf(&b, "%d", len(pids))
	} else {
		b.WriteString("?") // inconclusive scan: a stable mark, not a flapping count
	}
	b.WriteString("\x00")
	h := sha1.Sum([]byte(t.Status))
	fmt.Fprintf(&b, "%x", h)
	return b.String()
}

// Checks reads the task's pull request checks: "pass" (all passed or none
// exist), "fail" with the failed names, or "pending".
func (a Act) Checks(ctx context.Context, t task.Task) (string, []string, error) {
	out, err := run(ctx, t.Repo, "gh", "pr", "checks", t.PR, "--json", "name,bucket")
	if err != nil {
		if strings.Contains(err.Error(), "no checks reported") {
			return "pass", nil, nil
		}
		return "", nil, err
	}
	var checks []struct{ Name, Bucket string }
	if err := json.Unmarshal([]byte(out), &checks); err != nil {
		return "", nil, fmt.Errorf("gh pr checks: %v", err)
	}
	var failed []string
	pending := false
	for _, c := range checks {
		switch c.Bucket {
		case "fail", "cancel":
			failed = append(failed, c.Name)
		case "pending":
			pending = true
		}
	}
	switch {
	case len(failed) > 0:
		return "fail", failed, nil
	case pending:
		return "pending", nil, nil
	}
	return "pass", nil, nil
}

// Kill ends the terminal at addr; one already gone is fine. The error comes
// back so a caller that starts a replacement (the watchdog's restart) can
// fail closed instead of running two terminals on one task.
func (a Act) Kill(ctx context.Context, addr string) error {
	if addr == "" {
		return nil
	}
	_, err := run(ctx, "", "hc", "kill", addr)
	return err
}

// Head is the commit the task's branch is at, or "" outside git.
func (a Act) Head(ctx context.Context, t task.Task) string {
	if t.Branch == "" {
		return ""
	}
	head, _ := git(ctx, t.Worktree, "rev-parse", "HEAD")
	return head
}

// BaseHead is the commit the task's base branch is at.
func (a Act) BaseHead(ctx context.Context, t task.Task) string {
	head, _ := git(ctx, t.Repo, "rev-parse", t.Base)
	return head
}

// Unpublished says why a task whose pull request was merged can't have its
// worktree dropped: commits past the merged head, or uncommitted changes. ""
// when everything it holds went in with the pull request.
func (a Act) Unpublished(ctx context.Context, t task.Task, mergedHead string) string {
	if t.Worktree == "" {
		return ""
	}
	if st, err := git(ctx, t.Worktree, "status", "--porcelain"); err != nil || st != "" {
		return "its worktree has uncommitted changes (or can't be read)"
	}
	if mergedHead == "" || a.Head(ctx, t) != mergedHead {
		return "its branch has commits after the merged pull request (or the merged head is unknown)"
	}
	return ""
}

// Discard removes a cancelled task's worktree, and its branch when nothing on
// it is unmerged. Uncommitted work keeps the worktree: the error says where.
func (a Act) Discard(ctx context.Context, t task.Task) error {
	if t.Branch == "" {
		return nil // worked in place or never started
	}
	if _, err := os.Stat(t.Worktree); err == nil {
		if _, err := git(ctx, t.Repo, "worktree", "remove", t.Worktree); err != nil {
			return fmt.Errorf("kept %s, it has uncommitted changes: %v", t.Worktree, err)
		}
	}
	git(ctx, t.Repo, "branch", "-d", t.Branch) //nolint:errcheck // -d keeps a branch with unmerged commits
	return nil
}

// PRState reads the task's pull request on GitHub: its state ("open",
// "merged" or "closed") and its head commit. An error means unknown (no gh, no
// access, another forge).
func (a Act) PRState(ctx context.Context, t task.Task) (state, head string, err error) {
	out, err := run(ctx, t.Repo, "gh", "pr", "view", t.PR, "--json", "state,headRefOid")
	if err != nil {
		return "", "", err
	}
	var r struct{ State, HeadRefOid string }
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return "", "", fmt.Errorf("gh pr view: %v", err)
	}
	return strings.ToLower(r.State), r.HeadRefOid, nil
}

// Publish pushes the task's branch and opens its pull request the first time.
// A replay never publishes: pr is off for it, its pin branch stays local.
func (a Act) Publish(ctx context.Context, t task.Task) (task.Task, error) {
	if !a.Cfg.PR || t.Branch == "" || t.IsReplay() {
		return t, nil
	}
	if _, err := git(ctx, t.Worktree, "push", "--force-with-lease", "-u", "origin", t.Branch); err != nil {
		return t, err
	}
	if t.PR != "" {
		return t, nil
	}
	// A feature branch used as base exists only locally until someone pushes it.
	if _, err := git(ctx, t.Repo, "ls-remote", "--exit-code", "--heads", "origin", t.Base); err != nil {
		if _, err := git(ctx, t.Repo, "push", "origin", t.Base); err != nil {
			return t, fmt.Errorf("base %s is not on origin and could not be pushed: %w", t.Base, err)
		}
	}
	title, body := prText(t)
	out, err := run(ctx, t.Repo, "gh", "pr", "create", "--base", t.Base, "--head", t.Branch,
		"--title", title, "--body-file", body)
	if err != nil {
		return t, err
	}
	lines := strings.Split(out, "\n")
	t.PR = strings.TrimSpace(lines[len(lines)-1])
	return t, nil
}

// prText is the pull request's title and body file: the worker's .docket/pr.md
// (title on its first line, the body after it), else the task's title and proof.
func prText(t task.Task) (string, string) {
	pr := filepath.Join(filepath.Dir(t.Proof), "pr.md")
	b, err := os.ReadFile(pr)
	if err != nil {
		return t.Title, t.Proof
	}
	title, body, _ := strings.Cut(string(b), "\n")
	title = strings.TrimSpace(strings.TrimLeft(title, "# "))
	if title == "" {
		return t.Title, t.Proof
	}
	if err := os.WriteFile(pr+".body", []byte(strings.TrimSpace(body)+"\n"), 0o644); err != nil {
		return title, t.Proof
	}
	return title, pr + ".body"
}

// ErrUnpublished means a worktree can't be dropped: it may hold work the
// merged pull request doesn't.
var ErrUnpublished = errors.New("not accepted, nothing deleted")

// MergePR merges the task's pull request on GitHub, then removes the
// worktree and both branches and brings the local base up to date. Only the merge itself can fail the accept.
func (a Act) MergePR(ctx context.Context, t task.Task) error {
	state, head, err := a.PRState(ctx, t)
	switch {
	case err == nil && state == "merged":
		// Someone merged it: only the cleanup is left, and only when the branch
		// holds nothing the merge didn't take. Any doubt refuses, deleting nothing.
		if why := a.Unpublished(ctx, t, head); why != "" {
			return fmt.Errorf("%w: %s", ErrUnpublished, why)
		}
	case err != nil && t.PRState != "": // any stored verdict, not only merged: unknown fails closed
		return fmt.Errorf("%w: the pull request can't be read to check what was merged (%v)", ErrUnpublished, err)
	default:
		if _, err := run(ctx, t.Repo, "gh", "pr", "merge", t.PR, "--squash"); err != nil {
			return err
		}
	}
	if err := dropWorktree(ctx, t); err != nil {
		fmt.Fprintf(os.Stderr, "docket: %s: %v\n", t.ID, err) // merged: what is left is reported, never fatal
	}
	git(ctx, t.Repo, "branch", "-D", t.Branch)               //nolint:errcheck
	git(ctx, t.Repo, "push", "origin", "--delete", t.Branch) //nolint:errcheck
	if head, err := git(ctx, t.Repo, "rev-parse", "--abbrev-ref", "HEAD"); err == nil && head == t.Base {
		git(ctx, t.Repo, "pull", "--ff-only", "origin", t.Base) //nolint:errcheck // a dirty checkout stays as is
	} else {
		// the next task of a stack branches from the local base: it must hold this merge
		git(ctx, t.Repo, "fetch", "origin", t.Base+":refs/heads/"+t.Base) //nolint:errcheck // fast-forward only; kept as is if checked out elsewhere
	}
	return nil
}

// ErrConflict means the task's branch doesn't replay cleanly on its base.
var ErrConflict = errors.New("conflicts with its base")

// CheckError means accept.check failed on the rebased tip. Tail is the end of
// its output.
type CheckError struct {
	Cmd  string
	Tail string
}

func (e *CheckError) Error() string { return "accept.check failed: " + e.Cmd + "\n" + e.Tail }

// runCheck runs the repo's accept.check on a clean checkout of the task's
// committed tip, so uncommitted or untracked files can't make it pass. It
// gives up after accept.check_timeout.
func (a Act) runCheck(ctx context.Context, t task.Task, tip string) error {
	cmdline := strings.TrimSpace(a.Cfg.Accept.Check)
	if cmdline == "" {
		return nil
	}
	tmp, err := os.MkdirTemp("", "docket-check-")
	if err != nil {
		return err
	}
	dir := filepath.Join(tmp, "tip")
	defer os.RemoveAll(tmp)
	if _, err := git(ctx, t.Repo, "worktree", "add", "--detach", dir, tip); err != nil {
		return err
	}
	defer git(context.WithoutCancel(ctx), t.Repo, "worktree", "remove", "--force", dir) //nolint:errcheck // tmp is removed anyway
	limit, _ := time.ParseDuration(a.Cfg.Accept.CheckTimeout)
	if limit <= 0 {
		limit = 10 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := spawn(cctx, dir, "sh", "-c", cmdline)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) } // the whole group, not just sh
	cmd.WaitDelay = 5 * time.Second                                                      // a child holding the pipes open can't hang us
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	if cctx.Err() != nil {
		lines = append(lines, "(timed out after "+limit.String()+")")
	}
	return &CheckError{Cmd: cmdline, Tail: strings.Join(lines, "\n")}
}

// Merge brings the base branch to the task's work, then removes the worktree
// and the merged branch. A base that moved on gets the work replayed on it
// (rebase). The repo's accept.check then runs on the
// committed tip, and a failure stops the merge (*CheckError). A base checked out moves
// in its checkout, one not checked out moves alone. It never touches
// uncommitted changes: it names the ones in its way.
func (a Act) Merge(ctx context.Context, t task.Task) error {
	if t.Branch == "" {
		return nil // worked in place, nothing to merge
	}
	// A base or branch that moves during a long check sends it round once more.
	for attempt := 0; ; attempt++ {
		if _, err := git(ctx, t.Repo, "merge-base", "--is-ancestor", t.Base, t.Branch); err != nil {
			if _, err := git(ctx, t.Worktree, "rebase", t.Base); err != nil {
				git(ctx, t.Worktree, "rebase", "--abort") //nolint:errcheck // nothing to abort when it didn't start
				return fmt.Errorf("%w %s", ErrConflict, t.Base)
			}
		}
		tip, err := git(ctx, t.Repo, "rev-parse", t.Branch)
		if err != nil {
			return err
		}
		if err := a.runCheck(ctx, t, tip); err != nil {
			return err
		}
		err = a.fastForward(ctx, t, tip)
		if !errors.Is(err, errStale) {
			return err
		}
		if attempt > 0 {
			return fmt.Errorf("%s or %s moved again while the check ran: accept again", t.Base, t.Branch)
		}
	}
}

// errStale means the base or the branch moved since the tip was checked.
var errStale = errors.New("moved since the check")

// fastForward moves the base to tip, the commit that was checked, and removes
// the worktree and the branch.
func (a Act) fastForward(ctx context.Context, t task.Task, tip string) error {
	if now, _ := git(ctx, t.Repo, "rev-parse", t.Branch); now != tip {
		return errStale // a commit landed on the branch: not checked, not merged
	}
	if _, err := git(ctx, t.Repo, "merge-base", "--is-ancestor", t.Base, tip); err != nil {
		return errStale // another accept moved the base
	}
	head, err := git(ctx, t.Repo, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	if head == t.Base {
		if _, err := git(ctx, t.Repo, "merge", "--ff-only", tip); err != nil {
			if in := inTheWay(ctx, t); len(in) > 0 {
				return fmt.Errorf("%s has uncommitted changes the merge would overwrite (%s): commit or stash them, then accept again",
					t.Repo, strings.Join(in, ", "))
			}
			if _, aerr := git(ctx, t.Repo, "merge-base", "--is-ancestor", t.Base, tip); aerr != nil {
				return errStale
			}
			return err
		}
	} else if out, err := git(ctx, t.Repo, "fetch", ".", tip+":refs/heads/"+t.Base); err != nil {
		if strings.Contains(out+err.Error(), "checked out") {
			return fmt.Errorf("%s is checked out in another worktree: switch that worktree away from it, then accept again", t.Base)
		}
		if _, aerr := git(ctx, t.Repo, "merge-base", "--is-ancestor", t.Base, tip); aerr != nil {
			return errStale
		}
		return err
	}
	if err := dropWorktree(ctx, t); err != nil {
		return err
	}
	_, err = git(ctx, t.Repo, "branch", "-D", t.Branch) // merged into the base just above
	return err
}

// inTheWay lists the repo checkout's uncommitted files that the task changes.
func inTheWay(ctx context.Context, t task.Task) []string {
	changed, _ := git(ctx, t.Repo, "diff", "--name-only", t.Base+"..."+t.Branch)
	modified, _ := git(ctx, t.Repo, "diff", "--name-only", "HEAD")
	untracked, _ := git(ctx, t.Repo, "ls-files", "--others", "--exclude-standard")
	var in []string
	for _, f := range strings.Fields(modified + "\n" + untracked) {
		if slices.Contains(strings.Fields(changed), f) {
			in = append(in, f)
		}
	}
	return in
}

// KeepProof copies the proof's folder out of the worktree, so it outlives it,
// and returns where the proof file now is.
func (a Act) KeepProof(t task.Task, proof string) (string, error) {
	dst := filepath.Join(a.Data, "proofs", t.ID)
	if err := os.RemoveAll(dst); err != nil {
		return "", err
	}
	if err := os.CopyFS(dst, os.DirFS(filepath.Dir(proof))); err != nil {
		return "", fmt.Errorf("keep proof: %v", err)
	}
	return filepath.Join(dst, filepath.Base(proof)), nil
}

// Notify tells the person; a failure to notify is reported, not fatal.
func (a Act) Notify(ctx context.Context, title, msg string) error {
	if a.Cfg.Notify.Command == "" {
		return nil
	}
	cmd := spawn(ctx, "", "sh", "-c", a.Cfg.Notify.Command)
	cmd.Env = append(cmd.Env, "DOCKET_TITLE="+title, "DOCKET_MSG="+msg) // values travel only in the environment
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New("notify: " + strings.TrimSpace(string(out)))
	}
	return nil
}

func (a Act) workerBrief(t task.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You work on docket task %s: %s\n\n", t.ID, t.Title)
	if t.Prompt != "" {
		fmt.Fprintf(&b, "%s\n\n", t.Prompt)
	}
	fmt.Fprintf(&b, "Work only in %s", t.Worktree)
	if t.Branch != "" {
		fmt.Fprintf(&b, " (branch %s, from %s). Commit as you go. Don't merge, push or rebase shared branches", t.Branch, t.Base)
	}
	fmt.Fprintf(&b, `. Don't start other agents.

Report with docket (already set up for you):
- At the start and at each step: %[1]s status "<what you're doing now, at most 40 characters>" (a "needs you:" status may be longer)
- docket types its messages into your input line: ignore any draft text already there.
- If something blocks you or the task is unclear: set your status to why, ask in this chat and wait.
- Blocked on a decision only the person can make: set your status to "needs you: <question and numbered options>", then ask in this chat and wait.
- Run the project's checks before you say you're done.
- If you change what people see (a screen, a page, a printed output): take the BEFORE screenshot first, on the unchanged code, then the AFTER one, same screen, size and data, from a local or preview run, never production. Save them as .docket/before.png and .docket/after.png (a pair per screen, a clear suffix for more). In the proof, under a "Before / After" heading, show each pair labelled **Before** and **After**. A change people see without its pair is not ready: if you really can't, say why under "Not proven".%[2]s%[3]s
- When done, write .docket/proof.md in your folder, in Markdown. It opens with "## What you should now know": at most three bullets the person must keep in mind, each only when it applies: "Decision: <what you chose> over <the alternative you rejected>, because <why>", "Term: <a domain term added or changed>", "Invariant: <a business rule the change relies on or moves>"; "Nothing new." when none applies. Then what changed in one to three plain lines, then each proof (a real command's output, a test run, a screenshot as a Markdown image of a file in .docket/), then a "Not proven" list. Nothing staged or mocked.
- If the change spans several files or changes a structure, also write .docket/shape.md: the smallest view of its shape, in a few lines of fenced text, diff or tsx blocks (no Mermaid, no HTML). A call tree, a component tree or a file tree, as a diff when the shape already existed; one short sentence before each block, lines under 50 characters (it is read in a narrow panel). shape.md lists EVERY file the change touches, not a representative subset: reconcile it against git diff before ready (the reviewer checks shape against the diff). Then run: %[1]s ready --proof .docket/proof.md
`, a.Docket, a.prStep(), panelStep(t.Worktree)+domainStep(t.Worktree))
	if s := strings.TrimSpace(a.Cfg.Task.Setup); s != "" {
		fmt.Fprintf(&b, "\nBefore the work: %s\n", s)
	}
	if s := strings.TrimSpace(a.Cfg.Task.Finish); s != "" {
		fmt.Fprintf(&b, "Before you say ready: %s\n", s)
	}
	return b.String()
}

// prStep asks for the pull request's text when the repo uses pull requests.
func (a Act) prStep() string {
	if !a.Cfg.PR {
		return ""
	}
	return `
- docket opens a pull request for your branch. Before ready, write .docket/pr.md: its first line is the title
  (a Conventional Commit, without the task id), then a blank line, then the body written with the pr skill
  (~/.agents/skills/pr/SKILL.md). Don't push or open the pull request yourself.`
}

// domainDocs lists the domain docs the worktree carries: CONTEXT.md (its
// terms) and docs/adr/ (its decisions).
func domainDocs(worktree string) (docs []string) {
	for _, d := range []string{"CONTEXT.md", "docs/adr/"} {
		if _, err := os.Stat(filepath.Join(worktree, d)); err == nil {
			docs = append(docs, d)
		}
	}
	return docs
}

// domainStep points the worker at the repo's domain docs, when it has some.
func domainStep(worktree string) string {
	docs := domainDocs(worktree)
	if len(docs) == 0 {
		return ""
	}
	return fmt.Sprintf(`
- Read %s before you code: use their terms and follow their decisions. A new or changed term goes in CONTEXT.md, a decision hard to undo gets an ADR in docs/adr/, in this branch.`, strings.Join(docs, " and "))
}

// domainReview has the reviewer check the change against the repo's domain docs.
func domainReview(worktree string) string {
	var b strings.Builder
	for _, d := range domainDocs(worktree) {
		switch d {
		case "CONTEXT.md":
			b.WriteString("A term that drifts from CONTEXT.md or contradicts it is major.\n")
		case "docs/adr/":
			b.WriteString("A change against an ADR in docs/adr/, or a structural decision without an ADR, is major.\n")
		}
	}
	return b.String()
}

// panelStep tells the worker how to prove a Tasks-panel change, when the
// worktree carries the isolated-render script.
func panelStep(worktree string) string {
	if _, err := os.Stat(filepath.Join(worktree, "scripts", "panel-shot.sh")); err != nil {
		return ""
	}
	return `
- If you change mod/docket (the Tasks panel): run scripts/panel-shot.sh .docket/after.png (an isolated herdr-app; never write to ~/.config/herdr-app) and put the screenshot in the proof, or say under "Not proven" that it could not render and why. "Checked by reading the code" is not a proof.`
}

func (a Act) reviewerBrief(t task.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You review docket task %s, read-only: don't edit files, commit or start agents.\n\nThe task: %s\n", t.ID, t.Title)
	if t.Prompt != "" {
		fmt.Fprintf(&b, "%s\n", t.Prompt)
	}
	if t.Branch != "" {
		fmt.Fprintf(&b, "\nThe change: git diff %s...HEAD in %s.\n", t.Base, t.Worktree)
	} else {
		fmt.Fprintf(&b, "\nThe change: the uncommitted and recent work in %s.\n", t.Worktree)
	}
	fmt.Fprintf(&b, `The worker's proof: %[2]s

docket delivers this work: after the review it merges the branch, or pushes it and opens the pull request. The worker never pushes or opens a pull request, so an unpushed branch or a missing pull request is not a finding.
%[4]s
Report what the change broke, left undone or added beyond the task, each with its proof, one command per finding:
  %[1]s finding blocker|major|minor "<what, where, why>"
blocker: breaks or loses people's work, or unsafe. major: someone would hit it, or a claim in the proof is false. minor: rarely hit, or style.
If .docket/shape.md sits next to the proof, check it matches the diff: a shape that misstates the change is major.
The proof opens with "What you should now know": a false bullet, or "Nothing new." over a decision, a domain term or a business rule the diff changes, is major.
%[5]sA change to what people see needs a before/after screenshot pair in the proof (same screen, taken on main then on the branch): a missing pair, or an "after" that does not show the claimed change, is major.
The worker must fix: %[3]s.
Don't re-raise a finding already fixed: check each against the current diff before you report it.
A destructive operation (delete, force, overwrite) must fail closed when unsure, and its test enumerates the states. Flag a guard that covers only some callers.
Then end the review with: %[1]s verdict pass|fail
`, a.Docket, t.Proof, strings.Join(a.Cfg.Review.MustFix, ", "), earlier(t, a.Docket), domainReview(t.Worktree))
	if s := strings.TrimSpace(a.Cfg.Review.Rules); s != "" {
		fmt.Fprintf(&b, "Also check: %s\n", s)
	}
	return b.String()
}

// earlier lists the findings still open from earlier rounds, which this
// reviewer must mark one by one before its verdict.
func earlier(t task.Task, cli string) string {
	var b strings.Builder
	for _, f := range t.OpenFindings() {
		if f.Round < t.Round {
			fmt.Fprintf(&b, "- F%d r%d [%s] %s\n", f.ID, f.Round, f.Level, f.Text)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return fmt.Sprintf(`
Findings still open from earlier rounds:
%sFor each, check the current diff, then mark it, with the evidence (file:line, command output):
  %s resolve F<n> fixed|open|wontfix "<evidence>"
The verdict is refused until each one is marked.
`, b.String(), cli)
}

// RestartNote is what a worker still running is told when its task restarts.
func RestartNote(t task.Task, cli string) string {
	return fmt.Sprintf("docket restarted task %s. Carry on from where it stands; when done, write the proof and run: %s ready --proof .docket/proof.md", t.ID, cli)
}

// FixNote is what the worker is told after a review that sends it back.
func FixNote(t task.Task, cli string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review round %d found:\n", t.Round)
	for _, f := range t.OpenFindings() {
		fmt.Fprintf(&b, "- F%d [%s] %s\n", f.ID, f.Level, f.Text)
	}
	fmt.Fprintf(&b, "Fix every finding at %s, commit, update .docket/proof.md, then run %s ready --proof .docket/proof.md again. A finding you judge wrong: say why in the proof.", levels(t.MustFix), cli)
	return b.String()
}

// RejectNote is what the worker is told when the person sends the work back.
func RejectNote(t task.Task, cli string) string {
	return fmt.Sprintf("The person sent the work back: %s\nDo it, commit, update .docket/proof.md, then run %s ready --proof .docket/proof.md again. If this carries a decision of the person, record it where the repo keeps decisions (docs/adr/, CONTEXT.md) and as a Decision bullet in the proof.",
		t.Feedback[len(t.Feedback)-1], cli)
}

func levels(ls []task.Level) string {
	var s []string
	for _, l := range ls {
		s = append(s, string(l))
	}
	return strings.Join(s, " or ")
}

func captainBrief(cli string) string {
	return fmt.Sprintf(`You are the captain of this repo's docket queue. You never write code yourself:
workers do, one per task, each in its own git worktree, started and reviewed by docket.

- Turn what the person asks for into tasks: %[1]s add "<short title>" --prompt "<everything a worker needs: goal, constraints, how to check it>"
  One task per change that can be reviewed and merged on its own. --start auto starts it when a slot is free,
  --start next puts it first, no --start keeps it as an idea the person starts later.
  --agent pi|claude|codex --model <m> only when the task calls for one.
  Write titles and prompts in English, whatever language the person uses.
- A bug task cites the values you read from the live state (read-only commands, logs) before you write it; its prompt says what was observed.
- A reviewer finding that is another path to a hazard found in an earlier round (the 2nd of the same class): reject asking for
  the fix at the single choke point every caller goes through, failing closed, with a table-driven test over all states.
  Do not reject finding by finding.
- Stack tasks that belong together. When 2+ tasks touch the same code, or the person imposes an order, propose it
  before adding: the order (--after <id>, so each starts once the one before is accepted) and, for a set of tasks
  that ship as one feature, a shared feature branch (git branch <feature> from the default branch, then
  %[1]s add ... --base <feature>). Workers branch from it and accept merges into it, not into the default branch.
  Say the proposal in one line and let the person decide; independent tasks stay unstacked.
- See the queue: %[1]s ls, one task: %[1]s show <id>. A task that needs the person shows "needs you".
- A worker that asks a question waits in its own terminal: tell the person, or answer it with
  hc send <its terminal> "<answer>" when it is yours to answer.
- The person's explicit word beats these defaults: order, branches, start mode, accepting (%[1]s accept <id>),
  cancelling, deleting. Do what they ask, for the task they name, in this chat. On your own you never accept,
  cancel or delete, and never during an autopilot wake: say what you'd do and let them decide. You may send
  ready work back (docket reject <id> "<what, why>") when it is defective.
- Suggest good practice, one line, before acting, and drop it if the person declines: group related tasks on a
  shared feature branch, chain tasks that touch the same files with --after, split a task too big to review in
  one sitting, ask for tests with the change and for docs the change makes wrong, and propose accept.check
  (%[1]s settings set accept.check "<command>") when a repo has none.
- Asked for ideas: add a few as tasks without --start, each with a clear prompt, and say which you'd start first.`, cli)
}
