// Package ticketcheck finds private tracker IDs in the text a reader of this
// public repository sees: Go comments and markdown. Such an ID points at a
// tracker the reader cannot open, so the sentence has to carry the fact on
// its own, or name the public pull request.
//
// Go string literals are left alone, since tests feed tracker keys to the
// code that parses them. Generated files and fixtures are left alone too.
// The caller passes the repository as an fs.FS, so tests can hand it a map.
package ticketcheck

import (
	"bytes"
	"cmp"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
)

// fix is the message of every problem: it says what to do, not only what is
// wrong.
const fix = "private tracker ID %s: say what it stood for, or name the public pull request"

var (
	// trackerID matches a key of the private tracker.
	trackerID = regexp.MustCompile(`\bMAD-\d+\b`)

	// skipped matches the files that keep their IDs.
	skipped = []*regexp.Regexp{
		// release-please writes these from commit subjects.
		regexp.MustCompile(`(^|/)CHANGELOG\.md$`),
		// Rebuilt from the upgrade notes at each release.
		regexp.MustCompile(`^docs/UPGRADING\.md$`),
		// Test fixtures and eval cases copy text from elsewhere.
		regexp.MustCompile(`(^|/)(testdata|evals)/`),
	}
)

// Problem is one tracker ID in reader-facing text.
type Problem struct {
	Path    string
	Line    int
	Message string
}

func (p Problem) String() string {
	return fmt.Sprintf("%s:%d: %s", p.Path, p.Line, p.Message)
}

// Check walks fsys, rooted at a repository, and returns every problem sorted
// by path and line. An error means the walk or a read failed.
func Check(fsys fs.FS) ([]Problem, error) {
	var problems []Problem
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || nestedCheckout(fsys, p) {
				return fs.SkipDir
			}
			return nil
		}
		find := finderFor(p)
		if find == nil {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		problems = append(problems, find(p, data)...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ticketcheck: reading the repository: %w", err)
	}
	slices.SortFunc(problems, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
	})
	return problems, nil
}

// nestedCheckout reports whether dir is a git checkout below the root, such
// as a linked worktree. Its files are another copy of the tree.
func nestedCheckout(fsys fs.FS, dir string) bool {
	if dir == "." {
		return false
	}
	_, err := fs.Stat(fsys, path.Join(dir, ".git"))
	return err == nil
}

// finderFor returns the search for p's kind of file, or nil when p is not
// checked.
func finderFor(p string) func(string, []byte) []Problem {
	for _, re := range skipped {
		if re.MatchString(p) {
			return nil
		}
	}
	switch path.Ext(p) {
	case ".go":
		return inGoComments
	case ".md":
		return inText
	}
	return nil
}

// inText reports every ID in a file that is all reader-facing text.
func inText(p string, data []byte) []Problem {
	return idsFrom(p, 1, data)
}

// inGoComments reports the IDs in the comments of a Go file. A file that
// does not scan reports what the scanner reached; the build catches the rest.
func inGoComments(p string, data []byte) []Problem {
	fset := token.NewFileSet()
	file := fset.AddFile(p, fset.Base(), len(data))
	var s scanner.Scanner
	s.Init(file, data, nil, scanner.ScanComments)
	var problems []Problem
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return problems
		}
		if tok == token.COMMENT {
			problems = append(problems, idsFrom(p, fset.Position(pos).Line, []byte(lit))...)
		}
	}
}

// idsFrom reports every ID in text, which starts at line first of p.
func idsFrom(p string, first int, text []byte) []Problem {
	var problems []Problem
	for _, loc := range trackerID.FindAllIndex(text, -1) {
		problems = append(problems, Problem{
			Path:    p,
			Line:    first + bytes.Count(text[:loc[0]], []byte("\n")),
			Message: fmt.Sprintf(fix, text[loc[0]:loc[1]]),
		})
	}
	return problems
}
