package history

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// addedLineLog walks dir and returns each added line as
// "<subject> <path>:<line> <text>", plus each skip as
// "<subject> skip <path>: <reason>".
func addedLineLog(t *testing.T, dir string) []string {
	t.Helper()
	var got []string
	v := Visitor{
		OnAddedLine: func(c Commit, path string, n int, line string) error {
			got = append(got, fmt.Sprintf("%s %s:%d %s", c.Subject, path, n, line))
			return nil
		},
		OnSkip: func(c Commit, path, reason string) error {
			got = append(got, fmt.Sprintf("%s skip %s: %s", c.Subject, path, reason))
			return nil
		},
	}
	if err := Walk(dir, "main", v); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	return got
}

func commitAll(t *testing.T, dir, subject string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", subject)
}

func writeBytes(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func replaceWith(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, name, content)
}

// TestWalkReadsTextGitShowsAsBinary: a -diff or binary attribute makes git
// log print "Binary files differ" for a text file, so its lines never reach
// a hunk. The walk reads such a blob and visits its added lines with their
// numbers, for an added, modified, renamed and type-changed file, and for a
// file that was binary before. A file binary by content adds nothing.
func TestWalkReadsTextGitShowsAsBinary(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, ".gitattributes", "*.txt -diff\n*.dat binary\n")
	writeFile(t, dir, "notes.txt", "alpha\nbeta\n")
	writeBytes(t, dir, "real.dat", []byte("\x00\x01binary-line\n"))
	if err := os.Symlink("target", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, dir, "c1")

	writeFile(t, dir, "notes.txt", "alpha\nadded-two\nbeta\nadded-four\n")
	commitAll(t, dir, "c2")

	if err := os.MkdirAll(filepath.Join(dir, "archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "mv", "notes.txt", "archive/notes-old.txt")
	writeFile(t, dir, "archive/notes-old.txt", "alpha\nadded-two\nbeta\nadded-four\nadded-five\n")
	commitAll(t, dir, "c3")

	writeFile(t, dir, "real.dat", "now-text\n")
	replaceWith(t, dir, "link.txt", "linked-text\n")
	commitAll(t, dir, "c4")

	want := []string{
		"c1 .gitattributes:1 *.txt -diff",
		"c1 .gitattributes:2 *.dat binary",
		// A symlink's blob is its link text.
		"c1 link.txt:1 target",
		"c1 notes.txt:1 alpha",
		"c1 notes.txt:2 beta",
		"c2 notes.txt:2 added-two",
		"c2 notes.txt:4 added-four",
		"c3 archive/notes-old.txt:5 added-five",
		"c4 link.txt:1 linked-text",
		"c4 real.dat:1 now-text",
	}
	if got := addedLineLog(t, dir); !slices.Equal(got, want) {
		t.Errorf("added lines:\n got %q\nwant %q", got, want)
	}
}

// TestWalkSkipsLargeTextGitShowsAsBinary: text git shows as binary over
// maxFileBytes is reported through OnSkip, not read, as the staged guard
// does. A binary blob past restartBytes stops cat-file, and the next blob
// is read from a new one.
func TestWalkSkipsLargeTextGitShowsAsBinary(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, ".gitattributes", "*.txt -diff\n")
	writeFile(t, dir, "big.txt", strings.Repeat("a", maxFileBytes)+"\nbig-tail\n")
	huge := make([]byte, restartBytes+sniffBytes*2)
	copy(huge[sniffBytes:], "huge-binary\n")
	writeBytes(t, dir, "huge.bin", huge)
	commitAll(t, dir, "c1")

	writeFile(t, dir, "small.txt", "after-restart\n")
	commitAll(t, dir, "c2")

	reason := fmt.Sprintf("text git diffs as binary, exceeds %d bytes", maxFileBytes)
	want := []string{
		".gitattributes:1 *.txt -diff",
		"skip big.txt: " + reason,
		"small.txt:1 after-restart",
	}
	got := addedLineLog(t, dir)
	for i := range got {
		_, got[i], _ = strings.Cut(got[i], " ")
	}
	if !slices.Equal(got, want) {
		t.Errorf("walk events:\n got %q\nwant %q", got, want)
	}
}

// TestWalkFailsOnMissingBlob: a blob git shows as binary that cat-file
// cannot find fails the walk instead of passing unread.
func TestWalkFailsOnMissingBlob(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, ".gitattributes", "*.txt -diff\n")
	writeFile(t, dir, "notes.txt", "alpha\n")
	commitAll(t, dir, "c1")
	writeFile(t, dir, "notes.txt", "alpha\nbeta\n")
	commitAll(t, dir, "c2")

	// git prints "Binary files differ" for a modified -diff file without
	// reading either blob, so only the walk notices the missing one.
	id := git(t, dir, "rev-parse", "HEAD:notes.txt")
	if err := os.Remove(filepath.Join(dir, ".git", "objects", id[:2], id[2:])); err != nil {
		t.Fatal(err)
	}

	err := Walk(dir, "main", Visitor{
		OnAddedLine: func(Commit, string, int, string) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("Walk error = %v, want one naming blob %s", err, id)
	}
}

// TestWalkStopsGitOnCallbackError: a callback error ends the walk at once.
// git log may still be blocked writing the rest of a large history to the
// pipe, so the walk must stop it rather than wait for it.
func TestWalkStopsGitOnCallbackError(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	var b strings.Builder
	for i := range 50000 {
		fmt.Fprintf(&b, "line-%05d\n", i)
	}
	writeFile(t, dir, "many.txt", b.String())
	commitAll(t, dir, "c1")

	stop := errors.New("stop")
	done := make(chan error, 1)
	go func() {
		done <- Walk(dir, "main", Visitor{
			OnAddedLine: func(Commit, string, int, string) error { return stop },
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, stop) {
			t.Fatalf("Walk error = %v, want the callback's error", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Walk did not return after the callback failed")
	}
}
