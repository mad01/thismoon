package evalbatch

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// The entries the package owns in the output directory. lockFile sits
// beside stateDir, not in it, so the store never lists it.
const (
	stateDir  = "state"
	batchFile = "batch.json"
	lockFile  = "batch.lock"
)

// lockDir takes the output directory for b until Close, or fails at once
// when another process holds it. Two processes in one directory would each
// read the other's runs in flight as rounds a stop cut short, and pay for
// them again.
func (b *Batch) lockDir() error {
	fl := flock.New(filepath.Join(b.cfg.Dir, lockFile))
	locked, err := fl.TryLock()
	if err != nil {
		return fmt.Errorf("lock %s: %w", b.cfg.Dir, err)
	}
	if !locked {
		return fmt.Errorf("another run holds %s; wait for it to end or %s", b.cfg.Dir, b.pickNew())
	}
	b.lock = fl
	return nil
}

// Close lets go of the output directory Open took.
func (b *Batch) Close() error {
	if b.lock == nil {
		return nil
	}
	err := b.lock.Unlock()
	b.lock = nil
	return err
}

// pickNew is the advice a refusal ends with.
func (b *Batch) pickNew() string {
	return "pick a new " + cmp.Or(b.cfg.DirFlag, "directory")
}

// claim writes b's batch.json, after checking the batch the directory
// held, if any (resume). A directory with job state and no batch.json is
// refused, since nothing says what its jobs were asked with.
func (b *Batch) claim() error {
	path := filepath.Join(b.cfg.Dir, batchFile)
	saved, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, serr := os.Stat(filepath.Join(b.cfg.Dir, stateDir)); serr == nil {
			return fmt.Errorf("%s holds job state but no %s; %s", b.cfg.Dir, batchFile, b.pickNew())
		}
	case err != nil:
		return err
	default:
		if err := b.resume(path, saved); err != nil {
			return err
		}
	}
	data, err := batchJSON(b.cfg.Fingerprint, b.started)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

// resume checks saved, the batch.json at path, against the fingerprint
// (Config.Resumable) and keeps its start time.
func (b *Batch) resume(path string, saved []byte) error {
	var held struct {
		Started time.Time `json:"started"`
	}
	if err := json.Unmarshal(saved, &held); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	diffs, err := b.cfg.Resumable(saved)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if len(diffs) > 0 {
		return fmt.Errorf("cannot resume %s, its saved results were sent another batch: %s; %s",
			b.cfg.Dir, strings.Join(diffs, "; "), b.pickNew())
	}
	if !held.Started.IsZero() {
		b.started = held.Started
	}
	b.resumed = true
	return nil
}

// batchJSON is batch.json: fingerprint, a JSON object, with "started"
// added as its last field. Adding it to the bytes keeps the fingerprint's
// own field order, so the file reads as the caller's struct does.
func batchJSON(fingerprint any, started time.Time) ([]byte, error) {
	data, err := json.Marshal(fingerprint)
	if err != nil {
		return nil, fmt.Errorf("evalbatch: fingerprint: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, errors.New("evalbatch: the fingerprint is not a JSON object")
	}
	if _, ok := fields["started"]; ok {
		return nil, errors.New(
			"evalbatch: the fingerprint has a started field, which batch.json keeps itself",
		)
	}
	at, err := json.Marshal(started)
	if err != nil {
		return nil, err
	}
	obj := bytes.TrimSuffix(data, []byte("}"))
	if len(fields) > 0 {
		obj = append(obj, ',')
	}
	obj = append(append(append(obj, `"started":`...), at...), '}')
	var out bytes.Buffer
	if err := json.Indent(&out, obj, "", "  "); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// writeFileAtomic writes data to path through a temp file, synced, and a
// rename, then syncs the directory, so neither a kill nor a power loss
// leaves the file half written or empty.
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
	if err := errors.Join(err, tmp.Close()); err != nil {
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
	return errors.Join(d.Sync(), d.Close())
}

// ChangedIDs names, in id order, each id of saved that now leaves out or
// defines differently, for a Resumable that compares entries by id, such
// as cases or models. An id only now has is no change: a rerun may add
// jobs. change says how a definition differs, or "" when it does not.
func ChangedIDs[T any](
	kind string,
	saved, now map[string]T,
	change func(saved, now T) string,
) []string {
	var out []string
	for _, id := range slices.Sorted(maps.Keys(saved)) {
		def, ok := now[id]
		if !ok {
			out = append(out, fmt.Sprintf("%s %s is not selected", kind, id))
		} else if how := change(saved[id], def); how != "" {
			out = append(out, fmt.Sprintf("%s %s: %s", kind, id, how))
		}
	}
	return out
}
