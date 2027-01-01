package query

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

var errNotRegular = errors.New("not a regular file")

// openWorktreeFile opens the regular file at the worktree-relative path and
// returns its size. os.Root refuses a path or a symlink that leads out of the
// worktree, so no query returns a file from elsewhere on the machine. The
// type is checked before the open, because opening a named pipe would block.
func openWorktreeFile(worktree, path string) (*os.File, int64, error) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, 0, fmt.Errorf("query: open worktree: %w", err)
	}
	defer func() { _ = root.Close() }()
	rel := filepath.FromSlash(path)
	info, err := root.Stat(rel)
	if err != nil {
		return nil, 0, fmt.Errorf("query: stat in worktree: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, 0, fmt.Errorf("query: open in worktree: %w", err)
	}
	return f, info.Size(), nil
}
