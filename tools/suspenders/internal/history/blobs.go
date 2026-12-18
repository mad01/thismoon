package history

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/mad01/thismoon/kit/repofind"
)

// sniffBytes and maxFileBytes are the staged guard's rule for a file git
// shows as binary, so the walk and the guard agree: a NUL byte in the first
// sniffBytes makes a blob binary, and text over maxFileBytes is skipped and
// reported (tools/suspenders/docs/adr/0001).
const (
	sniffBytes   = 8000
	maxFileBytes = 1 << 20
)

// isBinary reports whether content is binary by git's own rule: a NUL byte
// in its first sniffBytes. The walk and the rewriter both use it, so clean
// rewrites the files the scan reads as text and leaves the rest alone.
func isBinary(content []byte) bool {
	return bytes.IndexByte(content[:min(len(content), sniffBytes)], 0) >= 0
}

// restartBytes bounds how much of a blob the reader reads through without
// keeping it. Past it, starting a new cat-file costs less than reading the
// rest of a large binary.
const restartBytes = 4 << 20

// lineFunc receives one added line and its number in the new blob.
type lineFunc func(lineNum int, line string) error

// blob is what the walk keeps of a blob it reads: its size, whether it is
// binary by content, and its content when that is text the caller keeps.
type blob struct {
	size    int64
	binary  bool
	content []byte
}

// blobReader reads blobs from one `git cat-file --batch` that lives for the
// whole walk, started on first use. It holds one blob at a time, so memory
// does not grow with the history.
type blobReader struct {
	repoPath string
	cmd      *exec.Cmd
	in       io.WriteCloser
	out      *bufio.Reader
	stderr   bytes.Buffer
}

// textBlobLines visits the lines a file diff adds when git showed the file
// only as binary. An attribute such as -diff or binary makes git say that of
// a text file, so the walk judges the new blob by content, as the staged
// guard does. A binary blob adds nothing, and text over maxFileBytes goes to
// skip instead of being read.
func (r *blobReader) textBlobLines(
	oldID, newID string,
	emit lineFunc,
	skip func(string) error,
) error {
	nb, err := r.read(newID, true)
	if err != nil {
		return err
	}
	if nb.binary {
		return nil
	}
	if nb.size > maxFileBytes {
		return skip(fmt.Sprintf("text git diffs as binary, exceeds %d bytes", maxFileBytes))
	}
	if hasBlob(oldID) {
		ob, err := r.read(oldID, false)
		if err != nil {
			return err
		}
		if !ob.binary {
			return blobDiffLines(r.repoPath, oldID, newID, emit)
		}
	}
	// No earlier text to diff against, so every line is new.
	return numberLines(nb.content, emit)
}

// hasBlob reports whether id names a blob. An empty or all-zero id is the
// missing side of an added file or of a typechange.
func hasBlob(id string) bool {
	return strings.Trim(id, "0") != ""
}

// read returns the blob id names. It judges binary from the first
// sniffBytes before it reads on, and keeps the content only when keep is set
// and the blob is text of at most maxFileBytes. A blob git cannot find fails
// the walk (tools/suspenders/docs/adr/0001).
func (r *blobReader) read(id string, keep bool) (blob, error) {
	b, err := r.readRecord(id, keep)
	if err != nil {
		r.kill()
		return blob{}, fmt.Errorf("git cat-file --batch %s: %w%s", id, err, r.stderrNote())
	}
	return b, nil
}

func (r *blobReader) readRecord(id string, keep bool) (blob, error) {
	if r.cmd == nil {
		if err := r.start(); err != nil {
			return blob{}, err
		}
	}
	if _, err := io.WriteString(r.in, id+"\n"); err != nil {
		return blob{}, err
	}
	size, err := r.header(id)
	if err != nil {
		return blob{}, err
	}
	head := make([]byte, min(size, sniffBytes))
	if _, err := io.ReadFull(r.out, head); err != nil {
		return blob{}, err
	}
	b := blob{size: size, binary: isBinary(head)}
	rest := size - int64(len(head))
	if keep && !b.binary && size <= maxFileBytes {
		b.content = make([]byte, size)
		copy(b.content, head)
		if _, err := io.ReadFull(r.out, b.content[len(head):]); err != nil {
			return blob{}, err
		}
		rest = 0
	}
	return b, r.skipRest(rest)
}

// header reads a "<id> blob <size>" record header. The parsing follows
// readBatchBlob in internal/guard/staged.go.
func (r *blobReader) header(id string) (int64, error) {
	line, err := r.out.ReadString('\n')
	if err != nil {
		return 0, err
	}
	meta := strings.Fields(line)
	if len(meta) != 3 || meta[0] != id || meta[1] != "blob" {
		return 0, fmt.Errorf("unexpected record %q", strings.TrimSpace(line))
	}
	size, err := strconv.ParseInt(meta[2], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("size %q: %w", meta[2], err)
	}
	return size, nil
}

// skipRest moves past the unread rest of a record and the newline that ends
// it. Past restartBytes it stops cat-file instead, and the next read starts
// a new one.
func (r *blobReader) skipRest(rest int64) error {
	if rest > restartBytes {
		r.kill()
		return nil
	}
	if _, err := io.CopyN(io.Discard, r.out, rest); err != nil {
		return err
	}
	if end, err := r.out.ReadByte(); err != nil || end != '\n' {
		return fmt.Errorf("record not terminated")
	}
	return nil
}

func (r *blobReader) start() error {
	cmd := repofind.GitCommand(r.repoPath, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return err
	}
	r.stderr.Reset()
	cmd.Stderr = &r.stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	r.cmd, r.in, r.out = cmd, in, bufio.NewReaderSize(out, 64*1024)
	return nil
}

// close ends cat-file after the walk. Closing its input lets it exit on its
// own, so an exit error is a real failure.
func (r *blobReader) close() error {
	if r.cmd == nil {
		return nil
	}
	_ = r.in.Close()
	err := r.cmd.Wait()
	r.cmd = nil
	if err != nil {
		return fmt.Errorf("git cat-file --batch: %w%s", err, r.stderrNote())
	}
	return nil
}

// kill stops cat-file without reading what it has left to write.
func (r *blobReader) kill() {
	if r.cmd == nil {
		return
	}
	_ = r.cmd.Process.Kill()
	_ = r.cmd.Wait()
	r.cmd = nil
}

func (r *blobReader) stderrNote() string {
	if msg := strings.TrimSpace(r.stderr.String()); msg != "" {
		return ": " + msg
	}
	return ""
}

// numberLines visits each line of content, numbered from 1. It drops a CR
// before the line end, as the patch readers' bufio.Scanner does, so a CRLF
// file yields the same lines whether git shows it as text or as binary.
func numberLines(content []byte, emit lineFunc) error {
	text := strings.TrimSuffix(string(content), "\n")
	if text == "" {
		return nil
	}
	n := 0
	for line := range strings.SplitSeq(text, "\n") {
		n++
		if err := emit(n, strings.TrimSuffix(line, "\r")); err != nil {
			return err
		}
	}
	return nil
}

// blobDiffLines visits the lines newID adds over oldID, numbered as in
// newID, from git's own plain patch of the two blobs. --text keeps git from
// calling them binary again.
func blobDiffLines(repoPath, oldID, newID string, emit lineFunc) error {
	args := []string{
		"diff", "--text", "-U0",
		"--no-ext-diff", "--no-textconv", "--no-color", oldID, newID, "--",
	}
	return streamGit("git diff --text", repoPath, args, func(r *bufio.Reader) error {
		return hunkLines(r, emit)
	})
}

// hunkLines visits the added lines of a one-file patch with their numbers.
// Lines before the first "@@" are headers; inside a hunk every line is
// content.
func hunkLines(r *bufio.Reader, emit lineFunc) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	inHunk, n := false, 0
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "@@ "):
			start, err := parseHunkNewStart(line)
			if err != nil {
				return err
			}
			inHunk, n = true, start
		case !inHunk:
		case strings.HasPrefix(line, "+"):
			if err := emit(n, line[1:]); err != nil {
				return err
			}
			n++
		case strings.HasPrefix(line, " "):
			n++
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("parse blob diff: %w", err)
	}
	return nil
}
