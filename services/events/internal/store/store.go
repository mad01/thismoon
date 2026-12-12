// Package store is the single source of truth for events: per-source in-memory
// ring buffers guarded by a mutex, each persisted to its own append-only JSONL
// file. The serve process owns the only Store; HTTP handlers append and query
// through these methods (docs/adr/0037).
package store

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mad01/thismoon/services/events/internal/event"
)

// sourcesSubdir holds one <sanitizedSource>.jsonl file per source under the workdir.
const sourcesSubdir = "sources"

// lostFile, in the workdir, holds the lost mark: {"lost_id":"<event id>"}.
const lostFile = "feed-lost.json"

// compactFactor triggers a rewrite once a file is estimated to hold more than
// compactFactor times the events its source holds in memory (at least
// PerSourceCap), bounding the append-only growth.
const compactFactor = 1.5

// Defaults for the Options fields a caller leaves at zero or below.
const (
	DefaultPerSourceCap = 500
	DefaultGlobalCap    = 1500
	DefaultKindKeep     = 168 * time.Hour
	DefaultKindCap      = 20000
)

// FeedHead is the after value that asks Feed for no events and the newest id,
// so a new reader starts at the head of the stream.
const FeedHead = "head"

// Options sets a store's caps and clock. A field at zero or below takes its
// default.
type Options struct {
	// PerSourceCap is how many of its newest events a source keeps, with a
	// kind or not.
	PerSourceCap int
	// GlobalCap is the most events one Query or Feed call returns.
	GlobalCap int
	// KindKeep is how long an event with a kind stays once it falls out of
	// its source's newest PerSourceCap events.
	KindKeep time.Duration
	// KindCap is the most events with a kind one source keeps.
	KindCap int
	// Now is the clock; nil means the wall clock in UTC.
	Now func() time.Time
}

// withDefaults returns o with each unset field at its default.
func (o Options) withDefaults() Options {
	if o.PerSourceCap <= 0 {
		o.PerSourceCap = DefaultPerSourceCap
	}
	if o.GlobalCap <= 0 {
		o.GlobalCap = DefaultGlobalCap
	}
	if o.KindKeep <= 0 {
		o.KindKeep = DefaultKindKeep
	}
	if o.KindCap <= 0 {
		o.KindCap = DefaultKindCap
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	return o
}

// SourceCount is one source and how many events it currently holds in memory.
type SourceCount struct {
	Source string `json:"source"`
	Count  int    `json:"count"`
}

// Filter selects events for Query. Zero values mean "no constraint".
type Filter struct {
	Source  string    // exact source (sanitized before matching); empty = all sources
	Level   string    // exact level
	Kind    string    // exact kind; events with no kind never match a non-empty Kind
	Q       string    // case-insensitive substring over title+message+component+tags
	Since   time.Time // return only events stamped at or after this time
	AfterID string    // return only events with ID strictly greater than this (exclusive); the tailing cursor
	Before  string    // return only events with ID strictly less than this (exclusive); the backward-paging cursor
	Limit   int       // max events returned; <=0 or > globalCap means globalCap
}

// Store keeps a bounded, time-ordered slice per source and appends each new
// event to that source's JSONL file.
type Store struct {
	mu        sync.Mutex
	dir       string
	opts      Options
	rand      io.Reader
	data      map[string]*[]event.Event // source -> events, oldest→newest, cut by trim
	diskLines map[string]int            // estimated line count on disk per source
	// keys maps source -> key -> event id for the keyed events in data, so a
	// repeated key finds the event it names. Each change to data's slices
	// keeps it in step: load, hold (the cut in Append) and Purge. compact
	// rewrites only the file, so it leaves keys alone.
	keys map[string]map[string]string
	// lastID is the newest id the store has stamped or loaded. Append stamps
	// each new event above it, so ids rise even when the clock steps back,
	// and Feed hands it out as the cursor when it has nothing newer.
	lastID string
	// lostID is the lost mark: the newest id of an event with a kind that
	// left the store, dropped by trim (at an append or at load) or purged. A
	// feed reader whose cursor is below it missed that event. It survives a
	// restart two ways: saveLost writes it to lostFile before a rewrite or a
	// purge erases a dropped event's line, and load trims a line still in its
	// file again, which raises the mark again.
	lostID string
	// lostUnsaved reports that lostID has risen since saveLost last wrote it.
	lostUnsaved bool
	lostPath    string // <workdir>/lostFile
	// changed closes at the next append of an event with a kind; Changed
	// hands it out.
	changed chan struct{}
	// openLine and truncate are os.OpenFile for appending and os.Truncate: a
	// seam for a test that fails a step of appendLine.
	openLine func(path string) (lineFile, error)
	truncate func(path string, size int64) error
}

// lostMark is the content of lostFile.
type lostMark struct {
	LostID string `json:"lost_id"`
}

// New loads the store from <workdir>/sources/*.jsonl and the lost mark from
// <workdir>/feed-lost.json, creating the directory if needed. A missing
// directory or mark file yields an empty store or no mark (not an error).
func New(workdir string, opts Options) (*Store, error) {
	dir := filepath.Join(workdir, sourcesSubdir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create workdir: %w", err)
	}
	s := &Store{
		dir:       dir,
		opts:      opts.withDefaults(),
		rand:      rand.Reader,
		data:      map[string]*[]event.Event{},
		diskLines: map[string]int{},
		keys:      map[string]map[string]string{},
		lostPath:  filepath.Join(workdir, lostFile),
		changed:   make(chan struct{}),
		openLine:  openLineFile,
		truncate:  os.Truncate,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// load reads the lost mark, then the source files, and saves the mark if
// the trim at load raised it. An unreadable mark file does not stop the
// store: it counts as a mark at the newest id loaded, the safe side, since
// any event up to there may have been dropped, and the save rewrites it.
func (s *Store) load() error {
	lost, lostErr := readLost(s.lostPath)
	s.lostID = lost
	if err := s.loadSources(); err != nil {
		return err
	}
	if lostErr != nil {
		log.Printf("events: read %s: %v; every cursor below the newest id now reads a gap",
			lostFile, lostErr)
		s.lostID = max(s.lostID, s.lastID)
		s.lostUnsaved = true
	}
	if err := s.saveLost(); err != nil {
		// The trimmed lines are still in their files, so the next load finds
		// them again; a rewrite retries the save first.
		log.Printf("events: %v", err)
	}
	return nil
}

// readLost returns the lost mark lostFile at path holds; a missing file holds
// none.
func readLost(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var mark lostMark
	if err := json.Unmarshal(raw, &mark); err != nil {
		return "", err
	}
	if mark.LostID != "" && !event.IsID(mark.LostID) {
		return "", fmt.Errorf("lost_id %q is not an event id", mark.LostID)
	}
	return mark.LostID, nil
}

// loadSources reads every sources/*.jsonl file and keeps what trim keeps of
// each, then the later of two events with one key. A malformed line is
// logged and skipped, not fatal. The clock is read only when there is a
// file, so an empty store spends no tick of a test clock.
func (s *Store) loadSources() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read sources dir: %w", err)
	}
	var now time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		src := strings.TrimSuffix(e.Name(), ".jsonl")
		evs, lines, err := readJSONL(filepath.Join(s.dir, e.Name()))
		if err != nil {
			log.Printf("events: load %s: %v", e.Name(), err)
			continue
		}
		if now.IsZero() {
			now = s.opts.Now().UTC()
		}
		for _, ev := range evs {
			s.lastID = max(s.lastID, ev.ID)
		}
		kept, dropped := s.trim(evs, now)
		s.markLost(dropped)
		kept = laterPerKey(kept)
		s.data[src] = &kept
		s.diskLines[src] = lines
		s.indexKeys(src, kept)
	}
	return nil
}

// laterPerKey cuts evs, one source's events oldest first, to the later of
// each set of events that share a key, in place. Memory holds one event per
// key, the later one; an earlier line trim kept is most often an append whose
// line stayed in the file after its error.
func laterPerKey(evs []event.Event) []event.Event {
	last := map[string]int{}
	for i, ev := range evs {
		if ev.Key != "" {
			last[ev.Key] = i
		}
	}
	n := 0
	for i, ev := range evs {
		if ev.Key == "" || last[ev.Key] == i {
			evs[n] = ev
			n++
		}
	}
	clear(evs[n:])
	return evs[:n]
}

// readJSONL parses one JSONL file, returning the valid events (oldest→newest as
// written) and the total count of non-empty lines (the on-disk estimate used for
// compaction). Malformed lines are logged and skipped.
func readJSONL(path string) ([]event.Event, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()

	var evs []event.Event
	lines := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		lines++
		var ev event.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			log.Printf("events: skip malformed line in %s: %v", filepath.Base(path), err)
			continue
		}
		evs = append(evs, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("scan %s: %w", filepath.Base(path), err)
	}
	return evs, lines, nil
}

// ErrInvalid marks an error Append returns for an event it refuses (no
// source or title, a bad level, kind or key), as opposed to a fault of the
// store. Match it with errors.Is; the message is the reason alone.
var ErrInvalid = errors.New("events: invalid event")

// invalidError is a reason Append refuses an event. errors.Is matches it to
// ErrInvalid and to the reason, and it prints as the reason.
type invalidError struct{ reason error }

func (e invalidError) Error() string   { return e.reason.Error() }
func (e invalidError) Unwrap() []error { return []error{e.reason, ErrInvalid} }

// Append validates ev and stores it, unless ev carries a key its source
// already holds: then it returns the held event with created false and writes
// nothing. An event with no key is always stored. A refused event's error
// matches ErrInvalid; any other error is a fault of the store.
//
// A stored event gets Time and ID stamped, one JSON line appended to the
// source file, and a place in the in-memory slice, which trim then cuts. The
// line is written before memory changes, and a failed append takes its line
// back, so the error leaves no key held and no line behind. If taking the
// line back fails too, the event stays stored in memory as on disk, so a
// retry with its key finds it, and Append still returns the error. When the
// file grows past compactFactor times the events held in memory it is
// rewritten atomically from them; a failed rewrite is logged, not returned,
// since the event is stored. Each stored event with a kind wakes the readers
// waiting on Changed; a plain event wakes none, since Feed never returns one.
func (s *Store) Append(ev event.Event) (stored event.Event, created bool, err error) {
	if err := ev.Validate(); err != nil {
		return event.Event{}, false, invalidError{err}
	}
	src, err := event.SanitizeSource(ev.Source)
	if err != nil {
		return event.Event{}, false, invalidError{err}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if held, ok := s.heldByKey(src, ev.Key); ok {
		return held, false, nil
	}

	now := s.opts.Now().UTC()
	ev.Time = s.nextStamp(now)
	ev.Level = event.NormalizeLevel(ev.Level)
	ev.Source = src
	ev.ID = event.NewID(ev.Time, s.rand)

	onDisk, writeErr := s.appendLine(src, ev)
	if writeErr != nil && !onDisk {
		return event.Event{}, false, writeErr
	}
	s.lastID = ev.ID
	s.diskLines[src]++
	held := s.hold(src, ev, now)
	if ev.Kind != "" {
		close(s.changed)
		s.changed = make(chan struct{})
	}
	if writeErr != nil {
		return event.Event{}, false, writeErr
	}
	if s.diskLines[src] > int(float64(max(held, s.opts.PerSourceCap))*compactFactor) {
		if err := s.compact(src); err != nil {
			log.Printf("events: rewrite %s, retried at its next append: %v", src, err)
		}
	}
	return ev, true, nil
}

// nextStamp returns the time to stamp a new event with: now, or one
// nanosecond past the newest id when the clock has stepped back to or behind
// it. An id is the stamp's unix nanoseconds at a fixed width plus a random
// tail, so a later stamp always sorts above every id the store holds and a
// feed reader's cursor never passes a new event.
func (s *Store) nextStamp(now time.Time) time.Time {
	last, ok := event.TimeFromID(s.lastID)
	if ok && !now.After(last) {
		return last.Add(time.Nanosecond)
	}
	return now
}

// hold adds ev to its source's slice and key map, then cuts the slice with
// trim, frees the keys of the events it drops and marks a dropped kind
// event as lost. It returns how many events the source holds after the cut.
func (s *Store) hold(src string, ev event.Event, now time.Time) int {
	sl := s.data[src]
	if sl == nil {
		empty := make([]event.Event, 0, 1)
		sl = &empty
		s.data[src] = sl
	}
	*sl = append(*sl, ev)
	s.holdKey(src, ev)
	kept, dropped := s.trim(*sl, now)
	*sl = kept
	s.forgetKeys(src, dropped)
	s.markLost(dropped)
	return len(kept)
}

// trim cuts evs, one source's events oldest first, to the events the store
// keeps at now. It works in place and returns the kept events and a copy of
// the dropped ones. A source keeps its newest PerSourceCap events, with a
// kind or not. An older event with a kind stays until it is older than
// KindKeep, while the source holds no more than KindCap events with a kind,
// counted from the newest. So a source holds at most PerSourceCap + KindCap
// events.
func (s *Store) trim(evs []event.Event, now time.Time) (kept, dropped []event.Event) {
	tail := len(evs) - s.opts.PerSourceCap
	if tail <= 0 {
		return evs, nil
	}
	room := s.opts.KindCap // kind events the older part may keep
	for _, ev := range evs[tail:] {
		if ev.Kind != "" {
			room--
		}
	}
	keepFrom := now.Add(-s.opts.KindKeep)
	inWindow := func(ev event.Event) bool {
		return ev.Kind != "" && !ev.Time.Before(keepFrom)
	}
	newer := 0 // kind events in the window, at or past the event the loop is on
	for _, ev := range evs[:tail] {
		if inWindow(ev) {
			newer++
		}
	}
	n := 0
	for _, ev := range evs[:tail] {
		if inWindow(ev) {
			newer-- // now counts the kind events in the window newer than ev
			if newer < room {
				evs[n] = ev
				n++
				continue
			}
		}
		dropped = append(dropped, ev)
	}
	n += copy(evs[n:], evs[tail:])
	clear(evs[n:])
	return evs[:n], dropped
}

// markLost raises lostID to the newest event with a kind in dropped, events
// trim cut that a feed reader may not have read yet.
func (s *Store) markLost(dropped []event.Event) {
	for _, ev := range dropped {
		if ev.Kind != "" && ev.ID > s.lostID {
			s.lostID = ev.ID
			s.lostUnsaved = true
		}
	}
}

// saveLost writes the lost mark to lostFile when it has risen since the last
// save, and does nothing otherwise. Every step that erases a dropped event's
// line from its file (a rewrite, a purge) calls it first and stops when it
// fails, so a restart never forgets a drop.
func (s *Store) saveLost() error {
	if !s.lostUnsaved {
		return nil
	}
	raw, err := json.Marshal(lostMark{LostID: s.lostID})
	if err != nil {
		return fmt.Errorf("marshal lost mark: %w", err)
	}
	if err := writeFileAtomic(s.lostPath, append(raw, '\n')); err != nil {
		return fmt.Errorf("save lost mark: %w", err)
	}
	s.lostUnsaved = false
	return nil
}

// heldByKey returns the event src holds under key. An empty key names nothing.
func (s *Store) heldByKey(src, key string) (event.Event, bool) {
	if key == "" {
		return event.Event{}, false
	}
	id, ok := s.keys[src][key]
	if !ok {
		return event.Event{}, false
	}
	sl := s.data[src]
	if sl == nil {
		return event.Event{}, false
	}
	// Newest first: a repeated key most often names a recent event.
	for i := len(*sl) - 1; i >= 0; i-- {
		if (*sl)[i].ID == id {
			return (*sl)[i], true
		}
	}
	return event.Event{}, false
}

// holdKey records that ev's key, if it has one, names ev.
func (s *Store) holdKey(src string, ev event.Event) {
	if ev.Key == "" {
		return
	}
	held := s.keys[src]
	if held == nil {
		held = map[string]string{}
		s.keys[src] = held
	}
	held[ev.Key] = ev.ID
}

// forgetKeys frees the keys of evs, events leaving memory. A key that names
// another event stays held.
func (s *Store) forgetKeys(src string, evs []event.Event) {
	held := s.keys[src]
	for _, ev := range evs {
		if ev.Key != "" && held[ev.Key] == ev.ID {
			delete(held, ev.Key)
		}
	}
	if len(held) == 0 {
		delete(s.keys, src)
	}
}

// indexKeys rebuilds src's key map from evs, the events src holds in memory.
func (s *Store) indexKeys(src string, evs []event.Event) {
	delete(s.keys, src)
	for _, ev := range evs {
		s.holdKey(src, ev)
	}
}

// lineFile is the part of an *os.File that appendLine uses.
type lineFile interface {
	io.Writer
	Stat() (fs.FileInfo, error)
	Sync() error
	Close() error
}

// openLineFile opens a source file for appending, creating it if needed.
func openLineFile(path string) (lineFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// appendLine writes one JSON event line to the source file (O(1) append) and
// syncs it. When the write, the sync or the close fails, it cuts the file
// back to its size before the write, so the error leaves no line behind.
// onDisk reports that the whole line stayed in the file anyway, because the
// cut failed too.
func (s *Store) appendLine(src string, ev event.Event) (onDisk bool, err error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return false, fmt.Errorf("marshal event: %w", err)
	}
	raw = append(raw, '\n')
	path := s.filePath(src)
	f, err := s.openLine(path)
	if err != nil {
		return false, fmt.Errorf("open source file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return false, fmt.Errorf("stat source file: %w", err)
	}
	n, err := f.Write(raw)
	if err != nil {
		err = fmt.Errorf("append event: %w", err)
	} else if err = f.Sync(); err != nil {
		err = fmt.Errorf("sync source file: %w", err)
	}
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("close source file: %w", cerr)
	}
	if err == nil {
		return false, nil
	}
	if terr := s.truncate(path, info.Size()); terr != nil {
		return n == len(raw), errors.Join(err, fmt.Errorf("take back the line: %w", terr))
	}
	return false, err
}

// compact rewrites a source file atomically from the trimmed in-memory slice,
// shrinking it back to the events memory holds. It saves the lost mark first,
// since the rewrite erases the lines of dropped events that load would
// otherwise trim again.
func (s *Store) compact(src string) error {
	if err := s.saveLost(); err != nil {
		return err
	}
	var buf bytes.Buffer
	sl := s.data[src]
	if sl != nil {
		for _, ev := range *sl {
			raw, err := json.Marshal(ev)
			if err != nil {
				return fmt.Errorf("marshal event: %w", err)
			}
			buf.Write(raw)
			buf.WriteByte('\n')
		}
	}
	if err := writeFileAtomic(s.filePath(src), buf.Bytes()); err != nil {
		return fmt.Errorf("rewrite source file: %w", err)
	}
	if sl != nil {
		s.diskLines[src] = len(*sl)
	} else {
		s.diskLines[src] = 0
	}
	return nil
}

// writeFileAtomic writes data to a temp file beside path, syncs it and
// renames it into place, then syncs the directory so the rename is on disk
// too. A reader sees the old file or the new one, never half. The temp name
// starts with a dot and ends in random digits, so load never reads it as a
// source.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // a no-op once the rename is done
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o644) // CreateTemp makes 0600; the store's files are 0644
	}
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

// Query merges events across sources (or one source if Filter.Source is set),
// applies the filters, and returns them newest-first, capped to the limit.
func (s *Store) Query(f Filter) []event.Event {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []event.Event
	collect := func(sl *[]event.Event) {
		for _, ev := range *sl {
			if f.Level != "" && ev.Level != f.Level {
				continue
			}
			if f.Kind != "" && ev.Kind != f.Kind {
				continue
			}
			if ev.Time.Before(f.Since) {
				continue
			}
			if f.AfterID != "" && ev.ID <= f.AfterID {
				continue
			}
			if f.Before != "" && ev.ID >= f.Before {
				continue
			}
			if f.Q != "" && !matchQ(ev, f.Q) {
				continue
			}
			out = append(out, ev)
		}
	}

	if f.Source != "" {
		if src, err := event.SanitizeSource(f.Source); err == nil {
			if sl := s.data[src]; sl != nil {
				collect(sl)
			}
		}
	} else {
		for _, sl := range s.data {
			collect(sl)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })

	limit := s.capLimit(f.Limit)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// capLimit maps a requested limit to the one a call uses: GlobalCap when the
// request is zero, below zero or above it.
func (s *Store) capLimit(limit int) int {
	if limit <= 0 || limit > s.opts.GlobalCap {
		return s.opts.GlobalCap
	}
	return limit
}

// Feed returns the events with a kind and an id above after, oldest first,
// across all sources: at most limit of them, or GlobalCap when limit is zero,
// below zero or above it. An empty after reads from the oldest event held.
// cursor is the after to pass next: the last event's id on a full page, so
// the next call goes on from there; else the newest id the store has stamped,
// so a reader's cursor stays fresh on a quiet stream; else after. FeedHead
// as after returns no events and the newest id. The store tracks no reader:
// the reader holds its cursor and learns of a loss from gap (docs/adr/0061).
//
// gap reports that the reader missed an event: after is below the lost mark,
// the newest id of an event with a kind that left the store, dropped by trim
// or purged. A cursor at or above the mark missed nothing, and an empty after
// has read nothing, so neither is a gap; a plain event's id is a cursor like
// any other.
//
// The rule holds across a restart. The mark is saved in feed-lost.json before
// a rewrite or a purge erases a dropped event's line, and load trims each
// line still in its file again, events that aged out while the service was
// down included, which raises the mark again. A kind event load keeps is
// still there to read. So after a restart, as before it, the cursors that
// may have missed an event are those below the mark. An unreadable
// feed-lost.json counts as a mark at the newest id loaded. A source file load
// cannot read at all is skipped with a log line, and its events leave no
// mark.
func (s *Store) Feed(after string, limit int) (evs []event.Event, cursor string, gap bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if after == FeedHead {
		return nil, s.lastID, false
	}
	for _, sl := range s.data {
		for _, ev := range *sl {
			if ev.Kind != "" && ev.ID > after {
				evs = append(evs, ev)
			}
		}
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].ID < evs[j].ID })

	gap = after != "" && after < s.lostID
	if limit = s.capLimit(limit); len(evs) >= limit {
		evs = evs[:limit]
		return evs, evs[limit-1].ID, gap
	}
	if s.lastID != "" {
		return evs, s.lastID, gap
	}
	return evs, after, gap
}

// Changed returns a channel that closes at the next append of an event with
// a kind, the only events Feed returns; a plain append leaves it open. A
// reader that found nothing new waits on it, then calls Feed and Changed
// again. Take the channel before the Feed call, so an append between the two
// still wakes it.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// matchQ reports whether q (case-insensitive) is a substring of any searchable
// field: title, message, component, or any tag key/value.
func matchQ(ev event.Event, q string) bool {
	q = strings.ToLower(q)
	if strings.Contains(strings.ToLower(ev.Title), q) ||
		strings.Contains(strings.ToLower(ev.Message), q) ||
		strings.Contains(strings.ToLower(ev.Component), q) {
		return true
	}
	for k, v := range ev.Tags {
		if strings.Contains(strings.ToLower(k), q) || strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

// Purge removes events from one source and returns how many were dropped.
// An empty before removes the source entirely (memory + file); otherwise only
// events with ID <= before are dropped and the file is rewritten atomically.
// Purging an unknown source is a no-op, not an error. A purged event with a
// kind raises the lost mark, so a feed reader that had not read it gets a
// gap; when the mark cannot be saved, Purge removes nothing and returns the
// error.
func (s *Store) Purge(source, before string) (int, error) {
	src, err := event.SanitizeSource(source)
	if err != nil {
		return 0, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	sl := s.data[src]
	if sl == nil {
		return 0, nil
	}

	var purged, kept []event.Event
	for _, ev := range *sl {
		if before == "" || ev.ID <= before {
			purged = append(purged, ev)
		} else {
			kept = append(kept, ev)
		}
	}
	s.markLost(purged)
	if err := s.saveLost(); err != nil {
		return 0, err
	}

	if before == "" {
		delete(s.data, src)
		delete(s.diskLines, src)
		delete(s.keys, src)
		if err := os.Remove(s.filePath(src)); err != nil && !os.IsNotExist(err) {
			return 0, fmt.Errorf("remove source file: %w", err)
		}
		return len(purged), nil
	}

	*sl = kept
	s.indexKeys(src, kept)
	if err := s.compact(src); err != nil {
		return 0, err
	}
	return len(purged), nil
}

// Sources lists each source with its in-memory event count, sorted by name.
func (s *Store) Sources() []SourceCount {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SourceCount, 0, len(s.data))
	for src, sl := range s.data {
		n := 0
		if sl != nil {
			n = len(*sl)
		}
		out = append(out, SourceCount{Source: src, Count: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}

func (s *Store) filePath(src string) string {
	return filepath.Join(s.dir, src+".jsonl")
}
