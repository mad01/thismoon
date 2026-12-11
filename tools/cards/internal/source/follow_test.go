package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cardLines is the card lines for ids, each ended by a newline.
func cardLines(ids ...string) string {
	var b strings.Builder
	for _, id := range ids {
		b.WriteString(cardLine(id) + "\n")
	}
	return b.String()
}

func TestFollowStartsWithLastLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	writeFile(t, path, cardLines("a", "b", "c", "d", "e"))
	r := startAsync(t, Spec{Follow: path, Last: 2})
	r.rec.waitForCards(t, "d", "e")

	appendFile(t, path, cardLines("f"))
	r.rec.waitForCards(t, "d", "e", "f")
	err := r.stop(t)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	checkEnd(t, r.rec.snapshot(), err)
}

func TestFollowPassesAppendedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	writeFile(t, path, cardLines("a"))
	r := startAsync(t, Spec{Follow: path, Last: 1})
	r.rec.waitForCards(t, "a")

	appendFile(t, path, cardLines("b"))
	appendFile(t, path, cardLines("c"))
	msgs := r.rec.waitForCards(t, "a", "b", "c")
	if ended(msgs) {
		t.Errorf("got an end while following: %s", describe(msgs))
	}
}

func TestFollowPicksUpFileCreatedLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	r := startAsync(t, Spec{Follow: path, Last: 10})

	writeFile(t, path, cardLines("a", "b"))
	r.rec.waitForCards(t, "a", "b")
	appendFile(t, path, cardLines("c"))
	r.rec.waitForCards(t, "a", "b", "c")
}

func TestFollowReadsTruncatedFileFromStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	long := strings.Repeat("x", 100)
	writeFile(t, path, cardLines(long+"1", long+"2"))
	r := startAsync(t, Spec{Follow: path, Last: 10})
	r.rec.waitForCards(t, long+"1", long+"2")

	writeFile(t, path, cardLines("c"))
	r.rec.waitForCards(t, long+"1", long+"2", "c")
}

func TestFollowReadsReplacedFileFromStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cards.jsonl")
	writeFile(t, path, cardLines("a"))
	r := startAsync(t, Spec{Follow: path, Last: 10})
	r.rec.waitForCards(t, "a")

	next := filepath.Join(dir, "cards.jsonl.next")
	writeFile(t, next, cardLines("b", "c"))
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	r.rec.waitForCards(t, "a", "b", "c")
	appendFile(t, path, cardLines("d"))
	r.rec.waitForCards(t, "a", "b", "c", "d")
}

func TestFollowJoinsPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	writeFile(t, path, cardLines("a"))
	r := startAsync(t, Spec{Follow: path, Last: 10})
	r.rec.waitForCards(t, "a")

	b := cardLine("b")
	appendFile(t, path, b[:10])
	appendFile(t, path, b[10:]+"\n")
	msgs := r.rec.waitForCards(t, "a", "b")
	if errs := lineErrs(msgs); len(errs) > 0 {
		t.Errorf("line errors %v, want the partial line joined", errs)
	}
}

func TestFollowThroughFilter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "words.log")
	writeFile(t, path, "a\nb\n")
	toCard := `s/.*/{"type":"card","id":"&","lines":["&"]}/`
	r := startAsync(t, Spec{Follow: path, Last: 10, Through: []string{"sed", "-u", toCard}})
	r.rec.waitForCards(t, "a", "b")

	appendFile(t, path, "c\n")
	r.rec.waitForCards(t, "a", "b", "c")
	err := r.stop(t)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want context.Canceled", err)
	}
	checkEnd(t, r.rec.snapshot(), err)
}

func TestFollowEndsWhenThroughExits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	writeFile(t, path, cardLines("a", "b"))
	script := `read -r line; echo "$line"; echo "filter broke" >&2; exit 4`
	r := startAsync(t, Spec{Follow: path, Last: 10, Through: []string{"sh", "-c", script}})

	err := r.wait(t)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 4 {
		t.Fatalf("Start = %v, want an exit error with status 4", err)
	}
	if got := err.Error(); !strings.HasPrefix(got, "source: sh -c") ||
		!strings.HasSuffix(got, ": filter broke") {
		t.Errorf("error %q, want the command named and its stderr line", got)
	}
	msgs := r.rec.snapshot()
	if ids := cardIDs(msgs); len(ids) != 1 || ids[0] != "a" {
		t.Errorf("cards = %v, want [a], the one line the filter passed", ids)
	}
	checkEnd(t, msgs, err)
}

func TestFollowThroughMissingProgram(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cards.jsonl")
	writeFile(t, path, cardLines("a"))
	r := startAsync(t, Spec{Follow: path, Through: []string{"cards-source-test-no-such-program"}})
	if err := r.wait(t); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("Start = %v, want exec.ErrNotFound", err)
	}
}

func TestFollowMissingDirEnds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-such-dir", "cards.jsonl")
	r := startAsync(t, Spec{Follow: path})
	err := r.wait(t)
	if !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "source: watch ") {
		t.Errorf("Start = %v, want a watch error for the missing directory", err)
	}
	checkEnd(t, r.rec.snapshot(), err)
}

// newTailer returns a tailer for path that writes to out, with no watch:
// the test calls start and sync itself.
func newTailer(t *testing.T, path string, out *bytes.Buffer) *tailer {
	t.Helper()
	tl := &tailer{path: path, w: out, buf: make([]byte, readChunk)}
	t.Cleanup(tl.drop)
	return tl
}

// check fails the test when err is set or out does not hold want.
func check(t *testing.T, step string, err error, out *bytes.Buffer, want string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	if out.String() != want {
		t.Fatalf("%s: passed on %q, want %q", step, out.String(), want)
	}
}

func TestTailerStartsWithLastCompleteLines(t *testing.T) {
	cases := []struct {
		content string
		last    int
		want    string
	}{
		{"a\nb\nc\n", 0, ""},
		{"a\nb\nc\n", 1, "c\n"},
		{"a\nb\nc\n", 2, "b\nc\n"},
		{"a\nb\nc\n", 5, "a\nb\nc\n"},
		{"a\n\nc\n", 2, "\nc\n"},
		// A line not ended yet is held, and not counted.
		{"a\nb\nc", 0, ""},
		{"a\nb\nc", 1, "b\n"},
		{"a\nb\nc", 5, "a\nb\n"},
		{"abc", 5, ""},
		{"", 5, ""},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q last %d", tc.content, tc.last), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "f")
			writeFile(t, path, tc.content)
			var out bytes.Buffer
			tl := newTailer(t, path, &out)
			check(t, "start", tl.start(tc.last), &out, tc.want)
		})
	}
}

func TestTailerLastLinesAcrossChunks(t *testing.T) {
	var lines []string
	for i := range 300 {
		lines = append(lines, fmt.Sprintf("%04d %s\n", i, strings.Repeat("y", 995)))
	}
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path, strings.Join(lines, ""))
	var out bytes.Buffer
	tl := newTailer(t, path, &out)
	check(t, "start", tl.start(150), &out, strings.Join(lines[150:], ""))
}

func TestTailerHoldsLineUntilNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path, "a\n")
	var out bytes.Buffer
	tl := newTailer(t, path, &out)
	check(t, "start", tl.start(10), &out, "a\n")

	appendFile(t, path, "b-par")
	check(t, "partial", tl.sync(), &out, "a\n")
	appendFile(t, path, "t\nc")
	check(t, "completed", tl.sync(), &out, "a\nb-part\n")
}

func TestTailerTruncateDropsHeldLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path, "first\nheld")
	var out bytes.Buffer
	tl := newTailer(t, path, &out)
	check(t, "start", tl.start(10), &out, "first\n")

	writeFile(t, path, "x\n")
	check(t, "truncated", tl.sync(), &out, "first\nx\n")
}

func TestTailerReplaceDrainsOldFileThenReadsNew(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	writeFile(t, path, "a\n")
	var out bytes.Buffer
	tl := newTailer(t, path, &out)
	check(t, "start", tl.start(10), &out, "a\n")

	appendFile(t, path, "b\nheld")
	next := filepath.Join(dir, "f.next")
	writeFile(t, next, "c\nd\n")
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	check(t, "replaced", tl.sync(), &out, "a\nb\nc\nd\n")
}

func TestTailerRemoveThenCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path, "a\nheld")
	var out bytes.Buffer
	tl := newTailer(t, path, &out)
	check(t, "start", tl.start(10), &out, "a\n")

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(t, "removed", tl.sync(), &out, "a\n")
	writeFile(t, path, "e\n")
	check(t, "created", tl.sync(), &out, "a\ne\n")
}

func TestTailerPassesOverlongHeldLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path, "")
	var out bytes.Buffer
	tl := newTailer(t, path, &out)
	check(t, "start", tl.start(0), &out, "")

	long := strings.Repeat("z", maxHeld+1)
	appendFile(t, path, long)
	check(t, "overlong", tl.sync(), &out, long)
}
