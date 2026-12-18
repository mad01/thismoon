package atomicfile

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// assertEntries fails unless dir holds exactly the named entries, so a stray
// temp file shows up.
func assertEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s holds %v, want %v", dir, got, want)
	}
}

func TestWriteSetsContentAndMode(t *testing.T) {
	for _, perm := range []fs.FileMode{0o600, 0o644} {
		dir := t.TempDir()
		path := filepath.Join(dir, "file.json")
		if err := os.WriteFile(path, []byte("old"), 0o666); err != nil {
			t.Fatal(err)
		}
		if err := Write(path, []byte("new"), perm); err != nil {
			t.Fatalf("Write: %v", err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != perm {
			t.Errorf("mode = %v, want %v", got, perm)
		}
		if data, _ := os.ReadFile(path); string(data) != "new" {
			t.Errorf("content = %q, want new", data)
		}
		assertEntries(t, dir, "file.json")
	}
}

func TestWriteReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "file.json")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), 0o644); err != nil {
		t.Fatalf("Write: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("%s is %v, want a regular file", path, info.Mode().Type())
	}
	if data, _ := os.ReadFile(target); string(data) != "keep" {
		t.Errorf("symlink target = %q, want it untouched", data)
	}
	assertEntries(t, dir, "file.json", "target")
}

// swapRounds is how many writes TestWriteNeverFollowsASwappedTempFile races.
// The swap lands while the temp file syncs, which takes milliseconds, so a
// writer that names the temp file again loses within the first few rounds.
const swapRounds = 100

// TestWriteNeverFollowsASwappedTempFile replaces each temp file Write makes
// with a symlink to a private file while Write runs, as a user who owns the
// directory can do to the root daemon. Write reaches the temp file only
// through its descriptor and the directory handle, so the private file keeps
// its mode and content wherever the swap lands.
func TestWriteNeverFollowsASwappedTempFile(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "file.json")

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { swapTempFiles(dir, ".file.json.", secret, done) })
	for range swapRounds {
		// A swap can fail a write; only what happens to the private file counts.
		_ = Write(path, []byte("new"), 0o644)
	}
	close(done)
	wg.Wait()

	info, err := os.Stat(secret)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("private file mode = %v, want 0600: Write followed a swapped temp file", got)
	}
	if data, _ := os.ReadFile(secret); string(data) != "secret" {
		t.Errorf("private file content = %q, want it untouched", data)
	}
}

// swapTempFiles replaces every entry in dir whose name starts with prefix by a
// symlink to target, until done closes.
func swapTempFiles(dir, prefix, target string, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		default:
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), prefix) || e.Type()&fs.ModeSymlink != 0 {
				continue
			}
			name := filepath.Join(dir, e.Name())
			_ = os.Remove(name)
			_ = os.Symlink(target, name)
		}
	}
}

// A directory at path makes the rename fail, even as root.
func TestWriteFailureLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), 0o644); err == nil {
		t.Fatal("Write over a directory succeeded, want an error")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Errorf("path changed: %v, %v", info, err)
	}
	assertEntries(t, dir, "file.json")
}
