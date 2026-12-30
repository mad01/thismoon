// Package repocheck holds the tests that gate this repo as a whole: the
// pointers to its decision records, and private tracker IDs in the text a
// reader sees. The checks live in moon-kit, so every repo runs the same ones.
package repocheck

import (
	"fmt"
	"io/fs"
	"os"
	"testing"

	"github.com/mad01/moon-kit/adrcheck"
	"github.com/mad01/moon-kit/ticketcheck"
)

// repoRoot is the repo this package sits in: two levels up from its folder.
const repoRoot = "../.."

// TestRecordPointers fails on a pointer with no record behind it and on a
// record nothing points at.
func TestRecordPointers(t *testing.T) {
	report(t, adrcheck.Check)
}

// TestNoTrackerIDs fails on a private tracker ID in a Go comment or a
// markdown file.
func TestNoTrackerIDs(t *testing.T) {
	report(t, ticketcheck.Check)
}

// report runs check on the repo and fails the test once for each problem.
func report[P fmt.Stringer](t *testing.T, check func(fs.FS) ([]P, error)) {
	t.Helper()
	problems, err := check(os.DirFS(repoRoot))
	if err != nil {
		t.Fatalf("checking %s: %v", repoRoot, err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}
