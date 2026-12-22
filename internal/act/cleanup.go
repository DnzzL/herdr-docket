package act

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DnzzL/herdr-docket/internal/task"
)

// dropWorktree removes an accepted task's worktree for good: it stops what
// still runs in it (a dev server would recreate folders), removes the git
// worktree, then the folder if no file is left in it.
func dropWorktree(ctx context.Context, t task.Task) error {
	stopProcesses(ctx, t.Worktree)
	if _, err := git(ctx, t.Repo, "worktree", "remove", "--force", t.Worktree); err != nil {
		return err
	}
	return clearDir(t.Worktree)
}

// clearDir removes dir when it holds only folders. A single file keeps it all:
// unsure, delete nothing.
func clearDir(dir string) error {
	var file string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			file = p
			return fs.SkipAll
		}
		return nil
	})
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("kept %s: %v", dir, err)
	case file != "":
		return fmt.Errorf("kept %s: it still holds %s", dir, file)
	}
	return os.RemoveAll(dir)
}

// stopProcesses ends the processes whose working folder is dir or inside it.
func stopProcesses(ctx context.Context, dir string) {
	pids, _ := processesIn(ctx, dir)
	for _, pid := range pids {
		syscall.Kill(pid, syscall.SIGTERM) //nolint:errcheck // already gone is fine
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		syscall.Kill(pid, syscall.SIGKILL) //nolint:errcheck // ignores SIGTERM: a watcher would recreate the folder
	}
}

// processesIn lists pids whose working folder is dir or under it, from
// /proc on Linux, else from lsof. The second return reports whether the scan
// was conclusive: false when neither /proc nor lsof could enumerate
// processes, so callers fail closed instead of assuming no children.
func processesIn(ctx context.Context, dir string) ([]int, bool) {
	dir = filepath.Clean(dir)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	in := func(cwd string) bool { return cwd == dir || strings.HasPrefix(cwd, dir+string(filepath.Separator)) }
	self := os.Getpid()
	var pids []int
	if entries, err := os.ReadDir("/proc"); err == nil {
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid == self {
				continue
			}
			if cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd")); err == nil && in(cwd) {
				pids = append(pids, pid)
			}
		}
		return pids, true
	}
	return lsofIn(ctx, dir, self, in)
}

// lsofIn is processesIn's fallback where /proc does not exist. lsof exits 1
// when some process can't be read: its output still counts. The scan is
// inconclusive only when lsof itself could not run.
func lsofIn(ctx context.Context, dir string, self int, in func(string) bool) ([]int, bool) {
	out, err := spawn(ctx, "", "lsof", "-a", "-d", "cwd", "-Fpn").Output()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return nil, false // lsof could not run: nothing was enumerated
	}
	var pids []int
	pid := 0
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid > 0 && pid != self && in(line[1:]):
			pids = append(pids, pid)
		}
	}
	return pids, true
}
