package act

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPanelStepOnlyWhereScriptExists(t *testing.T) {
	dir := t.TempDir()
	if got := panelStep(dir); got != "" {
		t.Fatalf("no script, want empty rule, got %q", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "panel-shot.sh"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := panelStep(dir); !strings.Contains(got, "scripts/panel-shot.sh") {
		t.Fatalf("want the rule, got %q", got)
	}
}
