package source

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fsnotify/fsnotify"
)

// watchDirs returns an fsnotify watcher on each of dirs, or an error naming
// the first it cannot watch.
func watchDirs(dirs ...string) (*fsnotify.Watcher, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("source: watch %s: %w", strings.Join(dirs, ", "), err)
	}
	for _, dir := range dirs {
		if err := watcher.Add(dir); err != nil {
			_ = watcher.Close()
			return nil, fmt.Errorf("source: watch %s: %w", dir, err)
		}
	}
	return watcher, nil
}

// watchClosed is the error for a watch of what whose channel closed.
func watchClosed(what string) error {
	return fmt.Errorf("source: watch %s: closed", what)
}

// watchFailed returns the error that ends a watch of what, given a receive
// from its Errors channel. An overflow lost events but not the watch, so
// it is nil: the caller looks again, as if something changed.
func watchFailed(what string, err error, ok bool) error {
	switch {
	case !ok:
		return watchClosed(what)
	case errors.Is(err, fsnotify.ErrEventOverflow):
		return nil
	}
	return fmt.Errorf("source: watch %s: %w", what, err)
}

// changeWatch watches the Changed paths of a Refresh. A folder is watched
// itself. A file, or a path that names nothing yet, is watched through its
// folder and picked out by name, so a file created later or renamed over
// it counts too.
type changeWatch struct {
	watcher *fsnotify.Watcher
	what    string          // the folders watched, for an error
	files   map[string]bool // a write, create, remove or rename of the name
	folders map[string]bool // the same for any name directly in the folder
}

// watchChanges starts a watch on paths, which are absolute. It fails when a
// folder to watch is missing.
func watchChanges(paths []string) (*changeWatch, error) {
	w := &changeWatch{files: map[string]bool{}, folders: map[string]bool{}}
	var dirs []string
	for _, path := range paths {
		path = filepath.Clean(path)
		info, err := os.Stat(path)
		switch {
		case err == nil && info.IsDir():
			w.folders[path] = true
			dirs = append(dirs, path)
		case err == nil || errors.Is(err, fs.ErrNotExist):
			w.files[path] = true
			dirs = append(dirs, filepath.Dir(path))
		default:
			return nil, fmt.Errorf("source: watch %s: %w", path, err)
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	watcher, err := watchDirs(dirs...)
	if err != nil {
		return nil, err
	}
	w.watcher, w.what = watcher, strings.Join(dirs, ", ")
	return w, nil
}

// changed reports whether ev changes one of the paths. A change of only a
// file's mode or times does not count.
func (w *changeWatch) changed(ev fsnotify.Event) bool {
	if !ev.Has(fsnotify.Write | fsnotify.Create | fsnotify.Remove | fsnotify.Rename) {
		return false
	}
	return w.files[ev.Name] || w.folders[ev.Name] || w.folders[filepath.Dir(ev.Name)]
}

// close stops the watch.
func (w *changeWatch) close() {
	_ = w.watcher.Close()
}
