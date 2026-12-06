package cli

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckPrintsTheSummaryFirst runs check on cases that warn, with stdout
// and stderr written to one buffer the way `ralph doctor` reads them, and
// wants the summary on the first line and the warning after it.
func TestCheckPrintsTheSummaryFirst(t *testing.T) {
	t.Run("settings", func(t *testing.T) {
		home := setupHome(t, filepath.Join(casesDir, "overlay-broken"), "")
		cfg := filepath.Join(home, "agent-sync.yaml")
		writeFile(t, cfg, "settings:\n  template: "+filepath.Join(home, "template.json")+"\n")
		var out bytes.Buffer
		code := Main([]string{"--config", cfg, "settings", "check"}, &out, &out)
		wantSummaryFirst(t, code, out.String(),
			"drift: 1 key differs from template", "warning: skipping")
	})
	t.Run("mcp", func(t *testing.T) {
		bin := mcpFakeBin(t)
		home := mcpSetupHome(t, filepath.Join(mcpCasesDir, "overlays"), mcpCase{}, "")
		t.Setenv("PATH", bin+":/usr/bin:/bin")
		cfg := filepath.Join(home, "agent-sync.yaml")
		writeFile(t, cfg, fmt.Sprintf("mcp:\n  servers: %s\n", filepath.Join(home, mcpServersRel)))
		var out bytes.Buffer
		code := Main([]string{"--config", cfg, "mcp", "check"}, &out, &out)
		wantSummaryFirst(t, code, out.String(),
			"drift: 3 MCP servers to add", "warning: 10-extra.json overrides server")
	})
}

// wantSummaryFirst fails unless check exited with drift, its first line
// starts with summary, and warning shows up below it.
func wantSummaryFirst(t *testing.T, code int, out, summary, warning string) {
	t.Helper()
	first, rest, _ := strings.Cut(out, "\n")
	if code != 1 || !strings.HasPrefix(first, summary) || !strings.Contains(rest, warning) {
		t.Errorf("check = %d, output:\n%s\nwant exit 1, the first line starting %q, "+
			"and %q below it", code, out, summary, warning)
	}
}
