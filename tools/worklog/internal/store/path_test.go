package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateKey(t *testing.T) {
	cases := []struct {
		key string
		ok  bool
	}{
		{"ABC-1234", true},
		{"webkit-theme", true},
		{"v1.2-notes", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../x", false},
		{"a/../../b", false},
		{"/etc/escape", false},
		{"a/b", false},
		{".git", false},
	}
	for _, c := range cases {
		err := ValidateKey(c.key)
		if c.ok && err != nil {
			t.Errorf("ValidateKey(%q) = %v, want nil", c.key, err)
		}
		if !c.ok && !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateKey(%q) = %v, want ErrInvalidName", c.key, err)
		}
	}
}

func TestValidateRepo(t *testing.T) {
	cases := []struct {
		repo string
		ok   bool
	}{
		{"dotfiles", true},
		{"my.repo", true},
		{".github", true},
		{"mad01/thismoon", true},
		{"github.com/mad01/thismoon", true},
		{"org/.github", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../x", false},
		{"a/../../b", false},
		{"/abs/escape", false},
		{"a//b", false},
		{"a/", false},
		{"./a", false},
		{"a/./b", false},
	}
	for _, c := range cases {
		err := ValidateRepo(c.repo)
		if c.ok && err != nil {
			t.Errorf("ValidateRepo(%q) = %v, want nil", c.repo, err)
		}
		if !c.ok && !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateRepo(%q) = %v, want ErrInvalidName", c.repo, err)
		}
	}
}

// outsideRoot lists every entry under parent that is not root or inside it:
// whatever a write that climbed out of the store left behind.
func outsideRoot(t *testing.T, parent, root string) []string {
	t.Helper()
	var stray []string
	err := filepath.WalkDir(parent, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return filepath.SkipDir
		}
		if p != parent {
			stray = append(stray, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return stray
}

// TestCheckpointKeepsWritesInTheStore runs a checkpoint per key and repo
// shape from a store one level below a temp directory, so a name that climbs
// out of the root would land where the test looks.
func TestCheckpointKeepsWritesInTheStore(t *testing.T) {
	cases := []struct {
		name, key, repo string
		want            string // file the checkpoint writes, relative to the root; "" = refused
	}{
		{"key dot-dot", "..", "", ""},
		{"key climbs", "../x", "", ""},
		{"key climbs mid-path", "a/../../b", "", ""},
		{"key absolute", "/abs/escape", "", ""},
		{"repo dot-dot", "x", "..", ""},
		{"repo climbs", "x", "../../../escape", ""},
		{"repo climbs mid-path", "x", "a/../../../../b", ""},
		{"repo absolute", "x", "/abs/escape", ""},
		{"normal key", "ABC-1234", "", "ABC-1234/CONTEXT.md"},
		{"normal repo", "ABC-1234", "dotfiles", "ABC-1234/repos/dotfiles.md"},
		{"org/repo nests", "ABC-1234", "mad01/thismoon", "ABC-1234/repos/mad01/thismoon.md"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent := t.TempDir()
			s := testStoreAt(t, filepath.Join(parent, "store"))
			_, err := s.Checkpoint(c.key, CheckpointInput{Where: "w", Note: "n", Repo: c.repo})

			if stray := outsideRoot(t, parent, s.Root); len(stray) > 0 {
				t.Errorf("checkpoint wrote outside the store root: %v", stray)
			}
			if c.want == "" {
				if !errors.Is(err, ErrInvalidName) {
					t.Fatalf(
						"Checkpoint(%q, repo %q) = %v, want ErrInvalidName",
						c.key,
						c.repo,
						err,
					)
				}
				if s.Exists("x") {
					t.Error("a refused checkpoint wrote the item")
				}
				return
			}
			if err != nil {
				t.Fatalf("Checkpoint(%q, repo %q) = %v, want nil", c.key, c.repo, err)
			}
			if _, err := os.Stat(filepath.Join(s.Root, filepath.FromSlash(c.want))); err != nil {
				t.Errorf("want %s written: %v", c.want, err)
			}
		})
	}
}

// TestReadsRefuseEscapingNames plants the files a climbing key or repo would
// reach and checks that no read returns them.
func TestReadsRefuseEscapingNames(t *testing.T) {
	parent := t.TempDir()
	s := testStoreAt(t, filepath.Join(parent, "store"))
	mustCheckpoint(t, s, "x", CheckpointInput{Note: "n"})
	plant := map[string]string{
		"escape.md":  "outside the store\n",
		"CONTEXT.md": "---\nkey: outside\nstatus: active\n---\n\noutside the store\n",
	}
	for name, body := range plant {
		if err := os.WriteFile(filepath.Join(parent, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if note, err := s.RepoNote("x", "../../../escape"); !errors.Is(err, ErrInvalidName) ||
		note != "" {
		t.Errorf("RepoNote climbing out = %q, %v, want ErrInvalidName and no content", note, err)
	}
	if _, err := s.Load(".."); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Load(..) = %v, want ErrInvalidName", err)
	}
	if s.Exists("..") {
		t.Error(`Exists("..") = true, want false`)
	}
	if _, err := s.ItemDir(".."); !errors.Is(err, ErrInvalidName) {
		t.Errorf("ItemDir(..) = %v, want ErrInvalidName", err)
	}
}

// TestWriteStaysAtTheLoadedKey: an item whose CONTEXT.md names another key in
// its frontmatter is written back where it was read, so file content cannot
// steer a write either.
func TestWriteStaysAtTheLoadedKey(t *testing.T) {
	parent := t.TempDir()
	s := testStoreAt(t, filepath.Join(parent, "store"))
	mustCheckpoint(t, s, "x", CheckpointInput{Note: "n"})
	p := filepath.Join(s.Root, "x", "CONTEXT.md")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "key: x", "key: ..", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetStatus("x", StatusDone); err != nil {
		t.Fatal(err)
	}
	if stray := outsideRoot(t, parent, s.Root); len(stray) > 0 {
		t.Errorf("SetStatus wrote outside the store root: %v", stray)
	}
	if it, err := s.Load("x"); err != nil || it.FM.Status != StatusDone {
		t.Errorf("item x after SetStatus = %+v, %v, want status done", it, err)
	}
}

func TestWithinRefusesPathsOutsideBase(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	for _, rel := range []string{"", ".", "..", "../x", "a/../../x"} {
		if _, err := within(base, rel); !errors.Is(err, ErrInvalidName) {
			t.Errorf("within(base, %q) = %v, want ErrInvalidName", rel, err)
		}
	}
	got, err := within(base, filepath.Join("a", "b.md"))
	if want := filepath.Join(base, "a", "b.md"); err != nil || got != want {
		t.Errorf("within(base, a/b.md) = %q, %v, want %q", got, err, want)
	}
}
