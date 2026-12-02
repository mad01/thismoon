package docscope

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/mad01/thismoon/services/csl/internal/grammar"
)

// Query returns the zoekt query that keeps a lexical search to the sources'
// main checkouts, for the search to AND with its own. It matches by path
// and extension only, so it is wider than Contains for a name grammar gives
// another language (Dockerfile.md), and the lexical index decides which
// files exist to match.
// Each source is a group: its repo by exact name, and unless it is the whole
// repo, its paths the way UnderPath matches them (the path itself or a path
// under it, case-sensitively). The groups are OR-ed, and one atom after them
// keeps the extensions grammar maps to markdown, in any case, as LangForPath
// lowercases them. No sources gives "", which keeps nothing out, so a caller
// with no resolved source must not search.
func Query(sources []Source) string {
	if len(sources) == 0 {
		return ""
	}
	groups := make([]string, len(sources))
	for i, src := range sources {
		groups[i] = sourceGroup(src)
	}
	return "( " + strings.Join(groups, " or ") + " ) " + markdownAtom()
}

// sourceGroup is one source's group: the repo anchored at both ends, so
// acme/a never matches acme/ab, and its paths anchored at the start and
// ended by a slash or the end of the path, so docs/adr never matches
// docs/adr-old. The group's own case:yes keeps the paths case-sensitive,
// where zoekt's smart case would fold an all-lowercase path.
func sourceGroup(src Source) string {
	repo := "repo:^" + literal(src.Repo.Name) + "$"
	if slices.Contains(src.Paths, ".") {
		return "( " + repo + " )"
	}
	paths := make([]string, len(src.Paths))
	for i, p := range src.Paths {
		paths[i] = literal(p)
	}
	return "( " + repo + " file:^(?:" + strings.Join(paths, "|") + ")(?:/|$) case:yes )"
}

// markdownAtom keeps the files whose extension grammar maps to markdown,
// whatever its case.
func markdownAtom() string {
	exts := grammar.Extensions(markdownLang)
	quoted := make([]string, len(exts))
	for i, ext := range exts {
		quoted[i] = literal(strings.TrimPrefix(ext, "."))
	}
	return `file:(?i)\.(?:` + strings.Join(quoted, "|") + `)$`
}

// literal quotes s for a regexp inside a zoekt atom: regexp.QuoteMeta for
// the regexp, then \xHH for the bytes zoekt's query parser would end the
// atom on or read as the start of a phrase (space and the other control
// bytes, and the double quote).
func literal(s string) string {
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
