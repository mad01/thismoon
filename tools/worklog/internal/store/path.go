package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrInvalidName marks a key or repo name the store refuses because it does
// not name a path inside the store root.
var ErrInvalidName = errors.New("worklog: invalid name")

// Every store path is built in this file. A key names one directory directly
// under the store root, and a repo names one note file under its item's
// repos directory; neither can resolve anywhere else.

// ValidateKey refuses a key that is not one plain directory name: empty,
// holding a path separator, or led by a dot, which covers "." and "..". Dot
// names are the store's own (its .git lives there) and List skips them.
// Sanitize output passes unless it is one of these.
func ValidateKey(key string) error {
	if !plainSegment(key) || strings.HasPrefix(key, ".") {
		return fmt.Errorf(
			"%w: key %q must be one directory name, not led by a dot",
			ErrInvalidName, key,
		)
	}
	return nil
}

// ValidateRepo refuses a repo name that is not one or more plain names joined
// by "/". A "/" nests the note in subdirectories, so org/repo is stored at
// repos/org/repo.md as before. An empty name or segment, ".", "..", and a
// leading "/" are refused; a dot-led segment such as .github is kept.
func ValidateRepo(repo string) error {
	for _, seg := range strings.Split(repo, "/") {
		if !plainSegment(seg) {
			return fmt.Errorf(
				"%w: repo %q must be names joined by /, none of them empty or a dot name",
				ErrInvalidName, repo,
			)
		}
	}
	return nil
}

// plainSegment reports whether seg names one entry inside its parent
// directory: not empty, not "." or "..", and free of path separators.
func plainSegment(seg string) bool {
	return seg != "" && seg != "." && seg != ".." &&
		!strings.ContainsRune(seg, '/') &&
		!strings.ContainsRune(seg, filepath.Separator)
}

// within joins rel onto base and returns the result only when it lands
// strictly below base. The name checks above make a refusal here unreachable;
// it stays as the last check before a caller's name reaches the filesystem.
func within(base, rel string) (string, error) {
	p := filepath.Join(base, rel)
	r, err := filepath.Rel(base, p)
	if err != nil || r == "." || !filepath.IsLocal(r) {
		return "", fmt.Errorf("%w: %q resolves outside %s", ErrInvalidName, rel, base)
	}
	return p, nil
}

func (s *Store) itemDir(key string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	return within(s.Root, key)
}

// ItemDir returns the on-disk directory for a work item, or ErrInvalidName
// when key is not a valid key.
func (s *Store) ItemDir(key string) (string, error) { return s.itemDir(key) }

func (s *Store) contextPath(key string) (string, error) {
	dir, err := s.itemDir(key)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "CONTEXT.md"), nil
}

func (s *Store) repoPath(key, repo string) (string, error) {
	dir, err := s.itemDir(key)
	if err != nil {
		return "", err
	}
	if err := ValidateRepo(repo); err != nil {
		return "", err
	}
	return within(filepath.Join(dir, "repos"), filepath.FromSlash(repo)+".md")
}
