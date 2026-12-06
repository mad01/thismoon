// Package adrcheck checks the pointers from code and docs to the decision
// records. A record folder is any directory that ends in docs/adr, each with
// its own numbers. A record is a file NNNN-slug.md straight in one.
//
// A pointer is a path that ends in adr/NNNN, with or without -slug.md:
// docs/adr/NNNN, tools/suspenders/docs/adr/NNNN, ../../docs/adr/NNNN-slug.md,
// or adr/NNNN-slug.md from a file in docs/. Text such as ADR-NNNN is no
// pointer. A bare number resolves from the repository root only, so
// docs/adr/NNNN is always the root folder. A pointer with a file name is a
// link: it resolves against the directory of the file that holds it, then
// from the root, and must name that exact file.
//
// Check reports a pointer that names no record, a record that needs a pointer
// and has none from outside its own folder, and two records in one folder
// that share a number. The caller passes the repository as an fs.FS, so tests
// can hand it a map.
package adrcheck

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	// recordFolder ends the path of every record folder.
	recordFolder = "docs/adr"
	// statusLabel opens the line that carries a record's status.
	statusLabel = "**Status:**"
)

var (
	// pointerPattern matches a pointer and the character before it, which
	// must not belong to a path. Group 1 is the folder as written, up to and
	// including adr; group 2 the number; group 3 the slug and .md, if any.
	pointerPattern = regexp.MustCompile(`(?:^|[^\w./-])((?:[\w.-]*/)*adr)/(\d{4})\b(-[\w.-]*\.md)?`)
	recordName     = regexp.MustCompile(`^(\d{4})-[^/]+\.md$`)
	textExtensions = map[string]bool{
		".go": true, ".md": true, ".toml": true, ".yaml": true, ".yml": true, ".sh": true,
		".js": true, ".ts": true, ".py": true, ".swift": true,
	}
)

// fixtureSources matches the files that are no pointer source and hold no
// record: their pointers are fixtures or generated text that name records of
// a made-up or another repository. JSON files, such as present's gallery,
// examples and lint testdata, need no entry: textExtensions leaves them out.
var fixtureSources = []*regexp.Regexp{
	// release-please writes these from commit subjects.
	regexp.MustCompile(`(^|/)CHANGELOG\.md$`),
	// Test fixtures and eval cases copy text from other repositories.
	regexp.MustCompile(`(^|/)(testdata|evals)/`),
	// csl's docs search ranks the records of made-up acme/ repositories: the
	// tests that hold those record paths, their shared fixture package and the
	// sample output in its CLI reference. Its other tests are checked.
	regexp.MustCompile(`^services/csl/(` +
		`internal/cli/search_docs_test\.go|` +
		`internal/mcpserver/(tools_search_docs|render_text)_test\.go|` +
		`internal/semantic/docs_test\.go|` +
		`internal/lexical/lexicaltest/.+|` +
		`docs/cli\.md)$`),
	// This package's tests.
	regexp.MustCompile(`^kit/adrcheck/[^/]+_test\.go$`),
}

// Problem is one broken link between the code and the records.
type Problem struct {
	Path    string // slash-separated path from the repository root
	Line    int    // 1-based line of the pointer; 0 when the problem is a whole record
	Message string
}

// String formats the problem as "path:line: message", or "path: message" for
// a whole record.
func (p Problem) String() string {
	if p.Line == 0 {
		return p.Path + ": " + p.Message
	}
	return fmt.Sprintf("%s:%d: %s", p.Path, p.Line, p.Message)
}

// key names one number in one record folder.
type key struct {
	folder string
	number string
}

// record is one file NNNN-slug.md straight in a record folder.
type record struct {
	path      string
	folder    string
	status    string // the text after statusLabel, trimmed
	hasStatus bool
}

// needsPointer reports whether the record must have a pointer: its status
// starts with Accepted, which covers "Accepted, amended YYYY-MM-DD", or it
// predates status lines and has none. Superseded, Retired and any other
// status need none.
func (r record) needsPointer() bool {
	return !r.hasStatus || strings.HasPrefix(r.status, "Accepted")
}

// pointer is one adr/NNNN reference in a source file.
type pointer struct {
	path   string // the file that holds it
	line   int
	folder string // as written, up to and including adr
	number string
	slug   string // "-slug.md", or empty for a bare number
}

// text returns the pointer as written.
func (p pointer) text() string {
	return p.folder + "/" + p.number + p.slug
}

// folders returns the record folders p may name, in the order resolve tries
// them. A bare number names a folder from the root. A pointer with a file name
// is read as a markdown link is, from the directory of the file that holds it,
// with the root as the fallback.
func (p pointer) folders() []string {
	fromRoot := path.Clean(p.folder)
	if p.slug == "" {
		return []string{fromRoot}
	}
	return []string{path.Join(path.Dir(p.path), p.folder), fromRoot}
}

// Check walks fsys, rooted at a repository, and returns every problem sorted
// by path and line. No problems means every pointer names a record and every
// record that needs a pointer has one. An error means the walk or a read
// failed.
func Check(fsys fs.FS) ([]Problem, error) {
	records, pointers, err := scan(fsys)
	if err != nil {
		return nil, fmt.Errorf("adrcheck: reading the repository: %w", err)
	}
	problems := sharedNumbers(records)
	pointed := map[string]bool{}
	for _, ptr := range pointers {
		recs := resolve(records, ptr)
		if len(recs) == 0 {
			problems = append(problems, dangling(records, ptr))
			continue
		}
		for _, r := range recs {
			if !strings.HasPrefix(ptr.path, r.folder+"/") {
				pointed[r.path] = true
			}
		}
	}
	problems = append(problems, unpointedRecords(records, pointed)...)
	slices.SortFunc(problems, func(a, b Problem) int {
		return cmp.Or(
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Message, b.Message),
		)
	})
	return problems, nil
}

// scan reads every source file in fsys once. It returns the records by folder
// and number, each list in path order, and every pointer.
func scan(fsys fs.FS) (map[key][]record, []pointer, error) {
	records := map[key][]record{}
	var pointers []pointer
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
		if !isSource(p) {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		if k, r, ok := parseRecord(p, data); ok {
			records[k] = append(records[k], r)
		}
		pointers = append(pointers, findPointers(p, data)...)
		return nil
	})
	return records, pointers, err
}

// nestedCheckout reports whether dir is a git checkout below the root, such
// as a linked worktree an agent keeps inside the repo. Its files are another
// copy of the tree, not part of this one.
func nestedCheckout(fsys fs.FS, dir string) bool {
	if dir == "." {
		return false
	}
	_, err := fs.Stat(fsys, path.Join(dir, ".git"))
	return err == nil
}

// isSource reports whether p is a text file outside fixtureSources.
func isSource(p string) bool {
	if !textExtensions[path.Ext(p)] && path.Base(p) != "Makefile" {
		return false
	}
	for _, re := range fixtureSources {
		if re.MatchString(p) {
			return false
		}
	}
	return true
}

// parseRecord returns the record at p when p sits straight in a record folder
// and its name carries a number.
func parseRecord(p string, data []byte) (key, record, bool) {
	dir := path.Dir(p)
	m := recordName.FindStringSubmatch(path.Base(p))
	if m == nil || (dir != recordFolder && !strings.HasSuffix(dir, "/"+recordFolder)) {
		return key{}, record{}, false
	}
	r := record{path: p, folder: dir}
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(line, statusLabel); ok {
			r.status, r.hasStatus = strings.TrimSpace(rest), true
			break
		}
	}
	return key{folder: dir, number: m[1]}, r, true
}

// findPointers returns every pointer in one file.
func findPointers(p string, data []byte) []pointer {
	var out []pointer
	lineNo := 0
	for line := range strings.Lines(string(data)) {
		lineNo++
		for _, m := range pointerPattern.FindAllStringSubmatch(line, -1) {
			out = append(
				out,
				pointer{path: p, line: lineNo, folder: m[1], number: m[2], slug: m[3]},
			)
		}
	}
	return out
}

// resolve returns the records ptr names, from the first of its folders that
// has one. A bare number names every record with that number in the folder;
// a pointer with a file name names that exact file.
func resolve(records map[key][]record, ptr pointer) []record {
	for _, folder := range ptr.folders() {
		recs := records[key{folder: folder, number: ptr.number}]
		if ptr.slug == "" {
			return recs
		}
		want := folder + "/" + ptr.number + ptr.slug
		if i := slices.IndexFunc(recs, func(r record) bool { return r.path == want }); i >= 0 {
			return recs[i : i+1]
		}
	}
	return nil
}

// dangling reports ptr as naming no record. When only its file name is wrong,
// the message names the record that carries the number in one of its folders.
func dangling(records map[key][]record, ptr pointer) Problem {
	msg := ptr.text() + " names no record"
	if ptr.slug != "" {
		for _, folder := range ptr.folders() {
			if recs := records[key{folder: folder, number: ptr.number}]; len(recs) > 0 {
				msg += "; the record with that number is " + recs[0].path
				break
			}
		}
	}
	return Problem{Path: ptr.path, Line: ptr.line, Message: msg}
}

// sharedNumbers reports each record whose number an earlier record in the
// same folder, in path order, already uses.
func sharedNumbers(records map[key][]record) []Problem {
	var problems []Problem
	for k, recs := range records {
		for _, r := range recs[1:] {
			problems = append(problems, Problem{
				Path:    r.path,
				Message: fmt.Sprintf("record number %s is also used by %s", k.number, recs[0].path),
			})
		}
	}
	return problems
}

// unpointedRecords reports each record that needs a pointer and has none from
// outside its own folder.
func unpointedRecords(records map[key][]record, pointed map[string]bool) []Problem {
	var problems []Problem
	for _, recs := range records {
		for _, r := range recs {
			if !r.needsPointer() || pointed[r.path] {
				continue
			}
			kind := "accepted record"
			if !r.hasStatus {
				kind = "record with no status line"
			}
			problems = append(problems, Problem{
				Path:    r.path,
				Message: kind + " has no pointer from outside " + r.folder + "/",
			})
		}
	}
	return problems
}
