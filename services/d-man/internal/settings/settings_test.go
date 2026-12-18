package settings

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/d-man/internal/atomicfile"
)

// TestValueTable checks each key takes exactly the set the kit accepts.
func TestValueTable(t *testing.T) {
	tests := []struct {
		key    string
		accept []string
		refuse []string
	}{
		{
			key:    "webkit-theme",
			accept: []string{"light", "dark", "system"},
			refuse: []string{"", "Dark", "auto", "default"},
		},
		{
			key:    "webkit-palette-light",
			accept: families,
			refuse: []string{"", "dracula", "Nord", "rose pine"},
		},
		{
			key:    "webkit-palette-dark",
			accept: families,
			refuse: []string{"", "dracula", "TOKYO-NIGHT"},
		},
		{
			key:    "webkit-font",
			accept: []string{"Fira Code", "Inter", "Lexend", "Work Sans"},
			refuse: []string{"", "fira code", "Comic Sans", "Inter "},
		},
		{
			key:    "webkit-size",
			accept: []string{"12", "16", "18", "24"},
			refuse: []string{"", "11", "25", "16.5", "016", "+16", " 16", "1e1", "sixteen"},
		},
		{
			key:    "webkit-fixation",
			accept: []string{"true", "false"},
			refuse: []string{"", "1", "TRUE", "yes"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			if !Known(tt.key) {
				t.Fatalf("Known(%q) = false", tt.key)
			}
			for _, v := range tt.accept {
				if !Valid(tt.key, v) {
					t.Errorf("Valid(%q, %q) = false, want true", tt.key, v)
				}
			}
			for _, v := range tt.refuse {
				if Valid(tt.key, v) {
					t.Errorf("Valid(%q, %q) = true, want false", tt.key, v)
				}
			}
		})
	}
	if got, want := len(valueTable), len(tests); got != want {
		t.Errorf("value table has %d keys, test covers %d", got, want)
	}
}

func TestUnknownKeysAreNotKnown(t *testing.T) {
	for _, key := range []string{"", "webkit-ra-speed", "webkit-audio", "webkit-palette-", "theme"} {
		if Known(key) || Valid(key, "light") {
			t.Errorf("key %q is accepted, want it dropped", key)
		}
	}
}

func openTemp(t *testing.T) (*Store, string, *bytes.Buffer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ui-settings.json")
	var buf bytes.Buffer
	return Open(path, log.New(&buf, "", 0)), path, &buf
}

func TestPatchMergesAndSurvivesReopen(t *testing.T) {
	s, path, _ := openTemp(t)
	if _, err := s.Patch(map[string]string{"webkit-theme": "dark", "webkit-size": "18"}); err != nil {
		t.Fatal(err)
	}
	doc, err := s.Patch(map[string]string{"webkit-theme": "light", "future-key": "x"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"webkit-theme": "light", "webkit-size": "18"}
	if doc.V != Version || !maps.Equal(doc.Settings, want) {
		t.Errorf("Patch = %+v, want v%d %v", doc, Version, want)
	}

	var buf bytes.Buffer
	reopened := Open(path, log.New(&buf, "", 0)).Document()
	if !maps.Equal(reopened.Settings, want) {
		t.Errorf("after reopen = %v, want %v", reopened.Settings, want)
	}
	if buf.Len() != 0 {
		t.Errorf("reopen logged %q, want nothing", buf.String())
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != fileMode {
		t.Errorf("file mode = %v, want %v", info.Mode().Perm(), os.FileMode(fileMode))
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "\n  \"settings\"") {
		t.Errorf("file is not indented:\n%s", data)
	}
	assertOnlyFile(t, filepath.Dir(path), filepath.Base(path))
}

func TestPatchRefusesBadValueWithoutChange(t *testing.T) {
	s, path, _ := openTemp(t)
	if _, err := s.Patch(map[string]string{"webkit-theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	_, err := s.Patch(map[string]string{"webkit-font": "Inter", "webkit-size": "25"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Patch err = %v, want ErrInvalid", err)
	}
	if got := s.Document().Settings; !maps.Equal(got, map[string]string{"webkit-theme": "dark"}) {
		t.Errorf("settings = %v, want unchanged", got)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Errorf("file changed:\n%s\nwant\n%s", after, before)
	}
}

// A path that is a directory opens empty and can never be saved: the rename
// over it fails, which is how a failed save is forced here even as root.
func TestFailedSaveLeavesMemoryUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ui-settings.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	s := Open(path, log.New(&buf, "", 0))
	if !strings.Contains(buf.String(), "starting empty") {
		t.Errorf("open logged %q, want the unreadable file reported", buf.String())
	}
	if _, err := s.Patch(map[string]string{"webkit-theme": "dark"}); err == nil ||
		errors.Is(err, ErrInvalid) {
		t.Fatalf("Patch err = %v, want a save error", err)
	}
	if got := s.Document().Settings; len(got) != 0 {
		t.Errorf("settings = %v, want empty after a failed save", got)
	}
	assertOnlyFile(t, dir, "ui-settings.json")
}

func TestOpenMissingFileIsEmpty(t *testing.T) {
	s, path, buf := openTemp(t)
	doc := s.Document()
	if doc.V != Version || doc.Settings == nil || len(doc.Settings) != 0 {
		t.Errorf("Document = %#v, want v%d with an empty, non-nil map", doc, Version)
	}
	if buf.Len() != 0 {
		t.Errorf("logged %q, want nothing for a missing file", buf.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("Open created %s; it should only read", path)
	}
}

func TestOpenCorruptFileIsEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"not json":      "{not json",
		"wrong version": `{"v":2,"settings":{"webkit-theme":"dark"}}`,
		"wrong type":    `{"v":1,"settings":{"webkit-size":18}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ui-settings.json")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			s := Open(path, log.New(&buf, "", 0))
			if got := s.Document().Settings; len(got) != 0 {
				t.Errorf("settings = %v, want empty", got)
			}
			if !strings.Contains(buf.String(), "starting empty") {
				t.Errorf("logged %q, want the corrupt file reported", buf.String())
			}
		})
	}
}

func TestOpenDropsRefusedEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-settings.json")
	body := `{"v":1,"settings":{"webkit-theme":"dark","webkit-size":"size-unlogged","other":"x-unlogged"}}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	got := Open(path, log.New(&buf, "", 0)).Document().Settings
	if !maps.Equal(got, map[string]string{"webkit-theme": "dark"}) {
		t.Errorf("settings = %v, want only the valid entry", got)
	}
	for _, want := range []string{"webkit-size", "value not accepted", "other", "unknown key"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("logged %q, want it to say %q", buf.String(), want)
		}
	}
	// The log line holds the file path, and t.TempDir puts random digits in
	// it, so a dropped value made of digits would match the path by chance.
	for _, value := range []string{"size-unlogged", "x-unlogged"} {
		if strings.Contains(buf.String(), value) {
			t.Errorf("logged %q, which repeats the dropped value %q", buf.String(), value)
		}
	}
}

// A settings file that is a symlink is not read, whether the link leads out
// of the directory or to another file inside it. The root daemon would
// otherwise read a file the directory's owner picked and repeat what it holds.
func TestOpenRefusesSymlinkedFile(t *testing.T) {
	const planted = "hunter2-not-a-setting"
	body := `{"v":1,"settings":{"webkit-theme":"dark","webkit-font":"` + planted + `"}}`
	for name, inside := range map[string]bool{"out of the directory": false, "inside it": true} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			targetDir := t.TempDir()
			if inside {
				targetDir = dir
			}
			target := filepath.Join(targetDir, "secret.json")
			if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "ui-settings.json")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			s := Open(path, log.New(&buf, "", 0))
			if got := s.Document().Settings; len(got) != 0 {
				t.Errorf("settings = %v, want empty: the link target was read", got)
			}
			if strings.Contains(buf.String(), planted) {
				t.Errorf("logged %q, which repeats the link target's content", buf.String())
			}
			if !strings.Contains(buf.String(), "not a regular file") {
				t.Errorf("logged %q, want the symlink reported", buf.String())
			}
		})
	}
}

// A file that is not a settings document is reported without its content.
func TestOpenCorruptFileLogsNoContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-settings.json")
	if err := os.WriteFile(path, []byte(`{"v":1,"settings":{"Zq-secret-key":7}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	Open(path, log.New(&buf, "", 0))
	if strings.Contains(buf.String(), "Zq-secret-key") {
		t.Errorf("logged %q, which repeats the file's content", buf.String())
	}
}

// A settings file that is a hard link is not read: a link the folder's
// owner made to a file only root may read would otherwise have root repeat
// its keys in the log.
func TestOpenRefusesHardLinkedFile(t *testing.T) {
	const planted = "Zq-secret-key"
	target := filepath.Join(t.TempDir(), "root-only.json")
	if err := os.WriteFile(target, []byte(`{"v":1,"settings":{"`+planted+`":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ui-settings.json")
	if err := os.Link(target, path); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	s := Open(path, log.New(&buf, "", 0))
	if got := s.Document().Settings; len(got) != 0 {
		t.Errorf("settings = %v, want empty", got)
	}
	if strings.Contains(buf.String(), planted) {
		t.Errorf("logged %q, which repeats the linked file's keys", buf.String())
	}
	if !strings.Contains(buf.String(), "more than one link") {
		t.Errorf("logged %q, want the hard link reported", buf.String())
	}
}

// statInfo is a regular file whose owner and link count a test picks.
type statInfo struct{ st *syscall.Stat_t }

func (i statInfo) Name() string       { return "ui-settings.json" }
func (i statInfo) Size() int64        { return 0 }
func (i statInfo) Mode() fs.FileMode  { return 0o644 }
func (i statInfo) ModTime() time.Time { return time.Time{} }
func (i statInfo) IsDir() bool        { return false }
func (i statInfo) Sys() any {
	if i.st == nil {
		return nil
	}
	return i.st
}

// Root reads a settings file with one link, owned by root (the daemon wrote
// it) or by the folder's owner (the user wrote it), and nothing else.
func TestMayRead(t *testing.T) {
	const user, other = 501, 502
	folder := statInfo{st: &syscall.Stat_t{Uid: user}}
	tests := []struct {
		name string
		file *syscall.Stat_t
		ok   bool
	}{
		{"written by the root daemon", &syscall.Stat_t{Uid: 0, Nlink: 1}, true},
		{"written by the folder's owner", &syscall.Stat_t{Uid: user, Nlink: 1}, true},
		{"owned by another user", &syscall.Stat_t{Uid: other, Nlink: 1}, false},
		{"root's file with a second link", &syscall.Stat_t{Uid: 0, Nlink: 2}, false},
		{"the owner's file with a second link", &syscall.Stat_t{Uid: user, Nlink: 2}, false},
		{"no owner or link count", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mayRead(statInfo{st: tt.file}, folder)
			if (err == nil) != tt.ok {
				t.Errorf("mayRead = %v, want allowed %v", err, tt.ok)
			}
		})
	}
}

// The layout of a working machine: the root daemon saved ui-settings.json
// (root's, 0644, one link) in the user's config folder. Root reads it.
func TestMayReadTheWorkingLayout(t *testing.T) {
	const user = 501
	file := statInfo{st: &syscall.Stat_t{Uid: 0, Nlink: 1, Mode: syscall.S_IFREG | 0o644}}
	folder := statInfo{st: &syscall.Stat_t{Uid: user, Nlink: 3, Mode: syscall.S_IFDIR | 0o755}}
	if err := mayRead(file, folder); err != nil {
		t.Errorf("mayRead = %v, want the daemon's own file read", err)
	}
}

// As root, a patch is not saved where the folder may not get new entries,
// and the file is not made.
func TestPatchAsRootRefusesAFolderOthersMayChange(t *testing.T) {
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(open, "cfg")
	if err := os.Mkdir(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	atomicfile.FakeRootForTest(t)
	path := filepath.Join(cfg, "ui-settings.json")
	var buf bytes.Buffer
	s := Open(path, log.New(&buf, "", 0))
	_, err := s.Patch(map[string]string{"webkit-theme": "dark"})
	if err == nil || !strings.Contains(err.Error(), "will not create") {
		t.Fatalf("Patch = %v, want a refusal to create", err)
	}
	if entries, _ := os.ReadDir(cfg); len(entries) != 0 {
		t.Errorf("Patch left %d entries in the folder", len(entries))
	}
}

// As root, the store reads and saves in the user's own config folder: on a
// first start with no file, over a file the daemon saved before, and in a
// config folder that is a link into a checkout of the same user's.
func TestPatchAsRootInTheUsersFolder(t *testing.T) {
	tests := map[string]func(t *testing.T, home string) string{
		"first start": func(t *testing.T, home string) string {
			return filepath.Join(home, "ui-settings.json")
		},
		"file saved before": func(t *testing.T, home string) string {
			path := filepath.Join(home, "ui-settings.json")
			body := `{"v":1,"settings":{"webkit-font":"Inter"}}`
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"config folder linked into a checkout": func(t *testing.T, home string) string {
			checkout := filepath.Join(home, "code", "d-man")
			if err := os.MkdirAll(checkout, 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(home, "d-man")
			if err := os.Symlink(checkout, cfg); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(cfg, "ui-settings.json")
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			path := setup(t, t.TempDir())
			atomicfile.FakeRootForTest(t)
			var buf bytes.Buffer
			s := Open(path, log.New(&buf, "", 0))
			if buf.Len() != 0 {
				t.Errorf("open logged %q, want nothing", buf.String())
			}
			if _, err := s.Patch(map[string]string{"webkit-theme": "dark"}); err != nil {
				t.Fatalf("Patch as root: %v", err)
			}
			got := Open(path, log.New(&buf, "", 0)).Document().Settings
			if got["webkit-theme"] != "dark" {
				t.Errorf("after reopen = %v, want the patch saved", got)
			}
		})
	}
}

func TestDocumentIsACopy(t *testing.T) {
	s, _, _ := openTemp(t)
	if _, err := s.Patch(map[string]string{"webkit-theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	s.Document().Settings["webkit-theme"] = "light"
	if got := s.Document().Settings["webkit-theme"]; got != "dark" {
		t.Errorf("store changed through a returned document: %q", got)
	}
}

// Run with -race: concurrent patches on distinct keys must all land, in
// memory and on disk.
func TestParallelPatches(t *testing.T) {
	s, path, _ := openTemp(t)
	patches := []map[string]string{
		{"webkit-theme": "system"},
		{"webkit-palette-light": "nord"},
		{"webkit-palette-dark": "tokyo-night"},
		{"webkit-font": "Lexend"},
		{"webkit-size": "20"},
		{"webkit-fixation": "true"},
	}
	var wg sync.WaitGroup
	for round := range 5 {
		for _, p := range patches {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.Patch(p); err != nil {
					t.Errorf("round %d: Patch(%v): %v", round, p, err)
				}
				_ = s.Document()
			}()
		}
	}
	wg.Wait()

	want := map[string]string{}
	for _, p := range patches {
		maps.Copy(want, p)
	}
	if got := s.Document().Settings; !maps.Equal(got, want) {
		t.Errorf("memory = %v, want %v", got, want)
	}
	var buf bytes.Buffer
	if got := Open(path, log.New(&buf, "", 0)).Document().Settings; !maps.Equal(got, want) {
		t.Errorf("disk = %v, want %v", got, want)
	}
	assertOnlyFile(t, filepath.Dir(path), filepath.Base(path))
}

// assertOnlyFile fails when dir holds anything but name: a temp file left
// behind by a save.
func assertOnlyFile(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if fmt.Sprint(names) != fmt.Sprint([]string{name}) {
		t.Errorf("%s holds %v, want only %s", dir, names, name)
	}
}
