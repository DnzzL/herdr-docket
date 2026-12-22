package cli

import (
	"testing"
	"time"

	"github.com/DnzzL/herdr-docket/internal/config"
	"github.com/DnzzL/herdr-docket/internal/task"
)

func testConfig() config.Config {
	c := config.Default()
	c.Watchdog.StallAfter = "15m"
	c.WorkerTimeout = "2h"
	c.Review.Timeout = "30m"
	return c
}

func TestStallDecision(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	nowStr := now.UTC().Format(time.RFC3339)
	tenMinAgo := now.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	twentyMinAgo := now.Add(-20 * time.Minute).UTC().Format(time.RFC3339)
	thirtyMinAgo := now.Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	threeHourAgo := now.Add(-3 * time.Hour).UTC().Format(time.RFC3339)

	// A signature encodes: state\x00agentState\x00head\x00statusHash\x00childCount\x00statusHash
	sig := func(state task.State, agent string) string {
		return string(state) + "\x00" + agent + "\x00abc123\x00deadbeef\x000\x00cafe"
	}

	tests := []struct {
		name        string
		task        task.Task
		sig         string
		hasChildren bool
		cfg         config.Config
		want        watchDecision
	}{
		{
			name: "first observation sets session tracking",
			task: task.Task{State: task.Running},
			sig:  sig(task.Running, "working"),
			want: watchDecision{sessionStart: nowStr, lastProgress: nowStr, watchSig: sig(task.Running, "working")},
		},
		{
			name: "state transition resets session",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: tenMinAgo,
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Review, "working"),
			want: watchDecision{sessionStart: nowStr, lastProgress: nowStr, watchSig: sig(task.Review, "working")},
		},
		{
			name: "signature change is progress, clears idle",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: twentyMinAgo,
				LastProgress: twentyMinAgo,
				Idle:         true,
				IdleSince:    twentyMinAgo,
			},
			sig:  sig(task.Running, "idle"),
			want: watchDecision{lastProgress: nowStr, watchSig: sig(task.Running, "idle"), clearIdle: true},
		},
		{
			name: "no progress, within stall threshold: no flag",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: twentyMinAgo,
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Running, "working"),
			want: watchDecision{},
		},
		{
			name: "no progress, past stall threshold, no children: flagged stall",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: twentyMinAgo,
			},
			sig:  sig(task.Running, "working"),
			want: watchDecision{flag: true, reason: "stall"},
		},
		{
			name: "no progress, past stall threshold, but children running: not stalled",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: twentyMinAgo,
			},
			sig:         sig(task.Running, "working"),
			hasChildren: true,
			want:        watchDecision{},
		},
		{
			name: "already flagged idle: no duplicate flag",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: twentyMinAgo,
				Idle:         true,
				IdleSince:    twentyMinAgo,
			},
			sig:  sig(task.Running, "working"),
			want: watchDecision{},
		},
		{
			name: "worker timeout exceeded: flagged timeout",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: threeHourAgo,
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Running, "working"),
			want: watchDecision{flag: true, reason: "timeout"},
		},
		{
			name: "review timeout exceeded: flagged timeout",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Review, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Review, "working"),
			want: watchDecision{flag: true, reason: "timeout"},
		},
		{
			name: "review within timeout: no flag",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Review, "working"),
				SessionStart: tenMinAgo,
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Review, "working"),
			want: watchDecision{},
		},
		{
			name: "stalled review with auto_restart: flag and restart",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Review, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: twentyMinAgo,
			},
			sig: sig(task.Review, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.Watchdog.AutoRestart = true
				c.Review.Timeout = "1h" // prevent timeout from firing
				return c
			}(),
			want: watchDecision{flag: true, reason: "stall", restart: true},
		},
		{
			name: "stalled review without auto_restart: flag only",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Review, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: twentyMinAgo,
			},
			sig: sig(task.Review, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.Review.Timeout = "1h" // prevent timeout from firing
				return c
			}(),
			want: watchDecision{flag: true, reason: "stall"},
		},
		{
			name: "stalled worker never auto-restarts",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: thirtyMinAgo,
				LastProgress: twentyMinAgo,
			},
			sig: sig(task.Running, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.Watchdog.AutoRestart = true
				return c
			}(),
			want: watchDecision{flag: true, reason: "stall"},
		},
		{
			name: "configurable stall_after: 5m threshold fires at 6m",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: twentyMinAgo,
				LastProgress: now.Add(-6 * time.Minute).UTC().Format(time.RFC3339),
			},
			sig: sig(task.Running, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.Watchdog.StallAfter = "5m"
				return c
			}(),
			want: watchDecision{flag: true, reason: "stall"},
		},
		{
			name: "configurable stall_after: 5m threshold does not fire at 4m",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: twentyMinAgo,
				LastProgress: now.Add(-4 * time.Minute).UTC().Format(time.RFC3339),
			},
			sig: sig(task.Running, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.Watchdog.StallAfter = "5m"
				return c
			}(),
			want: watchDecision{},
		},
		{
			name: "configurable worker.timeout: 1h fires at 1h1m",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: now.Add(-61 * time.Minute).UTC().Format(time.RFC3339),
				LastProgress: tenMinAgo,
			},
			sig: sig(task.Running, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.WorkerTimeout = "1h"
				return c
			}(),
			want: watchDecision{flag: true, reason: "timeout"},
		},
		{
			name: "configurable review.timeout: 10m fires at 11m",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Review, "working"),
				SessionStart: now.Add(-11 * time.Minute).UTC().Format(time.RFC3339),
				LastProgress: tenMinAgo,
			},
			sig: sig(task.Review, "working"),
			cfg: func() config.Config {
				c := testConfig()
				c.Review.Timeout = "10m"
				return c
			}(),
			want: watchDecision{flag: true, reason: "timeout"},
		},
		{
			name: "status update mid-session keeps the session budget",
			task: task.Task{
				State:        task.Running,
				SessionStart: tenMinAgo,
				// WatchSig and LastProgress cleared by SetStatus.
			},
			sig:  sig(task.Running, "working"),
			want: watchDecision{lastProgress: nowStr, watchSig: sig(task.Running, "working")},
		},
		{
			name: "progress past worker timeout: flagged timeout",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: threeHourAgo,
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Running, "idle"), // progress: the agent state changed
			want: watchDecision{flag: true, reason: "timeout"},
		},
		{
			name: "progress past review timeout: flagged timeout",
			task: task.Task{
				State:        task.Review,
				WatchSig:     sig(task.Review, "working"),
				SessionStart: now.Add(-31 * time.Minute).UTC().Format(time.RFC3339),
				LastProgress: tenMinAgo,
			},
			sig:  sig(task.Review, "idle"),
			want: watchDecision{flag: true, reason: "timeout"},
		},
		{
			name: "timeout flag latches across progress",
			task: task.Task{
				State:        task.Running,
				WatchSig:     sig(task.Running, "working"),
				SessionStart: threeHourAgo,
				LastProgress: tenMinAgo,
				Idle:         true,
				IdleSince:    tenMinAgo,
			},
			sig:  sig(task.Running, "idle"),
			want: watchDecision{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg
			if cfg.WorkerTimeout == "" {
				cfg = testConfig()
			}
			got := stallDecision(tt.task, tt.sig, tt.hasChildren, cfg, now)
			if got.sessionStart != tt.want.sessionStart {
				t.Errorf("sessionStart: got %q, want %q", got.sessionStart, tt.want.sessionStart)
			}
			if got.lastProgress != tt.want.lastProgress {
				t.Errorf("lastProgress: got %q, want %q", got.lastProgress, tt.want.lastProgress)
			}
			if got.watchSig != tt.want.watchSig {
				t.Errorf("watchSig: got %q, want %q", got.watchSig, tt.want.watchSig)
			}
			if got.clearIdle != tt.want.clearIdle {
				t.Errorf("clearIdle: got %v, want %v", got.clearIdle, tt.want.clearIdle)
			}
			if got.flag != tt.want.flag {
				t.Errorf("flag: got %v, want %v", got.flag, tt.want.flag)
			}
			if got.reason != tt.want.reason {
				t.Errorf("reason: got %q, want %q", got.reason, tt.want.reason)
			}
			if got.restart != tt.want.restart {
				t.Errorf("restart: got %v, want %v", got.restart, tt.want.restart)
			}
		})
	}
}
