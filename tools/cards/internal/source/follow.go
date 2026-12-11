package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/fsnotify/fsnotify"
)

// readChunk is the most a tailer reads from its file at once.
const readChunk = 64 << 10

// maxHeld bounds the bytes a tailer holds back while their line has no
// newline yet. Past it they go on unheld and input.Read joins them to the
// rest of the line, so only a truncate or replace in the middle of such a
// long line mixes two files in one line.
const maxHeld = 1 << 20

// recheckDelay is how long after a file is created, removed or renamed in
// the watched directory the tailer looks at its file once more. The kqueue
// watch on a new file can start after the event that announced the file,
// so a write in between would otherwise wait for the next write.
const recheckDelay = 100 * time.Millisecond

// errSinkGone marks a failed write of followed lines: whatever reads them,
// input.Read or the Through command, has stopped. That is never the cause
// of the end, only a sign of it.
var errSinkGone = errors.New("source: lines no longer read")

// follow follows spec.Follow, its lines going to send directly or through
// spec.Through. It returns nil when ctx is done; see Start for the rest.
func follow(ctx context.Context, spec Spec, send func(tea.Msg)) error {
	path := filepath.Clean(spec.Follow)
	dir := filepath.Dir(path)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("source: watch %s: %w", dir, err)
	}
	defer func() { _ = watcher.Close() }()
	// The directory, not the file: the file may not exist yet, or be
	// replaced. The watch starts before the first read, so no write falls
	// between them.
	if err := watcher.Add(dir); err != nil {
		return fmt.Errorf("source: watch %s: %w", dir, err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("source: follow %s: %w", path, err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := &tailer{path: path, w: w, buf: make([]byte, readChunk)}
	var followErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		// Ending the tail ends the lines: w closed is their end, and cancel
		// stops a Through command that does not stop at it.
		defer cancel()
		defer w.Close()
		followErr = t.run(ctx, watcher, spec.Last)
	})

	var linesErr error
	if len(spec.Through) > 0 {
		// run closes r once the command has it, so a write fails once the
		// command is gone.
		linesErr = command{argv: spec.Through, dir: spec.Dir, stdin: r}.run(ctx, send)
	} else {
		linesErr = readLines(r, send)
		_ = r.Close()
	}
	// The lines ending first, Through having exited, ends the tail.
	cancel()
	wg.Wait()
	if followErr != nil && !errors.Is(followErr, errSinkGone) {
		return followErr
	}
	return linesErr
}

// tailer follows the file at path as tail -F does and writes its complete
// lines to w: the last lines of the file as it is, then each line appended
// later, and after a truncate, a remove or a replace the new file from its
// start. A truncate shows as a file shorter than what was read of it, as it
// does to tail. One goroutine owns a tailer.
type tailer struct {
	path string
	w    io.Writer
	buf  []byte // read buffer, readChunk long

	file   *os.File    // the file followed; nil while path names none
	info   os.FileInfo // file's identity, to tell a replaced file apart
	offset int64       // bytes of file read so far
	held   []byte      // bytes read past the last newline: a line not ended
}

// run passes on the last n complete lines of the file at path, then follows
// it until ctx is done, which returns nil, or the watch, a read or a write
// fails.
func (t *tailer) run(ctx context.Context, watcher *fsnotify.Watcher, last int) error {
	defer t.drop()
	if err := t.start(last); err != nil {
		return err
	}
	dir := filepath.Dir(t.path)
	var recheck <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return fmt.Errorf("source: watch %s: closed", dir)
			}
			if !t.concerns(ev) {
				continue
			}
			if ev.Has(fsnotify.Create | fsnotify.Remove | fsnotify.Rename) {
				recheck = time.After(recheckDelay)
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return fmt.Errorf("source: watch %s: closed", dir)
			}
			// An overflow lost events, not lines: a sync catches up.
			if !errors.Is(err, fsnotify.ErrEventOverflow) {
				return fmt.Errorf("source: watch %s: %w", dir, err)
			}
		case <-recheck:
			recheck = nil
		}
		if err := t.sync(); err != nil {
			return err
		}
	}
}

// concerns reports whether ev may change what path names: an event on path
// itself, or a create, remove or rename of any name in its directory, as a
// file renamed over path may show only under its old name.
func (t *tailer) concerns(ev fsnotify.Event) bool {
	return ev.Name == t.path || ev.Has(fsnotify.Create|fsnotify.Remove|fsnotify.Rename)
}

// start opens the file at path, when there is one, and passes on its last
// n complete lines.
func (t *tailer) start(n int) error {
	if err := t.open(); err != nil || t.file == nil {
		return err
	}
	from, err := t.lastLinesOffset(n)
	if err != nil {
		return fmt.Errorf("source: follow: %w", err)
	}
	t.offset = from
	return t.read()
}

// sync passes on what changed at path since the last look: the lines
// appended to the file, or after a truncate, a remove or a replace, the new
// file from its start. A line held from the old content is dropped.
func (t *tailer) sync() error {
	info, err := os.Stat(t.path)
	exists := err == nil
	if !exists && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("source: follow: %w", err)
	}
	if t.file != nil && exists && os.SameFile(info, t.info) {
		if info.Size() < t.offset {
			t.offset, t.held = 0, t.held[:0]
		}
		return t.read()
	}
	if t.file != nil {
		// Removed or replaced: pass on what was written before, then let go.
		if err := t.read(); err != nil {
			return err
		}
		t.drop()
	}
	if !exists {
		return nil
	}
	if err := t.open(); err != nil || t.file == nil {
		return err
	}
	return t.read()
}

// open opens the file at path, if there is one, to be read from its start.
func (t *tailer) open() error {
	f, err := os.Open(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("source: follow: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("source: follow: %w", err)
	}
	t.file, t.info, t.offset = f, info, 0
	return nil
}

// drop closes the file followed, if any, and forgets the line it held.
func (t *tailer) drop() {
	if t.file != nil {
		_ = t.file.Close()
	}
	t.file, t.info, t.offset, t.held = nil, nil, 0, t.held[:0]
}

// lastLinesOffset returns where the last n complete lines of the open file
// start: past the newline before them, or 0 when the file has no more than
// n. With n at 0 it is the end of the last complete line, so a line still
// being written is read whole. A file that shrinks under the scan starts at
// 0, and the next sync sees the truncate.
func (t *tailer) lastLinesOffset(n int) (int64, error) {
	seen := 0
	for end := t.info.Size(); end > 0; {
		start := max(end-int64(len(t.buf)), 0)
		chunk := t.buf[:end-start]
		if _, err := t.file.ReadAt(chunk, start); errors.Is(err, io.EOF) {
			return 0, nil
		} else if err != nil {
			return 0, err
		}
		// The newline that ends the last complete line is the first one
		// seen; the one before the n lines is number n+1.
		for i := len(chunk) - 1; i >= 0; i-- {
			if chunk[i] == '\n' {
				if seen++; seen == n+1 {
					return start + int64(i) + 1, nil
				}
			}
		}
		end = start
	}
	return 0, nil
}

// read passes on what the file holds past offset.
func (t *tailer) read() error {
	for {
		n, err := t.file.ReadAt(t.buf, t.offset)
		t.offset += int64(n)
		if passErr := t.pass(t.buf[:n]); passErr != nil {
			return passErr
		}
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("source: follow: %w", err)
		}
	}
}

// pass writes the lines chunk ends, the held line first, to w and holds the
// bytes after the last newline.
func (t *tailer) pass(chunk []byte) error {
	if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
		if err := t.write(t.held, chunk[:i+1]); err != nil {
			return err
		}
		t.held, chunk = t.held[:0], chunk[i+1:]
	}
	t.held = append(t.held, chunk...)
	if len(t.held) > maxHeld {
		err := t.write(t.held)
		t.held = t.held[:0]
		return err
	}
	return nil
}

// write writes parts to w in order.
func (t *tailer) write(parts ...[]byte) error {
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		if _, err := t.w.Write(p); err != nil {
			return fmt.Errorf("%w: %w", errSinkGone, err)
		}
	}
	return nil
}
