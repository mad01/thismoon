package atomicfile

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const (
	user  = 501
	other = 502
)

// fakeEntry is one directory or link in a fakeFS.
type fakeEntry struct {
	uid  uint32
	mode fs.FileMode
	link string // the target, for a link
	ino  uint64 // which file it is; number gives it one
}

func (e fakeEntry) entry() entry {
	return entry{mode: e.mode, uid: e.uid, id: fileID{ino: e.ino}}
}

// fakeFS is a file system of directories and links with owners a test picks,
// so the root branch can be checked without root. It is keyed by path, and a
// handle on a folder holds the folder's inode, so the handle follows the
// folder when a test moves it, as a descriptor does.
type fakeFS map[string]fakeEntry

func (f fakeFS) Top() (walkDir, error) { return fakeDir{fsys: f, ino: f["/"].ino}, nil }

// id is which file is at name.
func (f fakeFS) id(name string) fileID { return fileID{ino: f[name].ino} }

// number gives each entry without an inode the next free one, in path order.
func (f fakeFS) number() fakeFS {
	var last uint64
	for _, e := range f {
		last = max(last, e.ino)
	}
	for _, name := range slices.Sorted(maps.Keys(f)) {
		if e := f[name]; e.ino == 0 {
			last++
			e.ino = last
			f[name] = e
		}
	}
	return f
}

// move renames from to to, with everything under it, as rename does.
func (f fakeFS) move(from, to string) {
	for _, name := range slices.Collect(maps.Keys(f)) {
		rest, ok := strings.CutPrefix(name, from)
		if ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			f[to+rest] = f[name]
			delete(f, name)
		}
	}
}

// fakeDir is a handle on the folder with inode ino in fsys. look, when set,
// runs ahead of each look at a name in the folder, so a test can change the
// tree while a walk is under way.
type fakeDir struct {
	fsys fakeFS
	ino  uint64
	look func(name string)
}

// path is where the folder is now.
func (d fakeDir) path() (string, error) {
	for name, e := range d.fsys {
		if e.ino == d.ino {
			return name, nil
		}
	}
	return "", fs.ErrNotExist
}

func (d fakeDir) child(name string) (fakeEntry, error) {
	p, err := d.path()
	if err != nil {
		return fakeEntry{}, err
	}
	e, ok := d.fsys[filepath.Join(p, name)]
	if !ok {
		return fakeEntry{}, &fs.PathError{Op: "fstatat", Path: name, Err: fs.ErrNotExist}
	}
	return e, nil
}

func (d fakeDir) Stat() (entry, error) {
	p, err := d.path()
	if err != nil {
		return entry{}, err
	}
	return d.fsys[p].entry(), nil
}

func (d fakeDir) Lstat(name string) (entry, error) {
	if d.look != nil {
		d.look(name)
	}
	e, err := d.child(name)
	return e.entry(), err
}

func (d fakeDir) Readlink(name string) (string, error) {
	e, err := d.child(name)
	return e.link, err
}

func (d fakeDir) Open(name string) (walkDir, error) {
	e, err := d.child(name)
	switch {
	case err != nil:
		return nil, err
	case e.mode&fs.ModeSymlink != 0:
		return nil, &fs.PathError{Op: "openat", Path: name, Err: syscall.ELOOP}
	case !e.mode.IsDir():
		return nil, &fs.PathError{Op: "openat", Path: name, Err: syscall.ENOTDIR}
	}
	return fakeDir{fsys: d.fsys, ino: e.ino, look: d.look}, nil
}

func (d fakeDir) Close() error { return nil }

func dir(
	uid uint32,
	perm fs.FileMode,
) fakeEntry {
	return fakeEntry{uid: uid, mode: fs.ModeDir | perm}
}

func link(uid uint32, to string) fakeEntry {
	return fakeEntry{uid: uid, mode: fs.ModeSymlink | 0o755, link: to}
}

// base is a machine: system directories and links root owns, and one user's
// home with a config directory in it.
func base() fakeFS {
	return fakeFS{
		"/":                          dir(0, 0o755),
		"/Users":                     dir(0, 0o755),
		"/Users/u":                   dir(user, 0o750),
		"/Users/u/.config":           dir(user, 0o755),
		"/Users/u/.config/d-man":     dir(user, 0o755),
		"/Users/u/real":              dir(user, 0o755),
		"/etc":                       link(0, "private/etc"),
		"/tmp":                       link(0, "private/tmp"),
		"/private":                   dir(0, 0o755),
		"/private/etc":               dir(0, 0o755),
		"/private/etc/d-man":         dir(0, 0o755),
		"/private/tmp":               dir(0, 0o777|fs.ModeSticky),
		"/private/tmp/ca":            dir(0, 0o700),
		"/Library":                   dir(0, 0o755),
		"/Library/LaunchDaemons":     dir(0, 0o755),
		"/shared":                    dir(0, 0o777),
		"/shared/d-man":              dir(0, 0o755),
		"/Users/v":                   dir(other, 0o755),
		"/Users/v/.config":           dir(other, 0o755),
		"/Users/v/.config/d-man":     dir(other, 0o755),
		"/Users/u/.config/d-man/sub": dir(0, 0o700),
	}.number()
}

// with returns base with the given entries added or replaced; a replaced
// entry is a new file.
func with(entries map[string]fakeEntry) fakeFS {
	f := base()
	for name, e := range entries {
		f[name] = e
	}
	return f.number()
}

// Root may create entries in a folder only where the folder's owner is the
// one who controls the way to it. The user can point their config directory
// anywhere, so a path through a link they made must end in a folder they
// own; root's own folders on root's own paths stay writable.
func TestMayCreateAsRoot(t *testing.T) {
	tests := []struct {
		name string
		fsys fakeFS
		path string
		ok   bool
	}{
		{"user's own config folder", base(), "/Users/u/.config/d-man", true},
		{"system folder through root's links", base(), "/etc/d-man", true},
		{"sticky temp folder", base(), "/tmp/ca", true},
		{
			"root's folder made in place in the user's tree",
			base(),
			"/Users/u/.config/d-man/sub",
			true,
		},
		{
			"config folder linked to another of the user's folders",
			with(map[string]fakeEntry{"/Users/u/.config/d-man": link(user, "/Users/u/real")}),
			"/Users/u/.config/d-man", true,
		},
		{
			"config folder linked to a system folder",
			with(
				map[string]fakeEntry{
					"/Users/u/.config/d-man": link(user, "/Library/LaunchDaemons"),
				},
			),
			"/Users/u/.config/d-man", false,
		},
		{
			"a parent linked to a system folder",
			with(map[string]fakeEntry{"/Users/u/.config": link(user, "/private/etc")}),
			"/Users/u/.config/d-man", false,
		},
		{
			"relative link climbing to a system folder",
			with(
				map[string]fakeEntry{"/Users/u/.config/d-man": link(user, "../../../private/etc")},
			),
			"/Users/u/.config/d-man", false,
		},
		{
			"config folder linked into another user's folder",
			with(
				map[string]fakeEntry{
					"/Users/u/.config/d-man": link(user, "/Users/v/.config/d-man"),
				},
			),
			"/Users/u/.config/d-man", false,
		},
		{"root folder others may write", base(), "/shared/d-man", false},
		{"the root folder others may write itself", base(), "/shared", false},
		// A user can hard-link a root-owned link into a folder they may write,
		// so a link is judged by the folder that holds it, never its owner.
		{
			"root's link hard-linked into the user's folder",
			with(map[string]fakeEntry{"/Users/u/.config/d-man": link(0, "/Library/LaunchDaemons")}),
			"/Users/u/.config/d-man", false,
		},
		{
			"root's link hard-linked into the sticky temp folder",
			with(map[string]fakeEntry{"/private/tmp/x": link(0, "/Library/LaunchDaemons")}),
			"/tmp/x", false,
		},
		{
			"user's config folder others may write",
			with(map[string]fakeEntry{"/Users/u/.config/d-man": dir(user, 0o777)}),
			"/Users/u/.config/d-man", false,
		},
		{
			"user's folder on the way that its group may write",
			with(map[string]fakeEntry{"/Users/u/.config": dir(user, 0o775)}),
			"/Users/u/.config/d-man", false,
		},
		{
			"another user's folder in the sticky temp folder",
			with(map[string]fakeEntry{"/private/tmp/v": dir(other, 0o755)}),
			"/tmp/v", true,
		},
		{
			"link ending in dot-dot to the user's folder",
			with(map[string]fakeEntry{
				"/Users/u/.config/d-man": link(user, "/Users/u/real/sub/.."),
				"/Users/u/real/sub":      dir(user, 0o755),
			}),
			"/Users/u/.config/d-man", true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, err := walkPath(tt.path, tt.fsys)
			if err != nil {
				t.Fatalf("walkPath: %v", err)
			}
			err = mayCreate(w, w.last.uid)
			if (err == nil) != tt.ok {
				t.Errorf("mayCreate = %v, want allowed %v", err, tt.ok)
			}
		})
	}
}

// The layout of a working machine: the config folder is the user's (0755, in
// the user's own .config), and the root daemon made ca/ in it (root's, 0700).
// Root may create in the config folder, which saving the settings file (a
// temp file and a rename) and the CA's parent check need, and in ca/, where
// a CA file that has gone missing is written.
func TestMayCreateInTheWorkingLayout(t *testing.T) {
	fsys := with(map[string]fakeEntry{
		"/Users/u":                  dir(user, 0o750),
		"/Users/u/.config":          dir(user, 0o755),
		"/Users/u/.config/d-man":    dir(user, 0o755),
		"/Users/u/.config/d-man/ca": dir(0, 0o700),
	})
	for _, path := range []string{"/Users/u/.config/d-man", "/Users/u/.config/d-man/ca"} {
		w, err := walkPath(path, fsys)
		if err != nil {
			t.Fatalf("walkPath(%s): %v", path, err)
		}
		if err := mayCreate(w, w.last.uid); err != nil {
			t.Errorf("mayCreate(%s) = %v, want allowed", path, err)
		}
	}
}

func TestWalkPathStopsLinkLoops(t *testing.T) {
	fsys := with(map[string]fakeEntry{
		"/Users/u/a": link(user, "b"),
		"/Users/u/b": link(user, "a"),
	})
	if _, err := walkPath("/Users/u/a", fsys); err == nil ||
		!strings.Contains(err.Error(), "links") {
		t.Errorf("walkPath = %v, want a too-many-links error", err)
	}
}

// The walk ends in the folder a lookup ends in, after a ".." in a link and
// after a link to "/", so the opened folder and the walk's last one agree.
func TestWalkPathEndsWhereTheLookupEnds(t *testing.T) {
	tests := []struct {
		name string
		to   string
		want string
	}{
		{"dot-dot", "/Users/u/real/sub/..", "/Users/u/real"},
		{"relative dot-dot", "../real/sub/..", "/Users/u/real"},
		{"the top", "/", "/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := with(map[string]fakeEntry{
				"/Users/u/.config/d-man": link(user, tt.to),
				"/Users/u/real/sub":      dir(user, 0o755),
			})
			w, err := walkPath("/Users/u/.config/d-man", fsys)
			if err != nil {
				t.Fatalf("walkPath: %v", err)
			}
			if w.last.id != fsys.id(tt.want) {
				t.Errorf("walk ends in inode %d, want %s (inode %d)",
					w.last.id.ino, tt.want, fsys.id(tt.want).ino)
			}
		})
	}
}

// The verdict holds only for the folder root has open: the same walk refuses
// when root's handle is on another folder.
func TestMayCreateInOnlyTheOpenedFolder(t *testing.T) {
	const path = "/Users/u/.config/d-man"
	fsys := base()
	if err := mayCreateIn(path, fsys.id(path), fsys); err != nil {
		t.Errorf("mayCreateIn(the folder the path names) = %v, want allowed", err)
	}
	err := mayCreateIn(path, fsys.id("/Users/u/real"), fsys)
	if err == nil || !strings.Contains(err.Error(), "changed while it was opened") {
		t.Errorf("mayCreateIn(another folder) = %v, want a changed-while-opened refusal", err)
	}
}

// swapFS is fsys with look run ahead of each look the walk takes at a name.
type swapFS struct {
	fsys fakeFS
	look func(name string)
}

func (s swapFS) Top() (walkDir, error) {
	return fakeDir{fsys: s.fsys, ino: s.fsys["/"].ino, look: s.look}, nil
}

// A user swaps .config between a link to /private/etc and a real folder of
// their own while root checks the path: root opened /etc/d-man while it was
// the link (a), the walk finds a real folder at .config (b), and by the
// walk's look at d-man .config is the link again (c). The walk reads d-man
// in the folder it opened at (b), so it never judges /etc/d-man by the
// user's folder. A walk by path did: it took .config's holder from (b) and
// d-man from (c), and let root write in /etc/d-man.
func TestMayCreateAsRootHoldsThroughASwap(t *testing.T) {
	const path = "/Users/u/.config/d-man"
	tests := []struct {
		name   string
		inside fakeEntry // put at d-man in the user's folder at (c); zero leaves the folder
		want   string
	}{
		{"the user's folder renamed away at (c)", fakeEntry{}, "changed while it was opened"},
		{
			"a link to /etc/d-man in the user's folder at (c)",
			link(user, "/private/etc/d-man"),
			"will not create",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := base()
			fsys.move("/Users/u/.config", "/Users/u/.config-real")
			fsys["/Users/u/.config"] = link(user, "/private/etc")
			fsys.number()
			opened := fsys.id("/private/etc/d-man") // what root opened at (a)
			steps := map[string]func(){
				".config": func() {
					delete(fsys, "/Users/u/.config")
					fsys.move("/Users/u/.config-real", "/Users/u/.config")
				},
				"d-man": func() {
					fsys.move("/Users/u/.config", "/Users/u/.config-real")
					fsys["/Users/u/.config"] = link(user, "/private/etc")
					if tt.inside.mode != 0 {
						fsys["/Users/u/.config-real/d-man"] = tt.inside
					}
					fsys.number()
				},
			}
			look := func(name string) {
				if step, ok := steps[name]; ok {
					delete(steps, name)
					step()
				}
			}
			err := mayCreateIn(path, opened, swapFS{fsys: fsys, look: look})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("mayCreateIn = %v, want a refusal with %q", err, tt.want)
			}
			if len(steps) != 0 {
				t.Errorf("the walk skipped the swaps %v", slices.Sorted(maps.Keys(steps)))
			}
		})
	}
}

// The root branch on the real file system: the test's own temp folder is
// the test user's, so root may write there, but a link the user made to a
// folder root owns ("/") is refused before anything is created.
func TestOpenDirAsRoot(t *testing.T) {
	FakeRootForTest(t)
	tmp := t.TempDir()
	own, err := OpenDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = own.Close() }()
	if err := own.Write("file.json", []byte("x"), 0o644); err != nil {
		t.Errorf("Write in the user's own folder: %v", err)
	}

	pointed := filepath.Join(tmp, "pointed")
	if err := os.Symlink("/", pointed); err != nil {
		t.Fatal(err)
	}
	d, err := OpenDir(pointed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.MayCreate(); err == nil || !strings.Contains(err.Error(), "will not create") {
		t.Fatalf("MayCreate = %v for a user's link to a folder root owns, want a refusal", err)
	}
	if err := d.Write("d-man-test-never-written", []byte("x"), 0o644); err == nil {
		t.Error("Write through the link succeeded, want it refused")
	}
	if _, err := MakeDir(filepath.Join(pointed, "d-man-test-never-made"), 0o700); err == nil {
		t.Error("MakeDir through the link succeeded, want it refused")
	}
}

// On the real file system, as root, the config folder opens for writing as
// a plain folder, behind a link to another of the user's folders, and behind
// a link through "..": the walk's handles and the open name the same folder,
// and the file lands in it.
func TestOpenDirAsRootResolves(t *testing.T) {
	tests := []struct {
		name string
		link string // cfg's target, under the temp folder; "" makes cfg a folder
		abs  bool   // the target is the absolute path
		want string // the folder the file lands in, under the temp folder
	}{
		{"a plain folder", "", false, "cfg"},
		{"a link to the user's own folder", "real", true, "real"},
		// A literal target: filepath.Join would clean the ".." away.
		{"a link through dot-dot", "real/sub/..", false, "real"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			FakeRootForTest(t)
			tmp := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tmp, "real", "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(tmp, "cfg")
			var err error
			switch {
			case tt.link == "":
				err = os.Mkdir(cfg, 0o755)
			case tt.abs:
				err = os.Symlink(filepath.Join(tmp, tt.link), cfg)
			default:
				err = os.Symlink(tt.link, cfg)
			}
			if err != nil {
				t.Fatal(err)
			}
			d, err := OpenDir(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = d.Close() }()
			if err := d.Write("file.json", []byte("x"), 0o644); err != nil {
				t.Fatalf("Write: %v", err)
			}
			if _, err := os.Stat(filepath.Join(tmp, tt.want, "file.json")); err != nil {
				t.Errorf("the file is not in the folder the path names: %v", err)
			}
		})
	}
}

// MakeDir makes missing parents one at a time, as os.MkdirAll does.
func TestMakeDirMakesParents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b")
	d, err := MakeDir(path, 0o700)
	if err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	defer func() { _ = d.Close() }()
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("stat %s = %v, %v; want a 0700 directory", path, info, err)
	}
}
