package history

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestRemoveFastImportCrashFiles pins that the crash dumps git fast-import
// leaves behind, which hold unredacted input, are removed even when the
// repo path holds a glob character, and that nothing else in the git dir is.
func TestRemoveFastImportCrashFiles(t *testing.T) {
	for _, name := range []string{"repo", "repo[", "repo[1]"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), name)
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			git(t, dir, "init", "-q", "-b", "main")
			gitDir := filepath.Join(dir, ".git")
			crash := filepath.Join(gitDir, "fast_import_crash_4242")
			writeFile(t, gitDir, filepath.Base(crash), "unredacted stream\n")

			if err := removeFastImportCrashFiles(dir); err != nil {
				t.Fatalf("removeFastImportCrashFiles() error = %v", err)
			}
			if _, err := os.Stat(crash); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("crash dump still present (stat err = %v)", err)
			}
			if _, err := os.Stat(filepath.Join(gitDir, "HEAD")); err != nil {
				t.Errorf("HEAD removed with the crash dumps: %v", err)
			}
		})
	}
}

// TestRemoveFastImportCrashFiles_reportsUnresolvedGitDir: when the git dir
// cannot be found, the dumps may still be on disk, so the caller is told.
func TestRemoveFastImportCrashFiles_reportsUnresolvedGitDir(t *testing.T) {
	if err := removeFastImportCrashFiles(t.TempDir()); err == nil {
		t.Error("removeFastImportCrashFiles() on a non-repo dir: err = nil, want an error")
	}
}
