package app

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// The log file of each workflow, logs/<workflow>.log under the state
// directory. Each try of one of the workflow's run steps appends one block
// to it when the try ends: a start line, the try's stderr, an end line.
// Every line of a block starts with the time, the run id, the step and the
// try:
//
//	2026-12-12T06:30:00.123Z demo.at-2026-12-12-0630z fetch 1 start
//	2026-12-12T06:30:00.456Z demo.at-2026-12-12-0630z fetch 1 | a line of stderr
//	2026-12-12T06:30:01.789Z demo.at-2026-12-12-0630z fetch 1 end exit code 1, took 1.666s
//
// The time is UTC: the start, when a stderr line's first byte came, the
// end. A try in a round of a repeat names its step as the round's step,
// "<step>#<round>", such as "poll#3". A block whose stderr was cut has a
// "skipped <n> bytes of earlier stderr" line after its start line.
const (
	// LogMax is the size at which a workflow's log moves to
	// <workflow>.log.1, in place of the one there, before the next block:
	// the two files hold at most about twice LogMax.
	LogMax = 10 << 20
	// LogBlock bounds one try's block: its oldest stderr lines go first.
	// It is twice flow.LogTail, so the line prefixes fit beside the stderr
	// a try keeps; only a flood of short lines loses more.
	LogBlock = 2 * flow.LogTail

	logFileMode = 0o600 // stderr may hold what only the owner should read
	logDirMode  = 0o700
	logTime     = "2006-01-02T15:04:05.000Z07:00" // in UTC, so always 24 bytes
)

// stepLog is the log file of one workflow's run steps, a flow.TryLog. The
// tries of the workflow's workers append to it at once; a block is written
// whole, under mu, so no block splits another. A block that cannot be
// written is told once with logf, and the next once a write has worked
// again; the try goes on either way.
type stepLog struct {
	workflow string
	dir      string                           // the logs directory
	logf     func(format string, args ...any) // log.Printf in serve

	mu      sync.Mutex
	failing bool // the last write failed and was told
}

// newStepLog returns the log of workflow under stateDir. It creates
// nothing: the first block does.
func newStepLog(stateDir, workflow string) *stepLog {
	return &stepLog{workflow: workflow, dir: filepath.Join(stateDir, logsDir), logf: log.Printf}
}

// path is the log file.
func (l *stepLog) path() string { return filepath.Join(l.dir, l.workflow+".log") }

// Record appends the block of rec to the log.
func (l *stepLog) Record(rec flow.TryRecord) {
	block := formatTry(rec)
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.write(block)
	switch {
	case err != nil && !l.failing:
		l.failing = true
		l.logf("flows: workflow %s: the step log cannot be written, its steps go on: %v",
			l.workflow, err)
	case err == nil:
		l.failing = false
	}
}

// write appends block to the log file, after it moves a file that block
// would take past LogMax to .log.1.
func (l *stepLog) write(block []byte) error {
	if err := os.MkdirAll(l.dir, logDirMode); err != nil {
		return err
	}
	path := l.path()
	if err := rotate(path, int64(len(block))); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, logFileMode)
	if err != nil {
		return err
	}
	_, err = f.Write(block)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// rotate moves the file at path to path.1, in place of the one there,
// when n more bytes would take it past LogMax.
func rotate(path string, n int64) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Size()+n <= LogMax:
		return nil
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return fmt.Errorf("move the full log aside: %w", err)
	}
	return nil
}

// formatTry returns the block of rec, at most LogBlock bytes: its oldest
// stderr lines go when they would pass it.
func formatTry(rec flow.TryRecord) []byte {
	step := rec.Step
	if rec.Round > 0 {
		step += "#" + strconv.Itoa(rec.Round)
	}
	head := " " + rec.Run + " " + step + " " + strconv.Itoa(rec.Try) + " "
	stamp := func(at time.Time) string { return at.UTC().Format(logTime) + head }
	startLine := stamp(rec.Start) + "start\n"
	skippedLine := func(n int) string {
		return stamp(rec.Start) + "skipped " + strconv.Itoa(n) + " bytes of earlier stderr\n"
	}
	endLine := stamp(rec.Start.Add(rec.Took)) + "end " + rec.End + ", took " +
		rec.Took.Round(time.Millisecond).String() + "\n"

	// Keep the newest lines that fit beside the start, skipped and end lines.
	room := LogBlock - len(startLine) - len(skippedLine(math.MaxInt)) - len(endLine)
	perLine := len(stamp(rec.Start)) + len("| \n")
	first := len(rec.Stderr)
	for first > 0 && perLine+len(rec.Stderr[first-1].Text) <= room {
		first--
		room -= perLine + len(rec.Stderr[first].Text)
	}
	skipped := rec.Skipped
	for _, line := range rec.Stderr[:first] {
		skipped += len(line.Text) + 1
	}

	var b bytes.Buffer
	b.WriteString(startLine)
	if skipped > 0 {
		b.WriteString(skippedLine(skipped))
	}
	for _, line := range rec.Stderr[first:] {
		b.WriteString(stamp(line.At))
		b.WriteString("| ")
		b.WriteString(line.Text)
		b.WriteByte('\n')
	}
	b.WriteString(endLine)
	return b.Bytes()
}
