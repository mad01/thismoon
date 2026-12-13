package guard

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// rangedInput is a Read of path from line offset for limit lines, the way
// the hook hands it over: JSON numbers in ToolInput, and limit 0 left out.
func rangedInput(path string, offset, limit int) Input {
	in := map[string]any{"file_path": path, "offset": float64(offset)}
	if limit > 0 {
		in["limit"] = float64(limit)
	}
	return Input{FilePath: path, Ranged: true, ToolInput: in}
}

// readResultLine is one transcript line in the shape Claude Code records a
// Read that ran: the tool_result block, plus toolUseResult.file naming the
// file and the lines it returned.
func readResultLine(path string, start, n, total int) string {
	return fmt.Sprintf(
		`{"type":"user","message":{"role":"user","content":[`+
			`{"tool_use_id":"toolu_2","type":"tool_result","content":"%6d\tx := compute(x)"}]},`+
			`"toolUseResult":{"type":"text","file":{"filePath":%q,"content":"\tx := compute(x)\n",`+
			`"numLines":%d,"startLine":%d,"totalLines":%d}}}`+"\n",
		start, path, n, start, total,
	)
}

// refusedReadLines are the two transcript lines of a ranged Read a hook
// refused: the assistant's tool call, then the error result Claude Code
// records for it, which names no lines.
func refusedReadLines(path string, offset, limit int) string {
	return fmt.Sprintf(
		`{"type":"assistant","message":{"role":"assistant","content":[`+
			`{"type":"tool_use","id":"toolu_3","name":"Read","input":{"file_path":%q,"offset":%d,"limit":%d}}]}}`+"\n"+
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result",`+
			`"content":"PreToolUse:Read hook error: belt[large-read]: %s has 800 lines","is_error":true,`+
			`"tool_use_id":"toolu_3"}]},"toolUseResult":"Error: PreToolUse:Read hook error: belt[large-read]: %s"}`+"\n",
		path, offset, limit, path, path,
	)
}

// compactLine is the line Claude Code writes into the transcript where it
// compacted the conversation: a system line of subtype compact_boundary.
const compactLine = `{"parentUuid":null,"logicalParentUuid":"u1","isSidechain":false,"type":"system",` +
	`"subtype":"compact_boundary","content":"Conversation compacted","isMeta":false,"level":"info",` +
	`"compactMetadata":{"trigger":"auto","preTokens":180000},"uuid":"u2"}` + "\n"

// readSpans is one Read result line per span of big, each [first, last].
func readSpans(big string, spans ...[2]int) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(readResultLine(big, s[0], s[1]-s[0]+1, bigLines))
	}
	return b.String()
}

// TestLargeReadCountsRangedReads pins the rule for ranged Reads of a large
// indexed file: they pass until the lines the agent's Reads of it returned,
// with the lines this one asks for, pass half the file (400 of bigLines).
// A range of at most 100 lines passes anyway, and so does a file the agent
// edited. Only Reads that ran count, each line once.
func TestLargeReadCountsRangedReads(t *testing.T) {
	root, big, transcript := largeReadHome(t)
	long := filepath.Join(root, "long.go") // past readDefaultLines
	writeTestFile(t, long, textLines(5000))
	huge := filepath.Join(root, "huge.go") // past csl_ask's ceiling
	writeTestFile(t, huge, textLines(20001))
	read := func(spans ...[2]int) string { return readSpans(big, spans...) }
	tests := []struct {
		name, history string
		in            Input
		deny          bool
	}{
		{name: "first range under the share", in: rangedInput(big, 1, 300)},
		{
			name:    "ranges up to the share",
			history: read([2]int{1, 200}),
			in:      rangedInput(big, 201, 200),
		},
		{
			name:    "the range that crosses the share",
			history: read([2]int{1, 200}, [2]int{201, 400}),
			in:      rangedInput(big, 401, 200),
			deny:    true,
		},
		{
			name: "a whole-file range at once",
			in:   rangedInput(big, 1, 2000),
			deny: true,
		},
		{
			name:    "a small region past the share",
			history: read([2]int{1, 400}),
			in:      rangedInput(big, 401, 100),
		},
		{
			name:    "offset with no limit near the end is a small region",
			history: read([2]int{1, 400}),
			in:      rangedInput(big, 750, 0),
		},
		{
			name:    "an edited file",
			history: read([2]int{1, 400}) + editLine("Edit", big),
			in:      rangedInput(big, 401, 300),
		},
		{
			name:    "overlapping ranges count once",
			history: read([2]int{1, 300}, [2]int{101, 350}, [2]int{1, 300}),
			in:      rangedInput(big, 251, 150),
		},
		{
			name:    "overlapping ranges, one line past the share",
			history: read([2]int{1, 300}, [2]int{101, 350}),
			in:      rangedInput(big, 251, 151),
			deny:    true,
		},
		{
			name:    "refused Reads put nothing in context",
			history: refusedReadLines(big, 1, 400) + refusedReadLines(big, 401, 400),
			in:      rangedInput(big, 1, 400),
		},
		{
			name:    "a Read of another file with the same name",
			history: readResultLine(filepath.Join(root, "other", "big.go"), 1, bigLines, bigLines),
			in:      rangedInput(big, 1, 400),
		},
		{
			name:    "offset with no limit reads the default length, under the share",
			history: readResultLine(long, 1, 400, 5000),
			in:      rangedInput(long, 1001, 0),
		},
		{
			name:    "offset with no limit reads the default length, past the share",
			history: readResultLine(long, 1, 600, 5000),
			in:      rangedInput(long, 1001, 0),
			deny:    true,
		},
		{name: "a file no csl_ask call can read", in: rangedInput(huge, 1, 15000)},
		{
			name: "an offset that is not a number",
			in: Input{
				FilePath: big, Ranged: true,
				ToolInput: map[string]any{"file_path": big, "offset": "1", "limit": float64(800)},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeTestFile(
				t,
				transcript,
				`{"type":"user","message":{"role":"user","content":"hi"}}`+"\n"+tt.history,
			)
			in := tt.in
			in.TranscriptPath = transcript
			d := checkRead(in)
			if (d != nil) != tt.deny {
				t.Fatalf("Check(%v) = %v, want deny %v", in.ToolInput, d, tt.deny)
			}
		})
	}
}

// TestLargeReadRangedRefusal pins the refusal for the range that crosses
// the share: it names the file, how much of it the agent's Reads already
// put in context and where this one would take that, hands over the
// csl_ask call, and says in one line that a small region passes.
func TestLargeReadRangedRefusal(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	writeTestFile(
		t,
		transcript,
		readResultLine(big, 1, 200, bigLines)+readResultLine(big, 201, 200, bigLines),
	)
	in := rangedInput(big, 401, 200)
	in.TranscriptPath = transcript
	d := checkRead(in)
	if d == nil {
		t.Fatal("Check = nil, want a denial")
	}
	wants := []string{
		"belt[large-read]: ", big, "has 800 lines", "put 400 of them in context",
		"bring that to 600, past 50% of the file",
		`csl_ask(question: "<what you need from it>", queries: ["f:^internal/big\\.go$"], repo: "^acme/widget$")`,
		"a range of at most 100 lines passes this guard",
	}
	for _, want := range wants {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q does not contain %q", d.Reason, want)
		}
	}
	if n := strings.Count(d.Reason, "\n") + 1; n != 3 {
		t.Errorf("reason is %d lines, want 3: %q", n, d.Reason)
	}
}

// TestLargeReadRangedFollowsConfig: ranged_read_share and small_range_lines
// move the rule, and the refusal states the configured values.
func TestLargeReadRangedFollowsConfig(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	g := NewLargeRead(config.Config{Guards: map[string]config.Toggle{
		LargeReadID: {RangedReadShare: 0.25, SmallRangeLines: 50},
	}})
	check := func(offset, limit int) *Denial {
		in := rangedInput(big, offset, limit)
		in.Event, in.TranscriptPath = EventRead, transcript
		return g.Check(in)
	}
	if d := check(1, 200); d != nil {
		t.Errorf("200 of 800 lines at share 0.25: Check = %q, want allow", d.Reason)
	}
	d := check(1, 201)
	if d == nil {
		t.Fatal("201 of 800 lines at share 0.25: Check = nil, want a denial")
	}
	for _, want := range []string{"past 25% of the file", "at most 50 lines"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q does not contain %q", d.Reason, want)
		}
	}
	writeTestFile(t, transcript, readResultLine(big, 1, 400, bigLines))
	if d := check(401, 50); d != nil {
		t.Errorf("a 50-line region past the share: Check = %q, want allow", d.Reason)
	}
	if d := check(401, 51); d == nil {
		t.Error("a 51-line region past the share: Check = nil, want a denial")
	}
}

// TestLargeReadRangedCountsTheAgentsOwnReads: a subagent's Reads are in its
// own transcript, and the main thread's Reads are not in its context.
func TestLargeReadRangedCountsTheAgentsOwnReads(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	subagent := filepath.Join(
		strings.TrimSuffix(transcript, ".jsonl"),
		"subagents",
		"agent-a1.jsonl",
	)
	writeTestFile(t, transcript, readResultLine(big, 1, 400, bigLines))
	writeTestFile(t, subagent, "")
	in := rangedInput(big, 401, 200)
	in.TranscriptPath, in.AgentID = transcript, "a1"
	if d := checkRead(in); d != nil {
		t.Errorf("subagent, main thread read the file: Check = %q, want allow", d.Reason)
	}
	writeTestFile(t, subagent, readResultLine(big, 1, 400, bigLines))
	if d := checkRead(in); d == nil {
		t.Error("subagent read the file itself: Check = nil, want a denial")
	}
}

// TestLargeReadCountsSinceTheLastCompaction: a compaction takes the lines
// earlier Reads returned out of context, so only Reads after the last one
// count. An edit before it still passes the file, as an edit did before
// Reads were counted. A compaction nested inside another line is not one.
func TestLargeReadCountsSinceTheLastCompaction(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	read := func(spans ...[2]int) string { return readSpans(big, spans...) }
	nested := `{"type":"progress","data":{"message":{"type":"system","subtype":"compact_boundary"}}}` + "\n"
	tests := []struct {
		name, history string
		in            Input
		deny          bool
		wants         []string
	}{
		{
			name:    "Reads before a compaction count for nothing",
			history: read([2]int{1, 400}) + compactLine,
			in:      rangedInput(big, 401, 200),
		},
		{
			name:    "Reads after a compaction count",
			history: read([2]int{501, 800}) + compactLine + read([2]int{1, 300}),
			in:      rangedInput(big, 301, 150),
			deny:    true,
			wants: []string{
				"put 300 of them in context",
				"bring that to 450, past 50% of the file",
			},
		},
		{
			name:    "only the last compaction counts",
			history: read([2]int{1, 400}) + compactLine + read([2]int{1, 400}) + compactLine,
			in:      rangedInput(big, 401, 200),
		},
		{
			name:    "a compaction nested in another line",
			history: read([2]int{1, 400}) + nested,
			in:      rangedInput(big, 401, 200),
			deny:    true,
		},
		{
			name:    "an edit before a compaction, ranged",
			history: editLine("Edit", big) + compactLine + read([2]int{1, 400}),
			in:      rangedInput(big, 401, 300),
		},
		{
			name:    "an edit before a compaction, whole file",
			history: editLine("Edit", big) + compactLine,
			in:      Input{FilePath: big},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeTestFile(t, transcript, tt.history)
			in := tt.in
			in.TranscriptPath = transcript
			d := checkRead(in)
			if (d != nil) != tt.deny {
				t.Fatalf("Check(%v) = %v, want deny %v", in.ToolInput, d, tt.deny)
			}
			for _, want := range tt.wants {
				if !strings.Contains(d.Reason, want) {
					t.Errorf("reason %q does not contain %q", d.Reason, want)
				}
			}
		})
	}
}

// TestLargeReadRefusalPastTheShare: once small Reads, which pass unchecked,
// have taken the count past the share, neither refusal says that ranges
// still pass until the share. Both say only a small range passes.
func TestLargeReadRefusalPastTheShare(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	writeTestFile(t, transcript, readSpans(big, [2]int{1, 100}, [2]int{101, 200}, [2]int{201, 300},
		[2]int{301, 400}, [2]int{401, 500}))
	tests := []struct {
		name   string
		in     Input
		wants  []string
		absent string
	}{
		{
			name: "whole file",
			in:   Input{FilePath: big},
			wants: []string{
				"your Reads already cover 500 of its lines, past 50%",
				"only a range of at most 100 lines passes this guard",
			},
			absent: "until your Reads cover",
		},
		{
			name: "ranged",
			in:   rangedInput(big, 501, 200),
			wants: []string{
				"put 500 of them in context; that is past 50% of the file already",
				"a range of at most 100 lines passes this guard",
			},
			absent: "bring that to",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := tt.in
			in.TranscriptPath = transcript
			d := checkRead(in)
			if d == nil {
				t.Fatal("Check = nil, want a denial")
			}
			for _, want := range tt.wants {
				if !strings.Contains(d.Reason, want) {
					t.Errorf("reason %q does not contain %q", d.Reason, want)
				}
			}
			if strings.Contains(d.Reason, tt.absent) {
				t.Errorf("reason %q contains %q", d.Reason, tt.absent)
			}
			if n := strings.Count(d.Reason, "\n") + 1; n != 3 {
				t.Errorf("reason is %d lines, want 3: %q", n, d.Reason)
			}
		})
	}
}

// TestLargeReadRangedPassesWithoutATranscript: a ranged Read the guard
// would refuse passes when the agent's transcript is not there or cannot
// be read to its end, since the guard cannot tell what it already read.
func TestLargeReadRangedPassesWithoutATranscript(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	in := rangedInput(big, 1, 2000)
	in.TranscriptPath = transcript
	if d := checkRead(in); d == nil {
		t.Fatal("with the transcript: Check = nil, want a denial")
	}
	for name, path := range map[string]string{
		"no transcript path":                 "",
		"transcript missing":                 filepath.Join(filepath.Dir(transcript), "gone.jsonl"),
		"transcript unreadable, a directory": filepath.Dir(transcript),
	} {
		t.Run(name, func(t *testing.T) {
			in.TranscriptPath = path
			if d := checkRead(in); d != nil {
				t.Errorf("Check = %q, want allow", d.Reason)
			}
		})
	}
}

// TestLargeReadScansLongTranscriptLines: a transcript line longer than the
// scan's buffer still counts whole, the Read result after it included.
func TestLargeReadScansLongTranscriptLines(t *testing.T) {
	_, big, transcript := largeReadHome(t)
	long := `{"type":"user","message":{"role":"user","content":"` +
		strings.Repeat("x", 3*transcriptChunk+7) + ` big.go"}}` + "\n"
	writeTestFile(t, transcript, long+readSpans(big, [2]int{1, 400})+long)
	in := rangedInput(big, 401, 200)
	in.TranscriptPath = transcript
	if d := checkRead(in); d == nil {
		t.Error("Check = nil, want a denial: the Read result between long lines counts")
	}
}
