package engine

import (
	"bufio"
	"errors"
	"fmt"
	"os"

	"github.com/mad01/thismoon/services/csl/internal/repo/repopath"
)

// maxLineBytes is the longest line Read takes; a longer one fails the read.
const maxLineBytes = 1 << 20

// ReadRequest names a file and a range of its lines.
type ReadRequest struct {
	// Repo is the Name of a repo in Options.Repos.
	Repo string
	// File is the file's path relative to the repo root. A path that leaves
	// the root, through .. or a symlink, is refused.
	File string
	// StartLine is the first line to return, 1-based; 0 starts at the top.
	StartLine int
	// EndLine is the last line to return, inclusive; 0 reads to the end.
	EndLine int
}

// Line is one line of a file.
type Line struct {
	// Number is the 1-based line number.
	Number int
	// Text is the line without its newline.
	Text string
}

// ReadResult is a range of a file's lines.
type ReadResult struct {
	// Repo and File echo the request.
	Repo, File string
	// Lines are the lines in the requested range; empty when the range
	// starts past the end of the file.
	Lines []Line
	// TotalLines is the number of lines in the whole file.
	TotalLines int
}

// Read returns a range of lines of a file in one of the engine's repos. It
// reads the file on disk, so it needs no index.
func (e *Engine) Read(req ReadRequest) (ReadResult, error) {
	if err := checkRange(req); err != nil {
		return ReadResult{}, err
	}
	r, ok := e.byName[req.Repo]
	if !ok {
		return ReadResult{}, fmt.Errorf("engine: unknown repo %q", req.Repo)
	}
	path, err := repopath.Resolve(r.Path, "file", req.File)
	if err != nil {
		return ReadResult{}, fmt.Errorf("engine: read: %w", err)
	}
	lines, total, err := readLines(path, req.StartLine, req.EndLine)
	if err != nil {
		return ReadResult{}, fmt.Errorf("engine: read %s in %s: %w", req.File, req.Repo, err)
	}
	return ReadResult{Repo: req.Repo, File: req.File, Lines: lines, TotalLines: total}, nil
}

// checkRange refuses a request with no file or a range that cannot hold a
// line.
func checkRange(req ReadRequest) error {
	switch {
	case req.File == "":
		return errors.New("engine: File is required")
	case req.StartLine < 0 || req.EndLine < 0:
		return errors.New("engine: StartLine and EndLine must be >= 0")
	case req.EndLine > 0 && req.StartLine > req.EndLine:
		return fmt.Errorf(
			"engine: StartLine (%d) must be <= EndLine (%d)",
			req.StartLine,
			req.EndLine,
		)
	}
	return nil
}

// readLines returns lines start through end of the file at path, 1-based
// and inclusive with 0 leaving that side open, plus the file's line count.
// It scans to the end either way, so the count is the whole file's.
func readLines(path string, start, end int) ([]Line, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, maxLineBytes)
	var lines []Line
	n := 0
	for scanner.Scan() {
		n++
		if n >= start && (end == 0 || n <= end) {
			lines = append(lines, Line{Number: n, Text: scanner.Text()})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, err
	}
	return lines, n, nil
}
