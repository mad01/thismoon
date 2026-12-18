// Package settings keeps the webkit UI settings that follow the user between
// .this hosts: one small JSON document d-man serves on every configured host,
// so a theme picked on one host is there on the next.
//
// The keys are the kit's own localStorage keys and every value is a string.
// Only keys in the value table are stored, and only with a value the kit
// accepts. Store holds the document in memory and saves it to one file.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"

	"github.com/mad01/thismoon/services/d-man/internal/atomicfile"
)

// Version is the document version d-man reads and writes.
const Version = 1

// fileMode is the settings file's mode: the root daemon writes it, and
// nothing in it is secret.
const fileMode = 0o644

// The kit's font-size bounds in px (webkit/src/size.ts).
const (
	sizeMin = 12
	sizeMax = 24
)

// families are the palette family names the kit ships, default first
// (webkit.Themes()). A drift test keeps the list equal to the kit's.
var families = []string{
	"default", "catppuccin", "gruvbox", "nord", "one", "rose-pine", "solarized", "tokyo-night",
}

// fonts are the font names the kit's font picker offers (FONT_STACKS in
// webkit/src/webkit.ts).
var fonts = []string{"Fira Code", "Inter", "Lexend", "Work Sans"}

// valueTable maps each stored key to the check its value must pass.
var valueTable = map[string]func(string) bool{
	"webkit-theme":         oneOf("light", "dark", "system"),
	"webkit-palette-light": oneOf(families...),
	"webkit-palette-dark":  oneOf(families...),
	"webkit-font":          oneOf(fonts...),
	"webkit-size":          wholeNumber(sizeMin, sizeMax),
	"webkit-fixation":      oneOf("true", "false"),
}

// ErrInvalid marks a patch the store refused: a known key with a value
// outside its set.
var ErrInvalid = errors.New("invalid setting")

// Document is the settings document on the wire and on disk.
type Document struct {
	V        int               `json:"v"`
	Settings map[string]string `json:"settings"`
}

func oneOf(values ...string) func(string) bool {
	return func(v string) bool { return slices.Contains(values, v) }
}

// wholeNumber accepts a base-10 integer in [lo, hi] written the way the kit
// writes one: no sign, no leading zero, no fraction.
func wholeNumber(lo, hi int) func(string) bool {
	return func(v string) bool {
		n, err := strconv.Atoi(v)
		return err == nil && strconv.Itoa(n) == v && n >= lo && n <= hi
	}
}

// Known reports whether key is a setting the store keeps.
func Known(key string) bool {
	_, ok := valueTable[key]
	return ok
}

// Valid reports whether value is one the kit accepts for the known key.
func Valid(key, value string) bool {
	check, ok := valueTable[key]
	return ok && check(value)
}

// The reasons Open does not read a settings file that is there. Each reads
// after the file's path.
var (
	// errNotRegular marks a symlink, a directory or any other entry but a
	// regular file.
	errNotRegular = errors.New("is not a regular file")
	// errNotOwn marks a hard link, or a file of a user other than root and
	// the folder's owner.
	errNotOwn = errors.New(
		"has more than one link, or is owned by neither root nor the folder's owner",
	)
)

// Store is the settings document in memory plus the file it is saved to.
// It is safe for concurrent use; patches are applied and saved one at a time.
//
// The root daemon keeps the file in the user's directory, so the store reads
// and writes it only through one handle on that directory (docs/adr/0011).
type Store struct {
	path string // the settings file, for messages and for opening dir
	name string // the file's name inside dir

	mu       sync.Mutex
	dir      *atomicfile.Dir // the file's directory; nil until it has been opened
	settings map[string]string
}

// Open loads the store saved at path. A missing file opens empty. A file
// that cannot be read or parsed, that holds another version, or that is not
// a regular file with one link, owned by root or the folder's owner, is
// logged to errLog and the store opens empty, so a bad settings file never
// keeps the front door down. Entries the value table refuses are dropped
// with a warning that names the key, never the value.
func Open(path string, errLog *log.Logger) *Store {
	s := &Store{path: path, name: filepath.Base(path), settings: map[string]string{}}
	data, err := s.read()
	if errors.Is(err, fs.ErrNotExist) {
		return s
	}
	if errors.Is(err, errNotRegular) || errors.Is(err, errNotOwn) {
		errLog.Printf("settings: %s %v; starting empty", path, err)
		return s
	}
	if err != nil {
		errLog.Printf("settings: %v; starting empty", err)
		return s
	}
	var doc Document
	if err := json.Unmarshal(data, &doc); err != nil {
		errLog.Printf("settings: %s is not a settings document; starting empty", path)
		return s
	}
	if doc.V != Version {
		errLog.Printf("settings: %s has version %d, want %d; starting empty", path, doc.V, Version)
		return s
	}
	for key, value := range doc.Settings {
		if reason := refusal(key, value); reason != "" {
			errLog.Printf("settings: %s: dropping %q: %s", path, key, reason)
			continue
		}
		s.settings[key] = value
	}
	return s
}

// refusal says why the store does not keep key=value, or "" when it does.
// It never repeats the value: the file may hold anything.
func refusal(key, value string) string {
	switch {
	case !Known(key):
		return "unknown key"
	case !Valid(key, value):
		return "value not accepted"
	}
	return ""
}

// read opens the file's directory and reads the file through it.
func (s *Store) read() ([]byte, error) {
	dir, err := s.openDir()
	if err != nil {
		return nil, err
	}
	return readRegular(dir.Root(), s.name)
}

// openDir returns the handle on the file's directory, opening it on first
// use. The caller holds s.mu, or is Open before the store is shared.
func (s *Store) openDir() (*atomicfile.Dir, error) {
	if s.dir != nil {
		return s.dir, nil
	}
	dir, err := atomicfile.OpenDir(filepath.Dir(s.path))
	if err != nil {
		return nil, err
	}
	s.dir = dir
	return dir, nil
}

// readRegular reads name from dir only when it is a regular file there with
// one link, owned by root or by dir's owner (mayRead). A symlink, even one to
// another file in dir, is refused, and so is a hard link, so root never reads
// a file dir's owner pointed it at: a link to a file only root may read has
// a second name. The open does not block, so a FIFO swapped in after the
// first look cannot stall the daemon, and the opened file must be the one
// the first look saw.
func readRegular(dir *os.Root, name string) ([]byte, error) {
	seen, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !seen.Mode().IsRegular() {
		return nil, errNotRegular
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
		return nil, errNotRegular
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

// mayRead is nil when root may read the opened file in folder: it has one
// link and is owned by root, which saves it, or by folder's owner, who may
// write it by hand. Otherwise it is errNotOwn.
func mayRead(file, folder fs.FileInfo) error {
	st, ok := file.Sys().(*syscall.Stat_t)
	folderSt, folderOK := folder.Sys().(*syscall.Stat_t)
	if !ok || !folderOK {
		return errNotOwn
	}
	if uint64(st.Nlink) != 1 || (st.Uid != 0 && st.Uid != folderSt.Uid) {
		return errNotOwn
	}
	return nil
}

// Document returns a copy of the current settings.
func (s *Store) Document() Document {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Document{V: Version, Settings: maps.Clone(s.settings)}
}

// Patch merges patch into the settings key by key, saves the result when it
// differs, and returns the full document after the merge. Unknown keys are
// dropped. A known key with a refused value fails the whole patch with
// ErrInvalid, and a failed save returns its error; either way the settings
// stay as they were.
func (s *Store) Patch(patch map[string]string) (Document, error) {
	for key, value := range patch {
		if Known(key) && !Valid(key, value) {
			return Document{}, fmt.Errorf("%w: %s=%q", ErrInvalid, key, value)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := maps.Clone(s.settings)
	for key, value := range patch {
		if Known(key) {
			next[key] = value
		}
	}
	if !maps.Equal(next, s.settings) {
		if err := s.save(Document{V: Version, Settings: next}); err != nil {
			return Document{}, err
		}
		s.settings = next
	}
	return Document{V: Version, Settings: maps.Clone(next)}, nil
}

func (s *Store) save(doc Document) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode settings: %w", err)
	}
	dir, err := s.openDir()
	if err != nil {
		return fmt.Errorf("save settings: open directory of %s: %w", s.path, err)
	}
	if err := dir.Write(s.name, append(data, '\n'), fileMode); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	return nil
}
