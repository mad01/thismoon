package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/config/configtest"
)

func TestWebConfigMissingFile(t *testing.T) {
	configtest.Isolate(t, t.TempDir())

	cfg, err := webConfig()
	if err != nil {
		t.Fatalf("webConfig with no config file: %v, want nil error", err)
	}
	if len(cfg.Dirs) != 0 {
		t.Errorf("got %d dirs, want 0", len(cfg.Dirs))
	}
}

func TestWebConfigMalformedFile(t *testing.T) {
	home := t.TempDir()
	configtest.Isolate(t, home)

	dir := filepath.Join(home, ".config", "csl")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("dirs: ["), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := webConfig(); err == nil {
		t.Fatal("webConfig with malformed config: nil error, want parse error")
	}
}
