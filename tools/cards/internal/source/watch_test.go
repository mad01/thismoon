package source

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"
)

func TestChangeWatchChanged(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file") // does not exist yet
	w, err := watchChanges([]string{file, folder + "/"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.close)

	cases := []struct {
		name string
		op   fsnotify.Op
		want bool
	}{
		{file, fsnotify.Write, true},
		{file, fsnotify.Create, true},
		{file, fsnotify.Remove, true},
		{file, fsnotify.Rename, true},
		{file, fsnotify.Chmod, false},
		{filepath.Join(dir, "other"), fsnotify.Create, false},
		{filepath.Join(dir, "other"), fsnotify.Write, false},
		{filepath.Join(folder, "x"), fsnotify.Write, true},
		{filepath.Join(folder, "x"), fsnotify.Chmod, false},
		{filepath.Join(folder, "sub", "x"), fsnotify.Write, false},
		{folder, fsnotify.Remove, true},
	}
	for _, tc := range cases {
		if got := w.changed(fsnotify.Event{Name: tc.name, Op: tc.op}); got != tc.want {
			t.Errorf("changed(%s %s) = %v, want %v", tc.op, tc.name, got, tc.want)
		}
	}
}
