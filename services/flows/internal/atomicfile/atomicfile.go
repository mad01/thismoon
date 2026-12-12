// Package atomicfile saves the small state files of flows serve (the
// limiter's try counts, the feed cursor) so that a crash never leaves half
// a file: Write goes through a temp file beside the target and a rename,
// and RemoveTemps clears the temp files a crash mid-write left behind.
// Both assume one writer per state dir (docs/adr/0037).
package atomicfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// Write writes data to a temp file beside path, syncs it and renames it
// into place, then syncs the directory so the rename is on disk too. A
// reader sees the old file or the new one, never half.
func Write(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op once the rename is done
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

// RemoveTemps removes the temp files Write left beside path: a dot, the
// file name, a dot and the digits os.CreateTemp adds. Call it before the
// first Write, when no write is under way.
func RemoveTemps(path string) error {
	dir := filepath.Dir(path)
	tempName := regexp.MustCompile(`^\.` + regexp.QuoteMeta(filepath.Base(path)) + `\.[0-9]+$`)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read state dir: %w", err)
	}
	for _, ent := range entries {
		if !ent.Type().IsRegular() || !tempName.MatchString(ent.Name()) {
			continue
		}
		err := os.Remove(filepath.Join(dir, ent.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove temp file: %w", err)
		}
	}
	return nil
}

// syncDir flushes the entries of dir, such as a rename, to disk.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
