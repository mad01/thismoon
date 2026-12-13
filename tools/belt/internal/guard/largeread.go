package guard

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/cslindex"
)

// LargeReadID identifies the guard against whole-file reads of large files.
const LargeReadID = "large-read"

// nonTextExts are Read targets that are not lines of text. Read renders an
// image as pixels, a PDF by pages and a notebook as cells, so a line count
// says nothing about what the read costs.
var nonTextExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".ico": true, ".tif": true, ".tiff": true, ".heic": true,
	".pdf": true, ".ipynb": true,
}

// editTools are the tool calls that change the file their input's file_path
// names. NotebookEdit names a notebook_path instead, and a notebook read
// passes anyway.
var editTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true}

// toolUseMarker picks the transcript lines worth decoding: a line holding a
// tool call carries it.
var toolUseMarker = []byte(`"tool_use"`)

// compactMarker picks the transcript lines that may mark a compaction,
// which Claude Code records in the same transcript. Like readResultMarker
// it holds quotes, so a JSON string that mentions it does not match.
var compactMarker = []byte(`"subtype":"compact_boundary"`)

// lineCountChunk is how much of a file one read takes while counting lines.
const lineCountChunk = 32 << 10

// transcriptChunk is the buffer a transcript scan reads through. A longer
// line is gathered from several reads into one slice.
const transcriptChunk = 64 << 10

// LargeRead refuses a Read with no offset and no limit of a text file of
// large_file_lines or more that csl indexes, in a csl-indexed repo or a
// linked worktree of one, and hands over the csl_ask call for that file
// instead, or for a file too long for any csl_ask call says to read it in
// ranges. The read-size hint said the same after the read, when the tokens
// were already spent; this says it before. Ranged reads of such a file pass
// until the agent's Reads of it would cover ranged_read_share of its lines
// (checkRanged). A file that call cannot answer from passes, and so does a
// file this agent already edited or wrote in the session. Everything the
// guard cannot judge passes: a wrong refusal blocks work, a missed one
// costs tokens.
type LargeRead struct {
	minLines   int
	share      float64
	smallRange int
}

// NewLargeRead builds the guard. Besides enabled, it reads the top-level
// large_file_lines, the threshold it shares with the read-size hint, and
// its own ranged_read_share and small_range_lines.
func NewLargeRead(cfg config.Config) *LargeRead {
	t := cfg.Guards[LargeReadID]
	return &LargeRead{
		minLines:   cfg.LargeFileThreshold(),
		share:      t.RangedShare(),
		smallRange: t.SmallRange(),
	}
}

func (g *LargeRead) ID() string    { return LargeReadID }
func (g *LargeRead) Event() string { return EventRead }

// Check runs the cheap tests first: the path and a small range need no
// filesystem, and the line count stops at the threshold. Only after the
// line count and the index lookup pass is the whole file read for
// csl_ask's NUL check and line count, and the transcript only after that.
func (g *LargeRead) Check(in Input) *Denial {
	if !filepath.IsAbs(in.FilePath) {
		return nil
	}
	var asked readRange
	if in.Ranged {
		var ok bool
		if asked, ok = askedRange(in.ToolInput); !ok || asked.within(g.smallRange) {
			return nil
		}
	}
	file := filepath.Clean(in.FilePath)
	if nonTextExts[strings.ToLower(filepath.Ext(file))] || !hasLines(file, g.minLines) {
		return nil
	}
	loc, ok := cslindex.Resolve(file)
	if !ok {
		return nil
	}
	lines, ok := cslindex.AskLines(loc.Root, loc.Rel)
	if !ok {
		return nil
	}
	if in.Ranged {
		return g.checkRanged(in, file, loc, lines, asked)
	}
	h, known := historyOf(in.TranscriptPath, in.AgentID, file)
	if !known || h.edited {
		return nil
	}
	return g.refuse(file, loc, lines, h.read.covered(lines))
}

// refuse is the three-line refusal: what the read would cost, then the way
// past it. A file csl_ask can read gets the call for it; one past
// csl_ask's line ceiling gets the ranged read alone, since no call can
// read it. read is how many of the file's lines the agent's Reads already
// put in context: past the share, only a small range still passes, and
// the last line says so.
func (g *LargeRead) refuse(file string, loc cslindex.Located, lines, read int) *Denial {
	call, ok := loc.AskCall(lines)
	if !ok {
		return Reasonf(
			LargeReadID,
			"%s has %d lines, and a Read without offset and limit puts all of them in context.\n"+
				"%s.\n"+
				"Read it in ranges with offset and limit instead: a ranged read passes this guard.",
			file, lines, cslindex.AskTooLong,
		)
	}
	edit := fmt.Sprintf(
		"When you will edit it, Read the region with offset and limit: "+
			"ranges pass this guard until your Reads cover %s of the file.",
		percent(g.share),
	)
	if g.pastShare(read, lines) {
		edit = fmt.Sprintf(
			"When you will edit it, Read only the lines you will change: your Reads already cover %d of its lines, "+
				"past %s, so only a range of at most %d lines passes this guard.",
			read,
			percent(g.share),
			g.smallRange,
		)
	}
	return Reasonf(
		LargeReadID,
		"%s has %d lines or more, and a Read without offset and limit puts all of them in context.\n"+
			"When you need an answer from it, ask instead: %s returns the answer, not the file.\n%s",
		file,
		g.minLines,
		call,
		edit,
	)
}

// hasLines reports whether file is a readable text file of at least n
// lines, the last one counted with or without a trailing newline. It stops
// reading once the count reaches n. A missing file, a directory, a file it
// cannot read and a file with a NUL byte (binary) all report false: Read
// handles those itself, and the guard has nothing to say about them.
func hasLines(file string, n int) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	buf := make([]byte, lineCountChunk)
	lines, open := 0, false // open: the last line read has no newline yet
	for {
		k, err := f.Read(buf)
		chunk := buf[:k]
		if bytes.IndexByte(chunk, 0) >= 0 {
			return false
		}
		lines += bytes.Count(chunk, []byte{'\n'})
		if lines >= n {
			return true
		}
		if k > 0 {
			open = chunk[k-1] != '\n'
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false
		}
	}
	if open {
		lines++
	}
	return lines >= n
}

// fileHistory is what the calling agent's transcript says about one file:
// whether the agent edited or wrote it, and the lines its earlier Reads of
// the file returned.
type fileHistory struct {
	edited bool
	read   lineSpans
}

// historyOf reads the history of file from the transcript Claude Code keeps
// for the agent making this call. The main thread's tool calls are in the
// session transcript the payload names. A subagent's are in a file of its
// own, agent-<id>.jsonl under <session>/subagents/ beside the session
// transcript, and only those count for it: a subagent reviewing what the
// main thread changed is reading, not editing, and the main thread's Reads
// are not in its context. known is false when that transcript cannot be
// found or read to its end, and the guard then allows.
func historyOf(transcriptPath, agentID, file string) (h fileHistory, known bool) {
	path, ok := agentTranscript(transcriptPath, agentID)
	if !ok {
		return fileHistory{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return fileHistory{}, false
	}
	defer func() { _ = f.Close() }()
	if h, err = scanTranscript(f, file); err != nil {
		return fileHistory{}, false
	}
	return h, true
}

// agentTranscript names the transcript holding the calling agent's own tool
// calls. Inside a subagent the payload's transcript_path may name the
// session transcript or the subagent's own file; both resolve to the
// latter. ok is false without a transcript path, and for an agent id that
// is not a plain file name part.
func agentTranscript(transcriptPath, agentID string) (string, bool) {
	if transcriptPath == "" {
		return "", false
	}
	if agentID == "" {
		return transcriptPath, true
	}
	own := "agent-" + agentID + ".jsonl"
	if filepath.Base(own) != own || strings.Contains(agentID, "..") {
		return "", false
	}
	if filepath.Base(transcriptPath) == own {
		return transcriptPath, true
	}
	session := strings.TrimSuffix(transcriptPath, filepath.Ext(transcriptPath))
	return filepath.Join(session, "subagents", own), true
}

// scanTranscript reads the history of file from a transcript in one pass,
// a line at a time. A line is decoded only when it carries the file's base
// name and either a tool call (for an edit) or a Read result's line count,
// or when it may mark a compaction, so a long transcript costs one scan
// plus the decoding of the lines about the file. An edit ends the scan:
// the guard passes the file whatever was read. A compaction drops the
// Reads before it, since their lines left the context with it; an edit
// before it still passes the file, as it did before Reads were counted.
func scanTranscript(r io.Reader, file string) (fileHistory, error) {
	base := []byte(filepath.Base(file))
	var h fileHistory
	err := eachLine(r, func(line []byte) bool {
		if bytes.Contains(line, compactMarker) && compactBoundary(line) {
			h.read = nil
			return true
		}
		if !bytes.Contains(line, base) {
			return true
		}
		if bytes.Contains(line, toolUseMarker) && editsFile(line, file) {
			h = fileHistory{edited: true}
			return false
		}
		if bytes.Contains(line, readResultMarker) {
			if s, ok := readSpan(line, file); ok {
				h.read = append(h.read, s)
			}
		}
		return true
	})
	return h, err
}

// eachLine calls fn with each line of r, its newline included, until fn
// returns false or r ends. A line of any length comes whole: memory grows
// to the longest line, not to the size of r. fn must not keep the line,
// since the next one may reuse its bytes.
func eachLine(r io.Reader, fn func(line []byte) bool) error {
	br := bufio.NewReaderSize(r, transcriptChunk)
	var long []byte // a line longer than the buffer, gathered so far
	for {
		chunk, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		line := chunk
		if len(long) > 0 {
			line = append(long, chunk...)
			long = line[:0]
		}
		if len(line) > 0 && !fn(line) {
			return nil
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// compactBoundary reports whether a transcript line is the one Claude Code
// writes where it compacted the conversation: a system line of subtype
// compact_boundary. Only the line's top level counts, not a record nested
// in another line.
func compactBoundary(line []byte) bool {
	var rec struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	return json.Unmarshal(line, &rec) == nil && rec.Type == "system" &&
		rec.Subtype == "compact_boundary"
}

// editsFile reports whether a transcript line holds an Edit, Write or
// MultiEdit call on file.
func editsFile(line []byte, file string) bool {
	var rec struct {
		Message struct {
			Content []struct {
				Type  string `json:"type"`
				Name  string `json:"name"`
				Input struct {
					FilePath string `json:"file_path"`
				} `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return false
	}
	for _, c := range rec.Message.Content {
		if c.Type == "tool_use" && editTools[c.Name] &&
			filepath.IsAbs(c.Input.FilePath) && filepath.Clean(c.Input.FilePath) == file {
			return true
		}
	}
	return false
}
