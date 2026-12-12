package workflow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// FileStore keeps each run as a JSON file, <id>.json, in one directory. It
// is safe for concurrent use: each save writes its own temp file and
// renames it into place, then syncs the directory, so it survives a power
// loss. A delete syncs the directory too.
type FileStore struct {
	dir string
}

// NewFileStore returns a FileStore in dir, creating dir when it is
// missing. It removes the temp files a crash mid-save left behind; with
// one writer per store (docs/adr/0037), no save is under way then.
func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("workflow: create store dir: %w", err)
	}
	if err := removeTemps(dir); err != nil {
		return nil, err
	}
	return &FileStore{dir: dir}, nil
}

const fileExt = ".json"

// idPattern matches a valid run id. It has no upper case, so it names one
// file on a file system that ignores case, and no path separator or
// leading dot.
const idPattern = `[a-z0-9][a-z0-9._-]{0,127}`

var (
	validID = regexp.MustCompile(`^` + idPattern + `$`)
	// tempName matches a temp file of writeFileAtomic: a dot, the file
	// name, a dot and the digits os.CreateTemp adds.
	tempName = regexp.MustCompile(`^\.` + idPattern + regexp.QuoteMeta(fileExt) + `\.[0-9]+$`)
)

// checkID returns an error when id is not a valid run id: 1 to 128
// lower-case letters, digits, '.', '_' or '-', starting with a letter or
// digit.
func checkID(id string) error {
	if !validID.MatchString(id) {
		return fmt.Errorf("workflow: run id %q is not valid: "+
			"use 1 to 128 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit", id)
	}
	return nil
}

// removeTemps removes the temp files of writeFileAtomic in dir.
func removeTemps(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("workflow: read store dir: %w", err)
	}
	for _, ent := range entries {
		if !ent.Type().IsRegular() || !tempName.MatchString(ent.Name()) {
			continue
		}
		err := os.Remove(filepath.Join(dir, ent.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("workflow: remove temp file: %w", err)
		}
	}
	return nil
}

// Load returns the saved run with id.
func (s *FileStore) Load(id string) ([]byte, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("workflow: read run %s: %w", id, err)
	}
	return data, nil
}

// Save writes the run with id to a temp file beside its file and renames
// it into place, so a reader sees the old run or the new one, never half.
func (s *FileStore) Save(id string, data []byte) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("workflow: write run %s: %w", id, err)
	}
	return nil
}

// Delete removes the run with id and syncs the directory, so the removal
// survives a power loss. An id it does not hold is no error, and the
// directory is synced then too, so a repeat after a failed sync is safe.
func (s *FileStore) Delete(id string) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		err = syncDir(s.dir)
	}
	if err != nil {
		return fmt.Errorf("workflow: delete run %s: %w", id, err)
	}
	return nil
}

// List returns the ids of every saved run.
func (s *FileStore) List() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("workflow: list runs: %w", err)
	}
	var ids []string
	for _, ent := range entries {
		id, ok := strings.CutSuffix(ent.Name(), fileExt)
		if ok && ent.Type().IsRegular() && validID.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// path returns the file of the run id. The id is checked here too, since
// a caller can use a FileStore without an Engine.
func (s *FileStore) path(id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, id+fileExt), nil
}

// writeFileAtomic writes data to a temp file beside path, syncs it and
// renames it into place, then syncs the directory so the rename is on
// disk too. The temp name starts with a dot, so a list skips it.
func writeFileAtomic(path string, data []byte) error {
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
