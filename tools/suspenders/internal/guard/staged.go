package guard

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mad01/thismoon/kit/repofind"
)

// stagedFilter lists the staged changes the guard checks: added, copied,
// modified, renamed, and type-changed files, such as a symlink replaced by a
// file. Deleted files add nothing.
const stagedFilter = "--diff-filter=ACMRT"

// plainDiffArgs make git print its own plain patch, whatever the user's or
// repo's config says: an external diff or a textconv filter replaces the
// lines the guard reads, color.diff=always puts an escape code before each
// "+", and diff.submodule=diff adds lines from another repository.
var plainDiffArgs = []string{"--no-ext-diff", "--no-textconv", "--no-color", "--submodule=short"}

// sniffBytes is how much of a blob git reads to tell text from binary when
// no attribute decides: a NUL byte in this part makes the blob binary.
const sniffBytes = 8000

// stagedChange is one file of the staged raw diff: its status letter, its
// path in the index, and its blob ids in HEAD and in the index.
type stagedChange struct {
	status byte
	path   string
	oldID  string
	newID  string
}

// stagedChanges lists the staged files the guard checks. -z hands each path
// over as git stores it, never quoted.
func stagedChanges(repoPath string, patterns []string) ([]stagedChange, error) {
	args := []string{"diff", "--cached", "--raw", "-z", "--no-abbrev", stagedFilter, "--"}
	out, err := gitOutput(repoPath, append(args, patterns...)...)
	if err != nil {
		return nil, err
	}
	return parseRawChanges(out)
}

// parseRawChanges parses `git diff --raw -z --no-abbrev` output. Each record
// is ":<old mode> <new mode> <old id> <new id> <status>", then one path, or
// the source and the destination path of a copy or rename. A change keeps
// the destination.
func parseRawChanges(out []byte) ([]stagedChange, error) {
	fields := strings.Split(string(out), "\000")
	var changes []stagedChange
	for i := 0; i < len(fields); i++ {
		header := fields[i]
		if header == "" {
			continue
		}
		meta := strings.Fields(strings.TrimPrefix(header, ":"))
		if !strings.HasPrefix(header, ":") || len(meta) != 5 {
			return nil, fmt.Errorf("parse git diff --raw: unexpected record %q", header)
		}
		status := meta[4][0]
		if status == 'R' || status == 'C' {
			i++
		}
		i++
		if i >= len(fields) || fields[i] == "" {
			return nil, fmt.Errorf("parse git diff --raw: record %q has no path", header)
		}
		changes = append(changes, stagedChange{
			status: status, path: fields[i], oldID: meta[2], newID: meta[3],
		})
	}
	return changes, nil
}

// stagedAddedLines returns the lines the staged changes add, from git's own
// plain patch. --full-index gives the blob id of each file the patch shows
// only as binary, which binaryAddedLines then reads.
func (g *Guard) stagedAddedLines(repoPath string, changes []stagedChange) ([]string, error) {
	args := []string{"diff", "--cached", "-U0", "--full-index", stagedFilter}
	args = append(args, plainDiffArgs...)
	args = append(append(args, "--"), g.cfg.FilePatterns...)
	out, err := gitOutput(repoPath, args...)
	if err != nil {
		return nil, err
	}
	patch, err := parsePatch(out)
	if err != nil {
		return nil, err
	}
	binary, err := binaryChanges(changes, patch.binary)
	if err != nil {
		return nil, err
	}
	more, err := g.binaryAddedLines(repoPath, binary)
	if err != nil {
		return nil, err
	}
	return append(patch.added, more...), nil
}

// binaryChanges returns the changes whose index blob the patch shows only as
// binary. A binary blob the raw diff does not list would go unread, so it
// fails the check instead (tools/suspenders/docs/adr/0001).
func binaryChanges(changes []stagedChange, binary map[string]bool) ([]stagedChange, error) {
	var out []stagedChange
	listed := make(map[string]bool)
	for _, c := range changes {
		if binary[c.newID] {
			out = append(out, c)
			listed[c.newID] = true
		}
	}
	for id := range binary {
		if !listed[id] {
			return nil, fmt.Errorf("read staged diff: binary blob %s is not in the file list", id)
		}
	}
	return out, nil
}

// binaryAddedLines returns the lines added by the staged files the patch
// shows only as binary. An attribute such as -diff or binary, or
// diff.<driver>.binary, makes git say that of a text file, so the guard
// judges each blob by content, as git does with no attribute. A blob that is
// binary by content stays unchecked, as before.
func (g *Guard) binaryAddedLines(repoPath string, changes []stagedChange) ([]string, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	blobs, err := openBlobStream(repoPath, blobIDs(changes))
	if err != nil {
		return nil, err
	}
	var added []string
	for _, c := range changes {
		lines, err := g.textBlobAddedLines(repoPath, c, blobs)
		if err != nil {
			return nil, errors.Join(err, blobs.close())
		}
		added = append(added, lines...)
	}
	return added, blobs.close()
}

// textBlobAddedLines returns the lines c adds when its new blob is text by
// content, reading c's blobs from blobs in blobIDs order. Text over
// maxFileBytes is skipped and surfaced, the scanner's bound for a staged
// blob (tools/suspenders/docs/adr/0001).
func (g *Guard) textBlobAddedLines(
	repoPath string,
	c stagedChange,
	blobs *blobStream,
) ([]string, error) {
	textBase, err := readTextBase(c, blobs)
	if err != nil {
		return nil, err
	}
	// The content is needed only when there is no earlier text to diff.
	nb, err := blobs.next(c.newID, !textBase)
	if err != nil {
		return nil, err
	}
	if nb.binary {
		return nil, nil
	}
	if nb.size > maxFileBytes {
		reason := fmt.Sprintf("text git diffs as binary, exceeds %d bytes", maxFileBytes)
		g.reportSkip(filepath.Join(repoPath, c.path), reason)
		return nil, nil
	}
	if !textBase {
		// No earlier text to diff against, so every line is new.
		return strings.Split(string(nb.content), "\n"), nil
	}
	// "--" keeps a file named like a blob id from reading as a path.
	args := append([]string{"diff", "--text", "-U0"}, plainDiffArgs...)
	out, err := gitOutput(repoPath, append(args, c.oldID, c.newID, "--")...)
	if err != nil {
		return nil, err
	}
	return addedLines(out)
}

// readTextBase reads c's diff base from blobs, when c has one, and reports
// whether it is text.
func readTextBase(c stagedChange, blobs *blobStream) (bool, error) {
	id := diffBase(c)
	if id == "" {
		return false, nil
	}
	ob, err := blobs.next(id, false)
	if err != nil {
		return false, err
	}
	return !ob.binary, nil
}

// diffBase returns the blob c's added lines are diffed against, or "" when
// there is none: an added file has no earlier blob, and the earlier side of
// a typechange is a symlink or a gitlink, not text of the same file.
func diffBase(c stagedChange) string {
	if c.status == 'T' || strings.Trim(c.oldID, "0") == "" {
		return ""
	}
	return c.oldID
}

// blobIDs returns the blobs the changes need read, in the order
// textBlobAddedLines reads them: each change's diff base, if it has one,
// then its new blob. A blob two changes share is read twice, so no blob
// waits in memory for a later change.
func blobIDs(changes []stagedChange) []string {
	var ids []string
	for _, c := range changes {
		if base := diffBase(c); base != "" {
			ids = append(ids, base)
		}
		ids = append(ids, c.newID)
	}
	return ids
}

// blob is what the guard keeps of a blob: its size, whether it is binary by
// content, and its content only when the reader asked for it and it is text
// within maxFileBytes.
type blob struct {
	size    int64
	binary  bool
	content []byte
}

// blobStream reads blobs in request order out of one `git cat-file --batch`
// and holds at most one blob's content at a time, so memory does not grow
// with the number or the size of the binary files a commit stages. A blob
// over maxFileBytes is still read through, not sized first: its first
// sniffBytes decide whether its skip is surfaced.
type blobStream struct {
	cmd       *exec.Cmd
	out       *bufio.Reader
	stderr    bytes.Buffer
	head      [sniffBytes]byte
	remaining int
}

// openBlobStream starts the cat-file process for the blobs ids name.
func openBlobStream(repoPath string, ids []string) (*blobStream, error) {
	s := &blobStream{remaining: len(ids)}
	s.cmd = repofind.GitCommand(repoPath, "cat-file", "--batch")
	s.cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	s.cmd.Stderr = &s.stderr
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("git cat-file --batch: %w", err)
	}
	if err := s.cmd.Start(); err != nil {
		return nil, fmt.Errorf("git cat-file --batch: %w", err)
	}
	s.out = bufio.NewReaderSize(stdout, 64*1024)
	return s, nil
}

// next reads the next blob, which must be id's. It keeps the content only
// when keep is set and the blob is text within maxFileBytes.
func (s *blobStream) next(id string, keep bool) (blob, error) {
	b, err := s.readBlob(id, keep)
	if err != nil {
		return blob{}, s.fail(err)
	}
	s.remaining--
	return b, nil
}

// readBlob reads one record: "<id> blob <size>", the content, then a
// newline. A NUL byte in the first sniffBytes makes the blob binary, git's
// test with no attribute; the rest of a blob that is not kept is discarded
// as it streams.
func (s *blobStream) readBlob(id string, keep bool) (blob, error) {
	size, err := readBatchHeader(s.out, id)
	if err != nil {
		return blob{}, err
	}
	head := s.head[:min(size, sniffBytes)]
	if _, err := io.ReadFull(s.out, head); err != nil {
		return blob{}, fmt.Errorf("git cat-file --batch %s: %w", id, err)
	}
	b := blob{size: size, binary: bytes.IndexByte(head, 0) >= 0}
	if keep && !b.binary && size <= maxFileBytes {
		b.content = make([]byte, size)
		copy(b.content, head)
		_, err = io.ReadFull(s.out, b.content[len(head):])
	} else {
		_, err = io.CopyN(io.Discard, s.out, size-int64(len(head)))
	}
	if err != nil {
		return blob{}, fmt.Errorf("git cat-file --batch %s: %w", id, err)
	}
	if end, err := s.out.ReadByte(); err != nil || end != '\n' {
		return blob{}, fmt.Errorf("git cat-file --batch %s: record not terminated", id)
	}
	return b, nil
}

// readBatchHeader reads a "<id> blob <size>" record header and returns the
// size. An object git cannot find, or one that is not a blob, fails the
// check (tools/suspenders/docs/adr/0001).
func readBatchHeader(r *bufio.Reader, id string) (int64, error) {
	header, err := r.ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("git cat-file --batch %s: %w", id, err)
	}
	meta := strings.Fields(header)
	if len(meta) != 3 || meta[0] != id || meta[1] != "blob" {
		return 0, fmt.Errorf("git cat-file --batch %s: %q", id, strings.TrimSpace(header))
	}
	size, err := strconv.ParseInt(meta[2], 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("git cat-file --batch %s: size %q", id, meta[2])
	}
	return size, nil
}

// fail ends the process after a record could not be read and adds git's
// reason to err: cat-file stops on a broken repository or object with its
// message on stderr, and its output just ends. close then has nothing to
// end.
func (s *blobStream) fail(err error) error {
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
	s.cmd = nil
	return fmt.Errorf("%w%s", err, stderrReason(s.stderr.Bytes()))
}

// close ends the process. A stream stopped before every blob was read kills
// it, since the caller already has the error that stopped it; a stream read
// to the end reports how git exited.
func (s *blobStream) close() error {
	if s.cmd == nil {
		return nil
	}
	if s.remaining > 0 {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
		return nil
	}
	if err := s.cmd.Wait(); err != nil {
		return fmt.Errorf("git cat-file --batch: %w%s", err, stderrReason(s.stderr.Bytes()))
	}
	return nil
}
