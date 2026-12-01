package mcpserver

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/mad01/thismoon/kit/cslask"
	"github.com/mad01/thismoon/kit/doctor"
	"github.com/mad01/thismoon/services/csl/internal/lexical"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// Text renderers for the tools whose output has a shape worth more than a
// key/value dump: searches, reads, listings, counts, and the doctor report.
// Every renderer is deterministic, emits no trailing whitespace, and is
// written for an LLM reader, so paths and line numbers stay greppable.
// Tools without a renderer fall back to markdown-kv in withFormat.

// renderSearchText renders csl_search output in ripgrep's --heading grammar:
// a `repo/path` header per file, `LINE:text` for matches, `LINE-text` for
// context, `--` between non-contiguous groups, and a trailer with counts.
func renderSearchText(out searchOutput) string {
	return withNote(out.Note, renderSearchBody(out))
}

// renderSearchBody is renderSearchText without the note.
func renderSearchBody(out searchOutput) string {
	if out.Total == 0 {
		return renderZeroHint(out.ZeroHint)
	}
	body := renderFileMatches(out)
	if out.OutputMode == contentOutputMode {
		body = renderContentMatches(out)
	}
	if out.RelaxedQuery == "" {
		return body
	}
	return lexical.RelaxedLine(out.DroppedTerms, out.RelaxedQuery) + "\n\n" + body
}

// withNote leads body with a `note:` line when note is set.
func withNote(note, body string) string {
	if note == "" {
		return body
	}
	return "note: " + note + "\n\n" + body
}

// renderFileMatches lists one `repo/path` per line. When truncated, the page
// holds exactly limit files, so the next offset is offset + total.
func renderFileMatches(out searchOutput) string {
	lines := make([]string, 0, len(out.Files)+3)
	for _, f := range out.Files {
		lines = append(lines, f.Repo+"/"+f.Path)
	}
	lines = append(lines, "", count(out.Total, "file", "files"))
	if out.Truncated {
		lines = append(lines, fmt.Sprintf(
			"truncated: showing %d of %d files; next offset=%d",
			out.Total, out.TotalAvailable, out.Offset+out.Total,
		))
	}
	return strings.Join(lines, "\n")
}

// renderContentMatches prints matches grouped per file in first-appearance
// order, with nearby hits merged into one block per context window
// (search.Blocks). Content mode caps lines, not files, so the next offset is
// derived from the files this page showed (see nextContentOffset).
func renderContentMatches(out searchOutput) string {
	files := search.Blocks(contentMatches(out.Lines))
	var lines []string
	for _, f := range files {
		lines = append(lines, f.Render(search.RenderOptions{})...)
		lines = append(lines, "")
	}
	lines = append(
		lines,
		count(out.Total, "line", "lines")+" in "+count(len(files), "file", "files"),
	)
	if out.Truncated {
		lines = append(lines, fmt.Sprintf(
			"truncated: showing %d of %d lines; next offset=%d",
			out.Total, out.TotalAvailable, nextContentOffset(out.Offset, len(files)),
		))
	}
	return strings.Join(lines, "\n")
}

// contentMatches maps the tool's line entries back to search matches, the
// shape the shared block merge takes, so the text form is built from the same
// page the JSON form carries.
func contentMatches(lines []searchMatchLine) []search.Match {
	matches := make([]search.Match, len(lines))
	for i, l := range lines {
		matches[i] = search.Match{
			Repo:   l.Repo,
			File:   l.Path,
			Line:   l.Line,
			Column: l.Column,
			Text:   l.Text,
			Before: l.Before,
			After:  l.After,
			Kind:   l.Kind,
			Parent: l.Parent,
		}
	}
	return matches
}

// nextContentOffset picks the offset that continues a line-capped content
// page without losing matches. The cap almost always lands inside the last
// file shown, so the next page starts at that file again: a few lines print
// twice, none are skipped. With a single file there is nothing earlier to
// repeat, so the page moves past it and progress is guaranteed.
func nextContentOffset(offset, filesShown int) int {
	if filesShown > 1 {
		return offset + filesShown - 1
	}
	return offset + 1
}

// renderZeroHint explains an empty search: "no matches", then the hint's
// lines (lexical.ZeroHint.Lines).
func renderZeroHint(hint *lexical.ZeroHint) string {
	return strings.Join(append([]string{"no matches"}, hint.Lines()...), "\n")
}

// renderSemanticText prints one header per hit (`repo/path:START-END
// score=0.83 kind=func`), the snippet, a blank line, and a hit count.
func renderSemanticText(out semanticSearchOutput) string {
	if !out.Available {
		return unavailableNote(out.Note)
	}
	var lines []string
	for _, h := range out.Hits {
		header := fmt.Sprintf(
			"%s/%s:%d-%d score=%.2f",
			h.Repo,
			h.Path,
			h.StartLine,
			h.EndLine,
			h.Score,
		)
		if h.Kind != "" {
			header += " kind=" + h.Kind
		}
		lines = append(lines, header)
		lines = appendSnippet(lines, h.Snippet)
		lines = append(lines, "")
	}
	lines = append(lines, count(len(out.Hits), "hit", "hits"))
	return strings.Join(lines, "\n")
}

// RenderDocsText prints one block per file: a `repo/path score=0.71` header,
// then each section as `  START-END 0.71 Heading > Trail` with its snippet
// indented below, a blank line, and a file count. A note for left-out
// sources leads the output; with nothing built the note is all there is.
func RenderDocsText(out DocsSearchOutput) string {
	if !out.Available {
		if out.Note == "" {
			return docsNotBuiltNote
		}
		return out.Note
	}
	var lines []string
	if out.Note != "" {
		lines = append(lines, "note: "+out.Note, "")
	}
	for _, f := range out.Files {
		lines = append(lines, fmt.Sprintf("%s/%s score=%.2f", f.Repo, f.Path, f.Score))
		for _, s := range f.Sections {
			lines = append(lines, strings.TrimRight(
				fmt.Sprintf("  %d-%d %.2f %s", s.StartLine, s.EndLine, s.Score, s.Heading), " "))
			if s.Snippet != "" {
				lines = append(lines, "    "+s.Snippet)
			}
		}
		lines = append(lines, "")
	}
	lines = append(lines, count(len(out.Files), "file", "files"))
	return strings.Join(lines, "\n")
}

// renderHybridText prints the fused hits with each backend's evidence. When
// the semantic side is unavailable the hits are lexical-only, so the note
// leads the output instead of replacing it.
func renderHybridText(out hybridSearchOutput) string {
	var lines []string
	if !out.SemanticAvailable {
		lines = append(lines, "lexical-only results; "+unavailableNote(out.Note))
	}
	for _, h := range out.Hits {
		lines = append(lines, hybridHeader(h))
		if h.LexText != "" {
			lines = append(lines, fmt.Sprintf("L%d:%s", h.LexLine, h.LexText))
		}
		lines = appendSnippet(lines, h.Snippet)
		lines = append(lines, "")
	}
	lines = append(lines, count(len(out.Hits), "hit", "hits"))
	return strings.Join(lines, "\n")
}

// hybridHeader is `repo/path score=0.0312 lex=#3 L71 sem=#1 L40-60 0.83`,
// omitting the side whose rank is 0 (the file was absent from that backend).
func hybridHeader(h hybridHit) string {
	parts := []string{fmt.Sprintf("%s/%s score=%.4f", h.Repo, h.Path, h.Score)}
	if h.LexRank > 0 {
		parts = append(parts, fmt.Sprintf("lex=#%d L%d", h.LexRank, h.LexLine))
	}
	if h.SemRank > 0 {
		parts = append(
			parts,
			fmt.Sprintf("sem=#%d L%d-%d %.2f", h.SemRank, h.SemStart, h.SemEnd, h.SemScore),
		)
	}
	return strings.Join(parts, " ")
}

// appendSnippet adds the snippet's lines as-is, minus trailing newlines.
func appendSnippet(dst []string, snippet string) []string {
	if snippet == "" {
		return dst
	}
	return append(dst, strings.Split(strings.TrimRight(snippet, "\n"), "\n")...)
}

// unavailableNote returns the tool's note, or a generic line when it is empty.
func unavailableNote(note string) string {
	if note == "" {
		return "semantic search unavailable"
	}
	return note
}

// readPagingNote closes a capped read whose rest can only be paged through.
const readPagingNote = "truncated: read more with start_line/end_line"

// topHitTruncatedNote closes a csl_search_multi top hit that stops before
// the end of its file. That tool takes no line range, so the rest is
// csl_read's to fetch.
const topHitTruncatedNote = "truncated: read the rest with csl_read"

// renderReadText prints csl_read's text form; a capped read closes with
// readTruncatedNote.
func renderReadText(out readOutput) string {
	return renderFileText(out, readTruncatedNote(out))
}

// renderFileText prints `repo/path lines A-B of TOTAL` then `LINE:text`,
// and truncatedNote last when out is truncated. csl_read and the
// csl_search_multi top hit share it and differ only in that note.
func renderFileText(out readOutput, truncatedNote string) string {
	name := out.Repo + "/" + out.Path
	lines := make([]string, 0, len(out.Lines)+2)
	if len(out.Lines) == 0 {
		lines = append(lines, fmt.Sprintf("%s no lines in range (%d lines)", name, out.TotalLines))
	} else {
		first, last := out.Lines[0].Number, out.Lines[len(out.Lines)-1].Number
		lines = append(lines, fmt.Sprintf("%s lines %d-%d of %d", name, first, last, out.TotalLines))
	}
	for _, l := range out.Lines {
		lines = append(lines, fmt.Sprintf("%d:%s", l.Number, l.Text))
	}
	if out.Truncated {
		lines = append(lines, truncatedNote)
	}
	return strings.Join(lines, "\n")
}

// readTruncatedNote tells a capped csl_read how to get the rest. csl_ask
// reads a file whole or skips it, so a file over its max_lines ceiling can
// only be paged through. One within it gets a csl_ask call ready to copy,
// raising max_lines when the file runs past the default.
func readTruncatedNote(out readOutput) string {
	maxLines, ok := cslask.MaxLines(out.TotalLines)
	if !ok {
		return readPagingNote
	}
	call := askFileCall(out, maxLines)
	return readPagingNote + ", or ask " + call + " when you only need an answer"
}

// askFileCall is the csl_ask call scoped to the one file out read, with
// maxLines set when it is not 0. zoekt reads f: as a regex over the
// repo-relative path, and csl reads repo as a regex over repo names, so
// both are escaped and anchored at both ends: unanchored, the path also
// matches a same-named file deeper in the tree and the repo every repo its
// name prefixes. belt's large-read guard and read-size hint build the same
// call (Located.AskCall in tools/belt/internal/cslindex).
func askFileCall(out readOutput, maxLines int) string {
	query := "f:" + zoektTerm("^"+regexp.QuoteMeta(path.Clean(out.Path))+"$")
	call := fmt.Sprintf(
		`csl_ask(question: "<what you need from it>", queries: [%q], repo: %q`,
		query, "^"+regexp.QuoteMeta(out.Repo)+"$",
	)
	if maxLines > 0 {
		call += fmt.Sprintf(", max_lines: %d", maxLines)
	}
	return call + ")"
}

// zoektTerm quotes a query term holding a space, tab or double quote, or
// starting with a dash, so zoekt reads it as one term rather than splitting
// it or taking it as a negation. It is belt's rule (zoektTerm in
// tools/belt/internal/hint/prefercsl.go).
func zoektTerm(re string) string {
	if !strings.ContainsAny(re, " \t\"") && !strings.HasPrefix(re, "-") {
		return re
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(re) + `"`
}

// renderLsText prints a header, directories as `path/`, and files as
// `path  BYTES`.
func renderLsText(out lsOutput) string {
	name := out.Repo
	if out.Path != "." {
		name += "/" + out.Path
	}
	lines := make([]string, 0, len(out.Entries)+2)
	lines = append(lines, fmt.Sprintf("%s (%s)", name, count(out.Total, "entry", "entries")))
	for _, e := range out.Entries {
		if e.Dir {
			lines = append(lines, e.Path+"/")
			continue
		}
		lines = append(lines, fmt.Sprintf("%s  %d", e.Path, e.Bytes))
	}
	if out.Truncated {
		lines = append(lines, fmt.Sprintf(
			"truncated: showing %d of %d entries; narrow with path/glob",
			out.Total, out.TotalAvailable,
		))
	}
	return strings.Join(lines, "\n")
}

// renderCountText prints `total: N` then one `group  count` line per group.
func renderCountText(out countOutput) string {
	lines := []string{fmt.Sprintf("total: %d", out.Total)}
	for _, g := range out.Groups {
		lines = append(lines, fmt.Sprintf("%s  %d", g.Group, g.Count))
	}
	return withNote(out.Note, strings.Join(lines, "\n"))
}

// renderDoctorText prints `ok` or `FAIL` (with the note when set), then one
// `[ok|FAIL|skip] name: detail` line per check.
func renderDoctorText(out doctorOutput) string {
	head := "FAIL"
	if out.OK {
		head = "ok"
	}
	if out.Note != "" {
		head += ": " + out.Note
	}
	lines := []string{head}
	for _, c := range out.Checks {
		line := fmt.Sprintf("[%s] %s", doctorStatusTag(c.Status), c.Name)
		if c.Detail != "" {
			line += ": " + c.Detail
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// doctorStatusTag maps a check status to its bracketed tag; an unknown status
// prints as itself rather than being hidden.
func doctorStatusTag(status string) string {
	switch status {
	case doctor.StatusOK:
		return "ok"
	case doctor.StatusSkipped:
		return "skip"
	case doctor.StatusFail:
		return "FAIL"
	}
	return status
}

// count formats n with the singular or plural noun.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
