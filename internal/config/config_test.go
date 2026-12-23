package config

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

// The built-in notify.command must match the platform: osascript on darwin
// (byte-identical to the previous hardcoded default), notify-send with gdbus
// fallback on linux, empty (no-op) elsewhere.
func TestDefaultNotifyCommandByGOOS(t *testing.T) {
	const darwinWant = `osascript -e 'display notification (system attribute "DOCKET_MSG") with title (system attribute "DOCKET_TITLE")'`
	cases := []struct {
		goos     string
		want     string
		contains []string // substrings the command must hold, when want is ""
	}{
		{goos: "darwin", want: darwinWant},
		{goos: "linux", contains: []string{"notify-send", "gdbus", "org.freedesktop.Notifications", "$DOCKET_TITLE", "$DOCKET_MSG"}},
		{goos: "freebsd", want: ""},
		{goos: "windows", want: ""},
		{goos: "plan9", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.goos, func(t *testing.T) {
			got := defaultNotifyCommand(tc.goos)
			if tc.want != "" {
				if got != tc.want {
					t.Fatalf("defaultNotifyCommand(%q) = %q, want %q", tc.goos, got, tc.want)
				}
				return
			}
			if len(tc.contains) == 0 {
				if got != "" {
					t.Fatalf("defaultNotifyCommand(%q) = %q, want empty (no-op)", tc.goos, got)
				}
				return
			}
			for _, sub := range tc.contains {
				if !strings.Contains(got, sub) {
					t.Fatalf("defaultNotifyCommand(%q) = %q, missing %q", tc.goos, got, sub)
				}
			}
		})
	}
}

// The darwin default must stay byte-identical to what shipped before: a
// user with an existing config expects the same command text.
func TestDefaultNotifyCommandDarwinByteIdentical(t *testing.T) {
	const want = `osascript -e 'display notification (system attribute "DOCKET_MSG") with title (system attribute "DOCKET_TITLE")'`
	if got := defaultNotifyCommand("darwin"); got != want {
		t.Fatalf("darwin default changed: got %q, want %q", got, want)
	}
}

// An explicit [notify] command in the config file overrides the built-in
// default for the platform.
func TestNotifyCommandOverrideWins(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.toml"
	content := `[notify]
command = "echo custom-notify"
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Notify.Command != "echo custom-notify" {
		t.Fatalf("Notify.Command = %q, want %q (override must win over default)", c.Notify.Command, "echo custom-notify")
	}
}

// With no config file, Load returns the platform default.
func TestLoadNoFileUsesPlatformDefault(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir+"/nonexistent.toml", dir)
	if err != nil {
		t.Fatal(err)
	}
	want := defaultNotifyCommand(runtime.GOOS)
	if c.Notify.Command != want {
		t.Fatalf("Notify.Command = %q, want platform default %q", c.Notify.Command, want)
	}
}
