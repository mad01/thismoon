package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// maxLinks bounds how many links walkPath follows, the way the kernel bounds
// a lookup.
const maxLinks = 32

// geteuid is os.Geteuid; FakeRootForTest replaces it.
var geteuid = os.Geteuid

// FakeRootForTest makes OpenDir decide as it does for root until the test
// ends, so a test here or in a package that uses Dir runs the root branch
// without being root. tb is the test's *testing.T; never call it outside a
// test, and never from a parallel one.
func FakeRootForTest(tb interface{ Cleanup(f func()) }) {
	old := geteuid
	geteuid = func() int { return 0 }
	tb.Cleanup(func() { geteuid = old })
}

// Dir is a directory the root daemon reads and writes through one handle.
//
// Whoever can change a folder on the way to a path decides what the path
// names, so the login user can point a path into their config directory at
// a directory only root may write. An entry on the way is judged by the
// folder that holds it (its owner, and anyone its write bits let in), never
// by the entry's own owner: a user can hard-link a root-owned link into
// their own folder. When Dir is opened as root it records whether this
// process may create entries in it: never when others may write a folder on
// the way or the directory itself (in a sticky folder they may change only a
// folder of their own), and then only when the directory's owner
// is the one user who controls the way to it, or when only root controls the
// way, or when the directory is root's own and no user can change a link on
// the way. Then a pointed path gains the user nothing they could not do
// alone (docs/adr/0011). The check walks the path through folder handles,
// never by path, and holds only for the folder Dir's own handle is open on.
type Dir struct {
	root      *os.Root
	path      string
	createErr error // why entries may not be created here, or nil
}

// OpenDir opens the directory at path.
func OpenDir(path string) (*Dir, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	d := &Dir{root: root, path: path}
	if geteuid() == 0 {
		d.createErr = rootMayCreate(path, root)
	}
	return d, nil
}

// MakeDir opens the directory at path, first making it and any missing
// parent mode perm the way os.MkdirAll does, but each one through a handle on
// its parent and only where that parent may get new entries.
func MakeDir(path string, perm fs.FileMode) (*Dir, error) {
	d, err := OpenDir(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return d, err
	}
	parentPath := filepath.Dir(path)
	if parentPath == path {
		return nil, err
	}
	parent, err := MakeDir(parentPath, perm)
	if err != nil {
		return nil, err
	}
	err = parent.Mkdir(filepath.Base(path), perm)
	_ = parent.Close()
	if err != nil {
		return nil, err
	}
	return OpenDir(path)
}

// Root is the handle, for reads and for opening entries in d.
func (d *Dir) Root() *os.Root { return d.root }

// Close closes the handle.
func (d *Dir) Close() error { return d.root.Close() }

// MayCreate is nil when this process may create entries in d, else the
// reason it may not.
func (d *Dir) MayCreate() error { return d.createErr }

// Mkdir makes the directory name in d, mode perm. A name already there is
// left alone, so a directory that exists never needs MayCreate.
func (d *Dir) Mkdir(name string, perm fs.FileMode) error {
	if _, err := d.root.Lstat(name); err == nil {
		return nil
	}
	if d.createErr != nil {
		return d.createErr
	}
	if err := d.root.Mkdir(name, perm); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create %s: %w", filepath.Join(d.path, name), err)
	}
	return nil
}

// Write is WriteIn for name in d, when MayCreate allows it.
func (d *Dir) Write(name string, data []byte, perm fs.FileMode) error {
	if d.createErr != nil {
		return d.createErr
	}
	if err := WriteIn(d.root, name, data, perm); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(d.path, name), err)
	}
	return nil
}

// rootMayCreate decides MayCreate for root, the opened handle on path.
func rootMayCreate(path string, root *os.Root) error {
	opened, err := rootID(root)
	if err != nil {
		return err
	}
	return mayCreateIn(path, opened, fdFS{})
}

// mayCreateIn decides MayCreate for the folder opened, which a handle opened
// at path is on. The walk judges the folder its own handles reach, so the
// verdict holds only when that folder is opened; the handle on opened stays
// open across the walk, so no other folder can take its inode meanwhile.
func mayCreateIn(path string, opened fileID, fsys walkFS) error {
	walk, err := walkPath(path, fsys)
	if err != nil {
		return fmt.Errorf("check who controls %s: %w", path, err)
	}
	if walk.last.id != opened {
		return fmt.Errorf("%s changed while it was opened", path)
	}
	if err := mayCreate(walk, walk.last.uid); err != nil {
		return fmt.Errorf("will not create files in %s as root: %w", path, err)
	}
	return nil
}

// rootID is which folder root is open on, from root's own stat.
func rootID(root *os.Root) (fileID, error) {
	info, err := root.Stat(".")
	if err != nil {
		return fileID{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileID{}, fmt.Errorf("%s: the stat names no device and inode", root.Name())
	}
	return fileID{dev: uint64(st.Dev), ino: st.Ino}, nil
}

// fileID is the device and inode that tell one file from another.
type fileID struct{ dev, ino uint64 }

// entry is what the walk reads of a folder or a link: its type and
// permission bits, its owner, and which file it is.
type entry struct {
	mode fs.FileMode
	uid  uint32
	id   fileID
}

func (e entry) isLink() bool { return e.mode&fs.ModeSymlink != 0 }

// walkFS is the file system walkPath reads: a handle on "/", from which
// every other folder is opened by name.
type walkFS interface {
	Top() (walkDir, error)
}

// walkDir is a handle on one folder. Every call reads the folder the handle
// is on, wherever it has been moved since it was opened.
type walkDir interface {
	Stat() (entry, error)                 // the folder itself
	Lstat(name string) (entry, error)     // name in the folder, a link not followed
	Readlink(name string) (string, error) // the target of the link name
	Open(name string) (walkDir, error)    // the folder name, failing on a link
	Close() error
}

// pathWalk is what walkPath found on the way down a path. Who can change an
// entry on the way is whoever can change the folder that holds it (changers);
// the entry's own owner tells nothing, since a user can hard-link a
// root-owned link into a folder they may write.
type pathWalk struct {
	users    []uint32 // users other than root who can change an entry passed
	userLink bool     // a user other than root can change a link passed
	loose    string   // an entry passed that sits where others may write, or ""
	last     entry    // the folder the path names, as its own handle reads it
}

// walkPath goes down path from a handle on "/" one name at a time, following
// links the way a lookup does, and notes who can change each folder and link
// it passes. Each name is read in the folder the walk holds open, and each
// holder is judged by what its own handle reads, never by a lookup of a
// path: a name swapped while the walk runs changes which folder it ends in,
// never what it says of the folders it went through.
func walkPath(path string, fsys walkFS) (pathWalk, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return pathWalk{}, err
	}
	top, err := fsys.Top()
	if err != nil {
		return pathWalk{}, err
	}
	w := walker{way: []folder{{dir: top, path: "/"}}}
	defer w.close()
	if w.way[0].info, err = top.Stat(); err != nil {
		return pathWalk{}, err
	}
	w.pass("/", w.way[0].info, w.way[0].info) // nothing holds "/": its own owner and mode rule it
	pending := splitPath(abs)
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		target, err := w.step(name)
		if err != nil {
			return pathWalk{}, err
		}
		pending = append(target, pending...)
	}
	w.last = w.here().info
	return w.pathWalk, nil
}

// folder is one folder the walk is in: its handle, what the handle reads of
// it, and the path the walk took to it, for messages.
type folder struct {
	dir  walkDir
	info entry
	path string
}

// walker is a walk under way: the folders from "/" to the one it is in, each
// held open, and how many links it has followed.
type walker struct {
	pathWalk
	way   []folder
	links int
}

func (w *walker) here() folder { return w.way[len(w.way)-1] }

// step takes name in the folder the walk is in. A folder is opened and
// entered; a link is noted and its target's names returned, to walk next.
func (w *walker) step(name string) ([]string, error) {
	if name == ".." {
		w.up()
		return nil, nil
	}
	here := w.here()
	shown := filepath.Join(here.path, name)
	info, err := here.dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.isLink() {
		return w.follow(here, name, shown, info)
	}
	next, err := here.dir.Open(name)
	if err != nil {
		return nil, err
	}
	if info, err = next.Stat(); err != nil {
		_ = next.Close()
		return nil, err
	}
	w.way = append(w.way, folder{dir: next, info: info, path: shown})
	w.pass(shown, here.info, info)
	return nil, nil
}

// follow notes the link name in here and returns its target's names. An
// absolute target starts again at "/".
func (w *walker) follow(here folder, name, shown string, info entry) ([]string, error) {
	w.pass(shown, here.info, info)
	if w.links++; w.links > maxLinks {
		return nil, fmt.Errorf("%s: more than %d links", shown, maxLinks)
	}
	target, err := here.dir.Readlink(name)
	if err != nil {
		return nil, err
	}
	if filepath.IsAbs(target) {
		for len(w.way) > 1 {
			w.up()
		}
	}
	return splitPath(target), nil
}

// up goes back to the folder the walk came from, as ".." does in a lookup;
// "/" is its own parent. The walk entered each folder from the one before
// it, so that is the folder's parent unless the folder moved meanwhile; the
// walk then judges the way it took, and the final check still holds the
// verdict to the folder root opened.
func (w *walker) up() {
	if len(w.way) == 1 {
		return
	}
	_ = w.here().dir.Close()
	w.way = w.way[:len(w.way)-1]
}

func (w *walker) close() {
	for _, f := range w.way {
		_ = f.dir.Close()
	}
}

// pass notes who can change the folder or link info at name, which sits in
// the folder holder.
func (w *pathWalk) pass(name string, holder, info entry) {
	uids, anyone := changers(holder, info)
	if anyone {
		if w.loose == "" {
			w.loose = name
		}
		return
	}
	for _, uid := range uids {
		if uid == 0 {
			continue
		}
		if !slices.Contains(w.users, uid) {
			w.users = append(w.users, uid)
		}
		if info.isLink() {
			w.userLink = true
		}
	}
}

// changers says who can rename the entry info away from the folder holder
// and put another in its place: holder's owner, or anyone when holder's group
// or other write bits are set. With the sticky bit only an entry's owner may
// change it too, but that owner is known only for a folder: anyone can
// hard-link a file or a link they do not own into a folder they may write.
func changers(holder, info entry) (uids []uint32, anyone bool) {
	if !othersMayWrite(holder) {
		return []uint32{holder.uid}, false
	}
	if holder.mode&fs.ModeSticky != 0 && info.mode.IsDir() {
		return []uint32{holder.uid, info.uid}, false
	}
	return nil, true
}

// othersMayWrite reports whether the folder's group or other write bits let
// users other than its owner add or rename entries in it.
func othersMayWrite(e entry) bool {
	return e.mode.Perm()&0o022 != 0
}

// mayCreate applies Dir's rule to a walk that ends at a directory owned by
// folderUID. The entries root would create sit in w.last, so that folder's
// own write bits count too; with the sticky bit no one else may change an
// entry root made.
func mayCreate(w pathWalk, folderUID uint32) error {
	switch {
	case w.loose != "":
		return fmt.Errorf("%s sits in a folder others may write", w.loose)
	case othersMayWrite(w.last) && w.last.mode&fs.ModeSticky == 0:
		return errors.New("others may write in the directory")
	case len(w.users) == 0:
		return nil
	case len(w.users) == 1 && w.users[0] == folderUID:
		return nil
	case folderUID == 0 && !w.userLink:
		return nil
	}
	return fmt.Errorf(
		"the directory is owned by uid %d, but uid %v can change the way to it",
		folderUID, w.users,
	)
}

// splitPath splits a path into its names, dropping empty ones and ".".
func splitPath(path string) []string {
	return slices.DeleteFunc(strings.Split(path, "/"), func(s string) bool {
		return s == "" || s == "."
	})
}

// fdFS is walkFS on the real file system, one descriptor per folder.
type fdFS struct{}

func (fdFS) Top() (walkDir, error) { return openFolder(unix.AT_FDCWD, "/") }

// fdDir is a descriptor open on a folder.
type fdDir int

// openFolder opens the folder name in the folder at. A link at name is an
// error, never followed: the walk reads links itself.
func openFolder(at int, name string) (walkDir, error) {
	var fd int
	err := ignoringEINTR(func() (err error) {
		fd, err = unix.Openat(
			at, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0,
		)
		return err
	})
	if err != nil {
		return nil, &fs.PathError{Op: "openat", Path: name, Err: err}
	}
	return fdDir(fd), nil
}

func (d fdDir) Stat() (entry, error) {
	var st unix.Stat_t
	if err := ignoringEINTR(func() error { return unix.Fstat(int(d), &st) }); err != nil {
		return entry{}, &fs.PathError{Op: "fstat", Path: ".", Err: err}
	}
	return entryOf(&st), nil
}

func (d fdDir) Lstat(name string) (entry, error) {
	var st unix.Stat_t
	err := ignoringEINTR(func() error {
		return unix.Fstatat(int(d), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	})
	if err != nil {
		return entry{}, &fs.PathError{Op: "fstatat", Path: name, Err: err}
	}
	return entryOf(&st), nil
}

func (d fdDir) Readlink(name string) (string, error) {
	for size := 128; ; size *= 2 {
		buf := make([]byte, size)
		n, err := unix.Readlinkat(int(d), name, buf)
		if err != nil {
			return "", &fs.PathError{Op: "readlinkat", Path: name, Err: err}
		}
		if n < size {
			return string(buf[:n]), nil
		}
	}
}

func (d fdDir) Open(name string) (walkDir, error) { return openFolder(int(d), name) }

func (d fdDir) Close() error { return unix.Close(int(d)) }

// entryOf is the entry a stat call filled in.
func entryOf(st *unix.Stat_t) entry {
	mode := fs.FileMode(st.Mode) & fs.ModePerm
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= fs.ModeDir
	case unix.S_IFLNK:
		mode |= fs.ModeSymlink
	case unix.S_IFREG:
	default:
		mode |= fs.ModeIrregular
	}
	if st.Mode&unix.S_ISVTX != 0 {
		mode |= fs.ModeSticky
	}
	return entry{mode: mode, uid: st.Uid, id: fileID{dev: uint64(st.Dev), ino: st.Ino}}
}

// ignoringEINTR calls f again while a signal interrupts it, as package os
// does for its own calls.
func ignoringEINTR(f func() error) error {
	for {
		if err := f(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
