package guard

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"

	"github.com/mad01/thismoon/tools/belt/internal/cslindex"
)

// readDefaultLines is how many lines Claude Code's Read returns for a call
// that names an offset and no limit, its documented default. A token cap
// may cut a read shorter, so for the call about to run this is the most it
// can put in context; earlier calls count by what their results returned.
const readDefaultLines = 2000

// readResultMarker picks the transcript lines that may hold a Read's
// result: Claude Code records the lines a Read returned under
// toolUseResult.file, with their count in numLines. A JSON string holds a
// quote only escaped, so the marker matches that key, not file text.
var readResultMarker = []byte(`"numLines":`)

// readRange is the lines a ranged Read asks for: from first, 1-based, for
// limit lines, or for readDefaultLines when the call names no limit
// (limit 0).
type readRange struct {
	first, limit int
}

// askedRange reads a ranged Read's offset and limit. Read numbers its lines
// from 1, and an offset of 0 or none starts at the first line. ok is false
// when either value is not a whole number of zero or more: the guard
// cannot tell which lines the call reads, and passes it. The hook leaves
// both out of the strict payload fields for that reason (docs/adr/0042).
func askedRange(input map[string]any) (r readRange, ok bool) {
	offset, ok := wholeNumber(input["offset"])
	if !ok {
		return readRange{}, false
	}
	limit, ok := wholeNumber(input["limit"])
	if !ok {
		return readRange{}, false
	}
	return readRange{first: max(offset, 1), limit: limit}, true
}

// wholeNumber reads an optional tool_input number: absent or null is 0,
// and anything but a whole JSON number from 0 to math.MaxInt32 is not ok.
func wholeNumber(v any) (int, bool) {
	if v == nil {
		return 0, true
	}
	f, ok := v.(float64)
	if !ok || f < 0 || f > math.MaxInt32 || f != math.Trunc(f) {
		return 0, false
	}
	return int(f), true
}

// within reports whether the call names a limit of at most n lines, which
// passes before the guard opens the file.
func (r readRange) within(n int) bool { return r.limit > 0 && r.limit <= n }

// span is the lines the call returns from a file of lines lines.
func (r readRange) span(lines int) lineSpan {
	n := r.limit
	if n == 0 {
		n = readDefaultLines
	}
	return lineSpan{first: r.first, last: min(r.first+n-1, lines)}
}

// lineSpan is lines first to last of a file, 1-based and inclusive; empty
// when last is before first.
type lineSpan struct {
	first, last int
}

func (s lineSpan) size() int { return max(0, s.last-s.first+1) }

// lineSpans is the lines several Reads returned, which may overlap.
type lineSpans []lineSpan

// covered counts the distinct lines the spans hold, up to line lines:
// lines two Reads both returned count once, and lines past the file's end
// (a file that shrank since) not at all.
func (spans lineSpans) covered(lines int) int {
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b lineSpan) int { return cmp.Compare(a.first, b.first) })
	total, reach := 0, 0 // reach: the last line counted so far
	for _, s := range sorted {
		first, last := max(s.first, reach+1, 1), min(s.last, lines)
		if last >= first {
			total += last - first + 1
			reach = last
		}
	}
	return total
}

// readSpan returns the lines of file a Read's result in one transcript
// line put in context: toolUseResult.file names the file, the first line
// returned and how many. A Read the guard refused, or one that failed,
// records an error string there instead, so only a Read that ran counts.
func readSpan(line []byte, file string) (lineSpan, bool) {
	var rec struct {
		ToolUseResult struct {
			Type string `json:"type"`
			File struct {
				FilePath  string `json:"filePath"`
				StartLine int    `json:"startLine"`
				NumLines  int    `json:"numLines"`
			} `json:"file"`
		} `json:"toolUseResult"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return lineSpan{}, false
	}
	r := rec.ToolUseResult
	if r.Type != "text" || r.File.StartLine < 1 || r.File.NumLines < 1 ||
		!filepath.IsAbs(r.File.FilePath) || filepath.Clean(r.File.FilePath) != file {
		return lineSpan{}, false
	}
	return lineSpan{first: r.File.StartLine, last: r.File.StartLine + r.File.NumLines - 1}, true
}

// checkRanged judges a ranged Read of a large file csl can answer from. It
// passes until the lines the agent's earlier Reads of the file returned,
// together with the lines this one asks for, pass ranged_read_share of the
// file. A range of at most small_range_lines passes anyway, so the agent
// can still read the lines it is about to edit, and so does a file it
// edited or wrote. A file past csl_ask's ceiling passes too: no call can
// read it, and ranges are the way the whole-file refusal points to.
func (g *LargeRead) checkRanged(
	in Input,
	file string,
	loc cslindex.Located,
	lines int,
	asked readRange,
) *Denial {
	now := asked.span(lines)
	if now.size() <= g.smallRange {
		return nil
	}
	call, ok := loc.AskCall(lines)
	if !ok {
		return nil
	}
	h, known := historyOf(in.TranscriptPath, in.AgentID, file)
	if !known || h.edited {
		return nil
	}
	before := h.read.covered(lines)
	after := slices.Concat(h.read, lineSpans{now}).covered(lines)
	if !g.pastShare(after, lines) {
		return nil
	}
	cost := fmt.Sprintf(
		"this one would bring that to %d, past %s of the file",
		after,
		percent(g.share),
	)
	if g.pastShare(before, lines) {
		cost = fmt.Sprintf("that is past %s of the file already", percent(g.share))
	}
	return Reasonf(
		LargeReadID,
		"%s has %d lines, and your Reads of it so far put %d of them in context; %s.\n"+
			"When you need an answer from it, ask instead: %s returns the answer, not the file.\n"+
			"When you will edit it, Read only the lines you will change: "+
			"a range of at most %d lines passes this guard.",
		file, lines, before, cost, call, g.smallRange,
	)
}

// pastShare reports whether read lines of a file of lines lines are past
// ranged_read_share of it, where only a small range still passes.
func (g *LargeRead) pastShare(read, lines int) bool {
	return float64(read) > g.share*float64(lines)
}

// percent writes a share as a whole percentage, 0.5 as "50%".
func percent(share float64) string { return fmt.Sprintf("%.0f%%", share*100) }
