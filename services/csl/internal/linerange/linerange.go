// Package linerange reads a range of lines from a file's content. It is the
// one line reader behind csl read, the csl_read tool and the engine package,
// so the three agree on what a line and a range are.
package linerange

import (
	"bufio"
	"io"
)

// MaxLineBytes is the longest line Read takes; a longer one fails the read.
const MaxLineBytes = 1 << 20

// Line is one line of a file.
type Line struct {
	// Number is the 1-based line number.
	Number int
	// Text is the line without its newline.
	Text string
}

// Read returns lines start through end of r, 1-based and inclusive, with 0
// leaving that side open, plus the line count of all of r. It scans to the
// end either way, so the count is the whole content's. A range that starts
// past the end returns no lines.
func Read(r io.Reader, start, end int) ([]Line, int, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, MaxLineBytes)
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
