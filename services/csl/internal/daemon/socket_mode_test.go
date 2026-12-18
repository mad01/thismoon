package daemon

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestSocketMode: under a umask that masks nothing, the daemon's socket is
// its owner's alone (0600) and so is the directory that holds it (0700),
// whether Serve creates that directory or finds it with a wider mode, as
// on an install from before the daemon set either.
func TestSocketMode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
	}{
		{name: "new", existing: false},
		{name: "existing", existing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			openUmask(t)
			dir := filepath.Join(t.TempDir(), "state")
			if tc.existing {
				if err := os.Mkdir(dir, 0o777); err != nil {
					t.Fatal(err)
				}
			}
			socketPath := filepath.Join(dir, "d.sock")

			startServerAt(t, socketPath, time.Minute)

			wantMode(t, socketPath, 0o600)
			wantMode(t, dir, 0o700)
		})
	}
}

// TestWritePIDMode: WritePID creates the directory it writes into for its
// owner alone, under a umask that masks nothing.
func TestWritePIDMode(t *testing.T) {
	openUmask(t)
	dir := filepath.Join(t.TempDir(), "state")
	if err := WritePID(filepath.Join(dir, "d.pid")); err != nil {
		t.Fatalf("WritePID: %v", err)
	}
	wantMode(t, dir, 0o700)
}

// openUmask sets the process umask to 0 for the rest of the test, so a
// mode the code leaves to the umask comes out wide open.
func openUmask(t *testing.T) {
	t.Helper()
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
}

// wantMode fails the test when the permission bits of path are not want.
func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s has mode %04o, want %04o", filepath.Base(path), got, want)
	}
}
