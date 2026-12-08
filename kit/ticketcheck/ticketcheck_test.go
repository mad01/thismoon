package ticketcheck

import (
	"os"
	"slices"
	"testing"
	"testing/fstest"
)

const repoRoot = "../.."

// TestRepoHasNoTrackerIDs is the check itself: a pull request that adds a
// private tracker ID to a comment or a doc fails here.
func TestRepoHasNoTrackerIDs(t *testing.T) {
	problems, err := Check(os.DirFS(repoRoot))
	if err != nil {
		t.Fatalf("checking %s: %v", repoRoot, err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestCheck(t *testing.T) {
	// Built from two parts, so this file holds no ID of its own.
	const id = "MAD" + "-123"
	goFile := "package a\n\n// see " + id + "\nvar key = \"" + id + "\"\n\n/* one\n" + id + " */\n"
	fsys := fstest.MapFS{
		"a/a.go":                {Data: []byte(goFile)},
		"docs/note.md":          {Data: []byte("# Note\n\nDone in " + id + ".\n")},
		"docs/UPGRADING.md":     {Data: []byte(id)},
		"tools/x/CHANGELOG.md":  {Data: []byte(id)},
		"tools/x/evals/case.md": {Data: []byte(id)},
		"a/testdata/in.go":      {Data: []byte("// " + id)},
		"web/app.ts":            {Data: []byte("// " + id)},
		"wt/.git":               {Data: []byte("gitdir: elsewhere")},
		"wt/b.md":               {Data: []byte(id)},
	}
	problems, err := Check(fsys)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range problems {
		got = append(got, p.String())
	}
	msg := ": private tracker ID " + id + ": say what it stood for, or name the public pull request"
	want := []string{"a/a.go:3" + msg, "a/a.go:7" + msg, "docs/note.md:3" + msg}
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n got %q\nwant %q", got, want)
	}
}
