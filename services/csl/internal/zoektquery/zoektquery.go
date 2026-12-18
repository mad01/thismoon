// Package zoektquery writes the parts of a zoekt query that csl builds from
// plain strings, so every package that scopes a search quotes them the same
// way.
package zoektquery

import (
	"fmt"
	"regexp"
	"strings"
)

// Literal quotes s for a regexp inside a zoekt atom, so it matches s and
// nothing else: regexp.QuoteMeta for the regexp, then \xHH for the bytes
// zoekt's query parser would end the atom on or read as the start of a
// phrase (space and the other control bytes, and the double quote).
func Literal(s string) string {
	var b strings.Builder
	for _, r := range regexp.QuoteMeta(s) {
		if r <= ' ' || r == '"' || r == 0x7f {
			fmt.Fprintf(&b, `\x%02x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
