package act

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DnzzL/herdr-docket/internal/task"
)

// run() is the one place every docket subprocess starts, and act matches on
// English git/gh output ("checked out", "no checks reported"), so every child
// must run under LC_ALL=C whatever the parent env says.
func TestRunForcesLCAllC(t *testing.T) {
	ctx := context.Background()
	for _, parent := range []string{"", "C", "POSIX", "fr_FR.UTF-8", "de_DE.UTF-8"} {
		t.Run("LC_ALL="+parent, func(t *testing.T) {
			t.Setenv("LC_ALL", parent)
			t.Setenv("LANG", "fr_FR.UTF-8") // the hazard this machine runs with
			out, err := run(ctx, "", "sh", "-c", `printf %s "$LC_ALL"`)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if out != "C" {
				t.Fatalf("shell saw LC_ALL=%q, want C", out)
			}
			if _, err := exec.LookPath("locale"); err == nil {
				out, err := run(ctx, "", "locale") // a C program's getenv view
				if err != nil {
					t.Fatalf("run locale: %v", err)
				}
				if !strings.Contains(out, "LC_ALL=C") {
					t.Fatalf("locale(1) output lacks LC_ALL=C:\n%s", out)
				}
			}
		})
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

// Under a French parent locale, git translates the very error act.go:631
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

// The act.go:631 path itself: fastForward must name the other worktree even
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

// The act.go:334 path itself: Checks must read gh's "no checks reported" as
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
