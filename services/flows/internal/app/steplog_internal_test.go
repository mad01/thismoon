package app

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/flow"
)

// tryStart is when the tries in these tests start, in a zone other than
// UTC, so a test sees the log write UTC.
var tryStart = time.Date(2026, 12, 12, 7, 30, 0, 0, time.FixedZone("CET", 3600))

// tryOf returns a try of step s of run, ending with exit code 1, that wrote
// lines on stderr 250ms apart.
func tryOf(run string, lines ...string) flow.TryRecord {
	rec := flow.TryRecord{Run: run, Step: "s", Try: 1, Start: tryStart, End: "exit code 1"}
	for i, text := range lines {
		rec.Stderr = append(
			rec.Stderr,
			flow.Line{At: tryStart.Add(time.Duration(i+1) * 250 * time.Millisecond), Text: text},
		)
	}
	rec.Took = time.Duration(len(lines)+1) * 250 * time.Millisecond
	return rec
}

// inRound returns rec as a try in round n of a repeat.
func inRound(rec flow.TryRecord, n int) flow.TryRecord {
	rec.Round = n
	return rec
}

// readLog returns the log file at path, failing the test when it cannot.
func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestStepLogBlock(t *testing.T) {
	for _, tc := range []struct {
		name string
		rec  flow.TryRecord
		want string
	}{
		{"stderr", tryOf("demo.k1", "one", "two"), "" +
			"2026-12-12T06:30:00.000Z demo.k1 s 1 start\n" +
			"2026-12-12T06:30:00.250Z demo.k1 s 1 | one\n" +
			"2026-12-12T06:30:00.500Z demo.k1 s 1 | two\n" +
			"2026-12-12T06:30:00.750Z demo.k1 s 1 end exit code 1, took 750ms\n"},
		{"no stderr", tryOf("demo.k2"), "" +
			"2026-12-12T06:30:00.000Z demo.k2 s 1 start\n" +
			"2026-12-12T06:30:00.250Z demo.k2 s 1 end exit code 1, took 250ms\n"},
		{"round of a repeat", inRound(tryOf("demo.k3", "one"), 3), "" +
			"2026-12-12T06:30:00.000Z demo.k3 s#3 1 start\n" +
			"2026-12-12T06:30:00.250Z demo.k3 s#3 1 | one\n" +
			"2026-12-12T06:30:00.500Z demo.k3 s#3 1 end exit code 1, took 500ms\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newStepLog(t.TempDir(), "demo")
			l.Record(tc.rec)
			if got := readLog(t, l.path()); got != tc.want {
				t.Errorf("log =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestStepLogBlockCap: a flood of short lines loses its oldest lines, so
// the block stays within LogBlock and says how much it skipped.
func TestStepLogBlockCap(t *testing.T) {
	rec := tryOf("demo.k1")
	rec.Skipped = 7
	for i := range flow.LogTail / 2 {
		rec.Stderr = append(rec.Stderr, flow.Line{At: tryStart, Text: fmt.Sprint(i % 10)})
	}
	block := formatTry(rec)
	lines := strings.Split(strings.TrimSuffix(string(block), "\n"), "\n")
	if len(block) > LogBlock || !strings.Contains(lines[1], " skipped ") {
		t.Fatalf("block of %d bytes, second line %q; want at most %d and a skipped line",
			len(block), lines[1], LogBlock)
	}
	kept := len(lines) - 3
	var skipped int
	if _, err := fmt.Sscanf(lines[1][strings.Index(lines[1], "skipped"):], "skipped %d bytes", &skipped); err != nil {
		t.Fatal(err)
	}
	if want := rec.Skipped + 2*(len(rec.Stderr)-kept); skipped != want {
		t.Errorf("skipped %d bytes, want %d", skipped, want)
	}
	if last := lines[len(lines)-2]; !strings.HasSuffix(
		last,
		fmt.Sprintf("| %d", (len(rec.Stderr)-1)%10),
	) {
		t.Errorf("the last stderr line is %q, want the newest", last)
	}
}

// logLine matches a line of the log and captures its run id and what
// follows the try.
var logLine = regexp.MustCompile(
	`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z (demo\.k\d+) s 1 (start|\| x+|end exit code 1, took [0-9.hms]+)$`,
)

// TestStepLogConcurrentBlocks: the tries of several workers append at
// once, and every block stays whole: no line splits another, and no
// block's lines mix with another's.
func TestStepLogConcurrentBlocks(t *testing.T) {
	l := newStepLog(t.TempDir(), "demo")
	const workers, tries, lines = 8, 20, 50
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range tries {
				stderr := make([]string, lines)
				for j := range stderr {
					stderr[j] = strings.Repeat("x", 100+j)
				}
				l.Record(tryOf(fmt.Sprintf("demo.k%d", w*tries+i), stderr...))
			}
		})
	}
	wg.Wait()

	f, err := os.Open(l.path())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var blocks int
	var run string // the run of the block under way, "" between blocks
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := logLine.FindStringSubmatch(sc.Text())
		switch {
		case m == nil:
			t.Fatalf("line %q is not a whole log line", sc.Text())
		case run == "" && m[2] == "start":
			run = m[1]
		case run != m[1] || m[2] == "start":
			t.Fatalf("line %q inside the block of %s", sc.Text(), run)
		case strings.HasPrefix(m[2], "end"):
			run = ""
			blocks++
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if blocks != workers*tries || run != "" {
		t.Errorf("%d whole blocks (last open: %q), want %d", blocks, run, workers*tries)
	}
}

// TestStepLogRotates: a block that would take the log past LogMax moves it
// to .log.1, in place of the one there; no block splits across the files.
func TestStepLogRotates(t *testing.T) {
	l := newStepLog(t.TempDir(), "demo")
	stderr := make([]string, 1000)
	for i := range stderr {
		stderr[i] = strings.Repeat("x", 1000)
	}
	const tries = 25 // about 25 MiB: two moves
	for i := range tries {
		l.Record(tryOf(fmt.Sprintf("demo.k%d", i), stderr...))
	}
	current, old := readLog(t, l.path()), readLog(t, l.path()+".1")
	for _, text := range []string{current, old} {
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		first, last := logLine.FindStringSubmatch(
			lines[0],
		), logLine.FindStringSubmatch(
			lines[len(lines)-1],
		)
		if len(text) > LogMax || first == nil || first[2] != "start" || last == nil ||
			!strings.HasPrefix(last[2], "end") {
			t.Errorf("a file of %d bytes, want at most %d of whole blocks", len(text), LogMax)
		}
	}
	if strings.Contains(old, " demo.k0 ") ||
		!strings.Contains(current, fmt.Sprintf(" demo.k%d ", tries-1)) {
		t.Error(
			"the second move did not replace the first file, or the newest try is not in the log",
		)
	}
	if blocks := strings.Count(current+old, " start\n"); blocks >= tries ||
		blocks < LogMax/(1<<20) {
		t.Errorf(
			"the two files hold %d blocks, want fewer than %d and at least %d",
			blocks,
			tries,
			LogMax/(1<<20),
		)
	}
	if _, err := os.Stat(l.path() + ".2"); !os.IsNotExist(err) {
		t.Errorf("a .log.2 exists (err %v); one move only", err)
	}
}

func TestStepLogPermissions(t *testing.T) {
	l := newStepLog(t.TempDir(), "demo")
	l.Record(tryOf("demo.k1", "secret-ish"))
	if err := os.Rename(l.path(), l.path()+".x"); err != nil { // so the next file is new
		t.Fatal(err)
	}
	l.Record(tryOf("demo.k2"))
	for path, want := range map[string]os.FileMode{
		l.dir:           os.ModeDir | logDirMode,
		l.path():        logFileMode,
		l.path() + ".x": logFileMode,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != want {
			t.Errorf("%s has mode %v, want %v", filepath.Base(path), info.Mode(), want)
		}
	}
}

// TestStepLogWriteFails: a log that cannot be written is told once per
// spell of failures, and Record returns as usual.
func TestStepLogWriteFails(t *testing.T) {
	stateDir := t.TempDir()
	l := newStepLog(stateDir, "demo")
	var told []string
	l.logf = func(format string, args ...any) { told = append(told, fmt.Sprintf(format, args...)) }

	// logs is a file, so the directory cannot be made.
	if err := os.WriteFile(filepath.Join(stateDir, logsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l.Record(tryOf("demo.k1"))
	l.Record(tryOf("demo.k2"))
	if len(told) != 1 ||
		!strings.Contains(told[0], "workflow demo: the step log cannot be written") {
		t.Fatalf("told %q, want one warning that names the workflow", told)
	}

	if err := os.Remove(filepath.Join(stateDir, logsDir)); err != nil {
		t.Fatal(err)
	}
	l.Record(tryOf("demo.k3"))
	if err := os.Chmod(l.path(), 0o400); err != nil { // the log works, then is read-only
		t.Fatal(err)
	}
	l.Record(tryOf("demo.k4"))
	l.Record(tryOf("demo.k5"))
	if len(told) != 2 {
		t.Errorf("told %d warnings, want 2: one per spell of failures", len(told))
	}
	if text := readLog(t, l.path()); !strings.Contains(text, " demo.k3 ") ||
		strings.Contains(text, " demo.k4 ") {
		t.Errorf("log = %q, want only the try written between the two spells", text)
	}
}
