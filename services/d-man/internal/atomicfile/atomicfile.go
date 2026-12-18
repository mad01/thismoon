// Package atomicfile replaces a file in one step, so a reader never sees it
// half written.
//
// The root daemon writes into the login user's config directory, where that
// user can swap any name between two steps. So after the directory is opened,
// every step goes through the directory's handle or the temp file's
// descriptor: a name is never looked up again from the top of the file system,
// and a symlink is never followed out of the directory. ReadRegular is the
// read side: root reads a file there only through the directory's handle.
package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
)

// tempAttempts bounds how many temp names Write tries before it gives up, the
// way os.CreateTemp bounds its own tries.
const tempAttempts = 100

// Write replaces path with data through a temp file in the same directory
// and a rename, so the daemon's file watch never reads a half written file.
// The file ends with mode perm. A symlink at path is replaced by a regular
// file, not followed. On any failure the temp file is removed and path is
// left as it was.
func Write(path string, data []byte, perm fs.FileMode) error {
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open directory of %s: %w", path, err)
	}
	defer func() { _ = dir.Close() }()
	if err := WriteIn(dir, filepath.Base(path), data, perm); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// WriteIn is Write for the entry name in dir, a file name with no directory
// part. The temp file is created new, never opened over an existing entry,
// takes its mode through its descriptor, and is renamed within dir.
func WriteIn(dir *os.Root, name string, data []byte, perm fs.FileMode) error {
	if name != filepath.Base(name) || name == "." || name == ".." {
		return fmt.Errorf("%q is not a file name", name)
	}
	tmp, tmpName, err := createTemp(dir, name)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = dir.Remove(tmpName)
		}
	}()

	if err := fill(tmp, data, perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := dir.Rename(tmpName, name); err != nil {
		return fmt.Errorf("replace: %w", err)
	}
	renamed = true
	return nil
}

// createTemp creates a new, empty file in dir for name's next content, mode
// 0600, under a random name starting with "."+name+".". O_EXCL makes it fail
// on any entry already there, a planted symlink included.
func createTemp(dir *os.Root, name string) (*os.File, string, error) {
	for range tempAttempts {
		tmpName := "." + name + "." + strconv.FormatUint(uint64(rand.Uint32()), 10)
		f, err := dir.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return f, tmpName, nil
	}
	return nil, "", fmt.Errorf("no free temp name for %s after %d tries", name, tempAttempts)
}

// fill writes data to f, sets its mode on the descriptor and syncs it.
func fill(f *os.File, data []byte, perm fs.FileMode) error {
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(perm); err != nil {
		return err
	}
	return f.Sync()
}
