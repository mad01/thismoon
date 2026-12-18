package atomicfile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// ErrNotRegular marks an entry ReadRegular refuses because it is not a
// regular file: a symlink, a directory, a FIFO or anything else. It reads
// after the entry's path.
var ErrNotRegular = errors.New("is not a regular file")

// ReadRegular reads name from dir only when it is a regular file there and
// mayRead, given the opened file and dir itself, returns nil; otherwise it
// returns mayRead's error. A symlink, even one to another file in dir, is
// ErrNotRegular, so root never reads a file a link in the user's folder
// names. The open does not block, so a FIFO swapped in after the first look
// cannot stall the daemon, and the opened file must be the one the first
// look saw. mayRead decides by owner and link count: a hard link to a file
// only root may read has a second name.
func ReadRegular(
	dir *os.Root,
	name string,
	mayRead func(file, folder fs.FileInfo) error,
) ([]byte, error) {
	seen, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !seen.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(seen, opened) {
		return nil, ErrNotRegular
	}
	folder, err := dir.Stat(".")
	if err != nil {
		return nil, err
	}
	if err := mayRead(opened, folder); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
