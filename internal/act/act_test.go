package act

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/task"
)

// spawn() is the one place every subprocess docket starts in this package,
// and act matches on English child output (git "checked out", gh "no checks
// reported") or parses it (an automation command's id<TAB>title lines; error
// text that lands in events and notifies), so every entry point must run
// its child under LC_ALL=C whatever the parent env says.
func TestEveryEntryPointForcesLCAllC(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	lclog := filepath.Join(dir, "lc")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// the fake hc and lsof report the LC_ALL they see, then answer as usual
	write("hc", "#!/bin/sh\nprintf %s \"$LC_ALL\" >> "+lclog+"\nprintf '%s\\n' '{\"state\":\"live\",\"status\":{\"state\":\"idle\"}}'\n")
	write("lsof", "#!/bin/sh\nprintf %s \"$LC_ALL\" >> "+lclog+"\nprintf 'p4242\\nn%s\\n' \""+dir+"\"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// a repo with one commit, for the accept.check entry point
	repo := t.TempDir()
	git := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = repo
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main", ".")
	git("commit", "-q", "--allow-empty", "-m", "A")
	tip := git("rev-parse", "HEAD")

	readLC := func() string {
		b, err := os.ReadFile(lclog)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// entries lists every spawn site in this package; probe returns the LC_ALL
	// the child saw.
	entries := []struct {
		name  string
		probe func(t *testing.T) string
	}{
		{"run", func(t *testing.T) string {
			out, err := run(ctx, "", "sh", "-c", `printf %s "$LC_ALL"`)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			return out
		}},
		{"RunShell (automation command)", func(t *testing.T) string {
			out, err := RunShell(ctx, "", `printf %s "$LC_ALL"`)
			if err != nil {
				t.Fatalf("RunShell: %v", err)
			}
			return out
		}},
		{"runCheck (accept.check)", func(t *testing.T) string {
			a := Act{Cfg: config.Config{Accept: config.Accept{Check: `test "$LC_ALL" = C`, CheckTimeout: "30s"}}}
			if err := a.runCheck(ctx, task.Task{Repo: repo}, tip); err != nil {
				t.Fatalf("runCheck: %v — the check `test \"$LC_ALL\" = C` failed: the child did not see LC_ALL=C", err)
			}
			return "C"
		}},
		{"Notify (notify.command)", func(t *testing.T) string {
			os.Remove(lclog)
			a := Act{Cfg: config.Config{Notify: config.Notify{Command: `printf %s "$LC_ALL" >> ` + lclog}}}
			if err := a.Notify(ctx, "t", "m"); err != nil {
				t.Fatalf("Notify: %v", err)
			}
			return readLC()
		}},
		{"Agent (hc get)", func(t *testing.T) string {
			os.Remove(lclog)
			alive, _, err := (Act{}).Agent(ctx, "t1")
			if err != nil || !alive {
				t.Fatalf("Agent: alive %v, err %v", alive, err)
			}
			return readLC()
		}},
		{"lsofIn (processesIn fallback)", func(t *testing.T) string {
			os.Remove(lclog)
			pids, conclusive := lsofIn(ctx, dir, os.Getpid(), func(cwd string) bool { return cwd == dir })
			if !conclusive {
				t.Fatal("lsofIn: a scan with a working lsof must be conclusive")
			}
			if len(pids) != 1 || pids[0] != 4242 {
				t.Fatalf("lsofIn pids %v, want [4242]", pids)
			}
			return readLC()
		}},
		{"Spawn (catalog fetch, exported)", func(t *testing.T) string {
			cmd := Spawn(ctx, "", "sh", "-c", `printf %s "$LC_ALL"`)
			var out bytes.Buffer
			cmd.Stdout = &out
			if err := cmd.Run(); err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			return out.String()
		}},
	}
	for _, e := range entries {
		for _, parent := range []string{"", "C", "fr_FR.UTF-8", "de_DE.UTF-8"} {
			t.Run(e.name+"/LC_ALL="+parent, func(t *testing.T) {
				t.Setenv("LC_ALL", parent)
				t.Setenv("LANG", "fr_FR.UTF-8") // the hazard this machine runs with
				if got := e.probe(t); got != "C" {
					t.Fatalf("child saw LC_ALL=%q, want C (parent LC_ALL=%q)", got, parent)
				}
			})
		}
	}
}

// A fake git that translates its error the way a French locale would: act
// matches "checked out", so the child must run under LC_ALL=C even when the
// parent asks for French.
func TestMatchedChildOutputStaysEnglishUnderFrParent(t *testing.T) {
	bin := t.TempDir()
	fake := `#!/bin/sh
if [ "$LC_ALL" != "C" ]; then
  echo "refus de récupérer dans la branche extraite ailleurs" >&2
else
  echo "refusing to fetch into branch 'refs/heads/main' checked out at '/x'" >&2
fi
exit 128
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANG", "fr_FR.UTF-8")
	_, err := run(context.Background(), "", "git", "fetch", ".", "abc:refs/heads/main")
	if err == nil || !strings.Contains(err.Error(), "checked out") {
		t.Fatalf("git fetch error lacks \"checked out\": %v", err)
	}
}

// frInstalled reports whether a French locale exists, so a test can tell a
// real translation from a C fallback.
func frInstalled(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("locale", "-a").Output()
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(out)) {
		if strings.Contains(strings.ToLower(line), "fr_fr") {
			return true
		}
	}
	return false
}

// checkedOutRepo builds a repo whose main is checked out in a second worktree
// while the main checkout sits on "other" and "feature" points at tip:
// `git fetch . tip:refs/heads/main` then fails with "checked out" under C.
func checkedOutRepo(t *testing.T) (repo, tip string) {
	t.Helper()
	repo = t.TempDir()
	wt := filepath.Join(t.TempDir(), "wt")
	steps := [][]string{
		{"init", "-q", "-b", "main", "."},
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "A"},
		{"checkout", "-q", "-b", "other"},
		{"worktree", "add", "-q", wt, "main"},
		{"branch", "feature"},
	}
	for _, args := range steps {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	c := exec.Command("git", "rev-parse", "feature")
	c.Dir = repo
	b, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	return repo, strings.TrimSpace(string(b))
}

// Under a French parent locale, git translates the very error act.go:637
// matches on; run() must keep it English.
func TestRunGitErrorStaysEnglishUnderFrParent(t *testing.T) {
	if !frInstalled(t) {
		t.Skip("no fr_FR locale installed: git would not translate anyway")
	}
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	repo, tip := checkedOutRepo(t)
	_, err := run(context.Background(), repo, "git", "fetch", ".", tip+":refs/heads/main")
	if err == nil || !strings.Contains(err.Error(), "checked out") {
		t.Fatalf("git fetch error lacks \"checked out\": %v", err)
	}
}

// The act.go:637 path itself: fastForward must name the other worktree even
// when the parent runs a French locale.
func TestFastForwardCheckedOutUnderFrParent(t *testing.T) {
	if !frInstalled(t) {
		t.Skip("no fr_FR locale installed: git would not translate anyway")
	}
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	repo, tip := checkedOutRepo(t)
	err := (Act{}).fastForward(context.Background(), task.Task{Repo: repo, Base: "main", Branch: "feature"}, tip)
	if err == nil || !strings.Contains(err.Error(), "is checked out in another worktree") {
		t.Fatalf("fastForward error: %v", err)
	}
}

// The act.go:340 path itself: Checks must read gh's "no checks reported" as
// "pass" even when the parent runs a French locale. The fake gh translates
// its error the way real gh does.
func TestChecksNoChecksReportedUnderFrParent(t *testing.T) {
	bin := t.TempDir()
	fakeGH := `#!/bin/sh
if [ "$LC_ALL" != "C" ]; then
  echo "gh : aucun contrôle signalé" >&2
else
  echo "no checks reported" >&2
fi
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	verdict, _, err := (Act{}).Checks(context.Background(), task.Task{Repo: t.TempDir(), PR: "1"})
	if err != nil || verdict != "pass" {
		t.Fatalf("Checks: verdict %q, err %v; want pass, nil", verdict, err)
	}
}
