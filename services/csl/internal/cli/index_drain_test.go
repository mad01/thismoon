package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReleaseClaimWarnsWhenRemoveFails pins that a claimed queue file that
// cannot be removed is reported. drainQueue releases through it on both its
// paths, the one that indexed repos and the one that found none valid.
func TestReleaseClaimWarnsWhenRemoveFails(t *testing.T) {
	// A non-empty directory at the claimed path makes the remove fail.
	claimed := filepath.Join(t.TempDir(), "queue.claimed.1")
	if err := os.MkdirAll(filepath.Join(claimed, "entry"), 0o755); err != nil {
		t.Fatal(err)
	}

	var w bytes.Buffer
	releaseClaim(&w, claimed)

	if want := "warning: remove claimed file " + claimed; !strings.Contains(w.String(), want) {
		t.Errorf("releaseClaim wrote %q, want a line with %q", w.String(), want)
	}
}
