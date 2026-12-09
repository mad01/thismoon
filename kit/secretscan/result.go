package secretscan

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Finding represents a single secret detected in a file.
type Finding struct {
	File     string
	Line     int
	Column   int
	Commit   string // introducing commit hash; set only by history scans
	Rule     Rule
	RawMatch string // the matched text, unredacted (not included in output)
	Match    string // the matched text, redacted
	Context  string // the full line with the match redacted in-place
}

// Redact masks the middle of a secret so it is safe to display.
// For strings longer than 12 characters it shows the first 4 and last 4
// characters with asterisks in between. For shorter strings it shows the
// first 2 characters and masks the rest, and a string of 2 characters or
// fewer is masked whole.
func Redact(s string) string {
	if len(s) == 0 {
		return s
	}
	if len(s) <= 12 {
		if len(s) <= 2 {
			return strings.Repeat("*", len(s))
		}
		return s[:2] + strings.Repeat("*", len(s)-2)
	}
	return s[:4] + strings.Repeat("*", len(s)-8) + s[len(s)-4:]
}

// TermSafe returns s unchanged when a terminal draws it as written, and in Go
// quoted form otherwise. A path, name, skip reason or error from a repo can
// hold a newline, an escape sequence or invalid UTF-8 that would move the
// cursor or redraw the output the user reads to judge a commit.
func TermSafe(s string) string {
	if drawsAsWritten(s, false) {
		return s
	}
	return strconv.Quote(s)
}

// TermSafeLine is TermSafe for a line of file content, where a tab is
// ordinary indentation, not a trick.
func TermSafeLine(s string) string {
	if drawsAsWritten(s, true) {
		return s
	}
	return strconv.Quote(s)
}

// drawsAsWritten reports whether s is valid UTF-8 made only of runes
// strconv.IsPrint accepts, plus tabs when allowTab is set. That rejects C0 and
// C1 controls, DEL, and format runes such as bidi overrides, which reorder
// what the terminal draws.
func drawsAsWritten(s string, allowTab bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '\t' && allowTab {
			continue
		}
		if !strconv.IsPrint(r) {
			return false
		}
	}
	return true
}
