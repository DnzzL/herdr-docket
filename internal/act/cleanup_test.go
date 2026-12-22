package act

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// clearDir removes what an accepted task's worktree left behind, and only
// when no file is left in it: any file keeps the whole folder.
func TestClearDirRemovesOnlyFolderTreesWithoutFiles(t *testing.T) {
	for _, tc := range []struct {
		name    string
		make    func(dir string)
		gone    bool
		wantErr bool
	}{
		{"absent", func(dir string) { os.RemoveAll(dir) }, true, false},
		{"empty", func(string) {}, true, false},
		{"empty folders inside", func(dir string) { os.MkdirAll(filepath.Join(dir, "src", "lib"), 0o755) }, true, false},
		{"a file deep inside", func(dir string) {
			os.MkdirAll(filepath.Join(dir, "src"), 0o755)
			os.WriteFile(filepath.Join(dir, "src", "notes.md"), []byte("x"), 0o644)
		}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "wt")
			os.MkdirAll(dir, 0o755)
			tc.make(dir)
			err := clearDir(dir)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, want error %v", err, tc.wantErr)
			}
			if _, statErr := os.Stat(dir); os.IsNotExist(statErr) != tc.gone {
				t.Fatalf("folder gone %v, want %v", os.IsNotExist(statErr), tc.gone)
			}
		})
	}
}

// A dev server a worker left running would recreate the folder after accept.
func TestStopProcessesEndsOnlyThoseRunningInTheFolder(t *testing.T) {
	root := t.TempDir()
	in, out := filepath.Join(root, "wt"), filepath.Join(root, "wt-other") // a shared prefix must not match
	os.MkdirAll(filepath.Join(in, "src"), 0o755)
	os.MkdirAll(out, 0o755)
	start := func(dir string) *exec.Cmd {
		c := exec.Command("sleep", "60")
		c.Dir = dir
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill() }) // ended()'s goroutine is the only Wait
		return c
	}
	inside, deeper, outside := start(in), start(filepath.Join(in, "src")), start(out)

	stopProcesses(context.Background(), in)

	for _, c := range []*exec.Cmd{inside, deeper} {
		if !ended(c) {
			t.Errorf("pid %d in the folder still runs", c.Process.Pid)
		}
	}
	if ended(outside) {
		t.Error("a process outside the folder was stopped")
	}
}

func ended(c *exec.Cmd) bool {
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(3 * time.Second):
		return false
	}
}

// An inconclusive process scan fails closed: unknown means maybe children,
// so the watchdog never flags — let alone kills — on a failed scan.
func TestChildrenPresentFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pids       []int
		conclusive bool
		want       bool
	}{
		{"conclusive, children running", []int{4, 2}, true, true},
		{"conclusive, no children", nil, true, false},
		{"inconclusive scan fails closed", nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := childrenPresent(tc.pids, tc.conclusive); got != tc.want {
				t.Errorf("childrenPresent(%v, %v) = %v, want %v", tc.pids, tc.conclusive, got, tc.want)
			}
		})
	}
}

// Without lsof on PATH the fallback scan is inconclusive, not empty.
func TestLsofInInconclusiveWithoutLsof(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, conclusive := lsofIn(context.Background(), t.TempDir(), os.Getpid(), func(string) bool { return true })
	if conclusive {
		t.Fatal("a scan without lsof must be inconclusive")
	}
}

// lsof exits 1 when some process cannot be read: its output still counts.
func TestLsofInOutputCountsDespiteExit1(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "lsof"), []byte("#!/bin/sh\necho p999\necho n/work/x\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	in := func(cwd string) bool { return cwd == "/work/x" }
	pids, conclusive := lsofIn(context.Background(), "/work/x", os.Getpid(), in)
	if !conclusive {
		t.Fatal("lsof output must be conclusive even when it exits 1")
	}
	if len(pids) != 1 || pids[0] != 999 {
		t.Fatalf("pids %v, want [999]", pids)
	}
}
