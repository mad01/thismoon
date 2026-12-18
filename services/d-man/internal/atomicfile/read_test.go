package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// ReadRegular reads a regular file mayRead allows, refuses a symlink and a
// FIFO as ErrNotRegular, and returns mayRead's own refusal.
func TestReadRegular(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "game.js"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("game.js", filepath.Join(dir, "near.js")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.js"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	allow := func(_, _ fs.FileInfo) error { return nil }
	errRefused := errors.New("refused")
	refuse := func(_, _ fs.FileInfo) error { return errRefused }

	tests := []struct {
		what    string
		file    string
		mayRead func(file, folder fs.FileInfo) error
		want    error
	}{
		{"allowed regular file", "game.js", allow, nil},
		{"caller refuses", "game.js", refuse, errRefused},
		{"symlink", "near.js", allow, ErrNotRegular},
		{"fifo", "pipe.js", allow, ErrNotRegular},
	}
	for _, tt := range tests {
		t.Run(tt.what, func(t *testing.T) {
			b, err := ReadRegular(root, tt.file, tt.mayRead)
			if !errors.Is(err, tt.want) {
				t.Fatalf("ReadRegular = %v, want %v", err, tt.want)
			}
			if tt.want == nil && string(b) != "ok" {
				t.Errorf("read %q, want %q", b, "ok")
			}
		})
	}
}
