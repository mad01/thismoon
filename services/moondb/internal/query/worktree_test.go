package query

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestSymlinkedFile pins that a link is read only while it stays inside the
// worktree, whether the link is the file or a directory above it.
func TestSymlinkedFile(t *testing.T) {
	const secret, inside = "token = outside", "x := inside()"
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.txt"), secret+"\n")
	dir, _ := gitRepo(t)
	writeFile(t, filepath.Join(dir, "real.go"), inside+"\n")
	for link, target := range map[string]string{
		"in.go":    "real.go",
		"out.go":   filepath.Join(outside, "secret.txt"),
		"out-dir":  outside,
		"gone.txt": "missing.txt",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixture(t)
	f.seed(edit("e1", 1, dir, "a.go"))

	tests := []struct {
		path string
		want string // the first line's text, "" when the file is refused
	}{
		{"in.go", inside},
		{"out.go", ""},
		{"out-dir/secret.txt", ""},
		{"gone.txt", ""},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			ctx := context.Background()
			why, err := f.svc.Why(ctx, WhyRequest{Worktree: dir, Path: tc.path, Line: 1})
			if err != nil {
				t.Fatal(err)
			}
			if why.Text != tc.want {
				t.Errorf("Why text = %q, want %q", why.Text, tc.want)
			}
			res, err := f.svc.Annotate(ctx, AnnotateRequest{Worktree: dir, Path: tc.path})
			if tc.want == "" {
				if !errors.Is(err, ErrInvalidRequest) {
					t.Errorf("Annotate = %+v, %v, want ErrInvalidRequest", res.Lines, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Lines[0].Text; got != tc.want {
				t.Errorf("Annotate text = %q, want %q", got, tc.want)
			}
		})
	}
}
