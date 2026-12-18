// Package history walks and rewrites a repository's commit history. The
// walker attributes every added line to the commit that introduced it; the
// rewriter streams git fast-export through a string transform into git
// fast-import.
package history

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/mad01/thismoon/kit/repofind"
)

// maxLineBytes is the longest diff or message line the walker will process.
// Longer lines make the walk fail closed rather than being silently skipped.
const maxLineBytes = 8 << 20

// Commit identifies one commit on the walked ref. IsTag marks a synthetic
// Commit standing in for an annotated tag object (Hash is the tagged object,
// Subject the tag name); such records only ever reach OnMessage.
type Commit struct {
	Hash        string
	AuthorName  string
	AuthorEmail string
	Subject     string
	Message     string
	IsTag       bool
}

// Visitor receives walk events. Nil callbacks are skipped. A callback error
// aborts the walk.
type Visitor struct {
	// OnMessage is called once per commit with the full commit message.
	OnMessage func(c Commit, message string) error
	// OnAddedLine is called for every line added by a commit, with the
	// line's number in the post-image of the file. A text file git shows
	// only as binary is read and diffed by content.
	OnAddedLine func(c Commit, path string, lineNum int, line string) error
	// OnNewFile is called for every path a commit adds, renames to, copies
	// to, or changes the type of, so file-name rules can run on it.
	OnNewFile func(c Commit, path string) error
	// OnSkip is called for each file whose added lines the walk did not
	// read, with the reason. When nil, a skip goes to stderr.
	OnSkip func(c Commit, path, reason string) error
}

// ResolveRef picks the ref to walk. An explicit branch wins; otherwise the
// remote default branch (origin/HEAD), then origin/main, origin/master,
// local main, master, and finally HEAD.
func ResolveRef(repoPath, branch string) (string, error) {
	if branch != "" {
		if !refExists(repoPath, branch) {
			return "", fmt.Errorf("ref %q does not exist", branch)
		}
		return branch, nil
	}

	out, err := gitOutput(repoPath, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if err == nil {
		if ref := strings.TrimPrefix(strings.TrimSpace(out), "refs/remotes/"); ref != "" {
			return ref, nil
		}
	}
	for _, ref := range []string{"origin/main", "origin/master", "main", "master", "HEAD"} {
		if refExists(repoPath, ref) {
			return ref, nil
		}
	}
	return "", fmt.Errorf("no walkable ref found in %s", repoPath)
}

func refExists(repoPath, ref string) bool {
	return repofind.GitCommand(repoPath, "rev-parse", "--verify", "--quiet", ref+"^{commit}").
		Run() == nil
}

// gitOutput runs git in repoPath and returns its stdout. A failure carries
// git's reason, such as a pathspec it rejects, which the exit status alone
// does not name. git runs through repofind.GitCommand: the walked repo may be
// a clone or a copied tree whose .git/config its author wrote.
func gitOutput(repoPath string, args ...string) (string, error) {
	out, err := repofind.GitCommand(repoPath, args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

// Walk visits every commit reachable from ref, oldest first, so a line is
// attributed to the earliest commit that introduced it. Annotated tag
// messages, which git log never reaches, are scanned after the commits.
func Walk(repoPath, ref string, v Visitor) error {
	commits, err := loadCommits(repoPath, ref)
	if err != nil {
		return err
	}
	if v.OnMessage != nil {
		for _, c := range commits {
			if err := v.OnMessage(c, c.Message); err != nil {
				return err
			}
		}
		if err := walkTags(repoPath, v); err != nil {
			return err
		}
	}
	if v.OnAddedLine == nil && v.OnNewFile == nil {
		return nil
	}
	byHash := make(map[string]Commit, len(commits))
	for _, c := range commits {
		byHash[c.Hash] = c
	}
	return walkDiffs(repoPath, ref, byHash, v)
}

// loadCommits reads commit metadata and messages for every commit on ref,
// ordered oldest first. Records are NUL-separated; fields are separated by
// \x01, which cannot appear in git author fields.
func loadCommits(repoPath, ref string) ([]Commit, error) {
	out, err := gitOutput(
		repoPath, "log", ref, "--reverse", "-z",
		"--format=%H%x01%an%x01%ae%x01%s%x01%B",
	)
	if err != nil {
		return nil, err
	}

	var commits []Commit
	for record := range strings.SplitSeq(out, "\x00") {
		record = strings.TrimPrefix(record, "\n")
		if record == "" {
			continue
		}
		fields := strings.SplitN(record, "\x01", 5)
		if len(fields) != 5 {
			return nil, fmt.Errorf("malformed git log record: %q", record)
		}
		commits = append(commits, Commit{
			Hash:        fields[0],
			AuthorName:  fields[1],
			AuthorEmail: fields[2],
			Subject:     fields[3],
			Message:     fields[4],
		})
	}
	return commits, nil
}

// walkTags feeds every annotated tag's message through OnMessage, attributed
// to the tagged object. git log only visits commits, so a secret pasted into
// a tag message would otherwise be invisible to scan and never collected by
// clean. Lightweight tags carry no message of their own and are skipped.
func walkTags(repoPath string, v Visitor) error {
	out, err := gitOutput(
		repoPath, "for-each-ref", "refs/tags",
		"--format=%(objecttype) %(objectname) %(refname:short)",
	)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 || fields[0] != "tag" {
			continue
		}
		c, message, err := readAnnotatedTag(repoPath, fields[1], fields[2])
		if err != nil {
			return err
		}
		if err := v.OnMessage(c, message); err != nil {
			return err
		}
	}
	return nil
}

// readAnnotatedTag reads an annotated tag object and returns a Commit
// standing in for it plus the tag message. The Commit is attributed to the
// tagged object so findings group with that object's other findings.
func readAnnotatedTag(repoPath, obj, name string) (Commit, string, error) {
	out, err := gitOutput(repoPath, "cat-file", "tag", obj)
	if err != nil {
		return Commit{}, "", err
	}
	header, message, _ := strings.Cut(out, "\n\n")
	c := Commit{Hash: obj, Subject: "tag " + name, IsTag: true}
	for hline := range strings.SplitSeq(header, "\n") {
		switch {
		case strings.HasPrefix(hline, "object "):
			c.Hash = strings.TrimSpace(strings.TrimPrefix(hline, "object "))
		case strings.HasPrefix(hline, "tagger "):
			c.AuthorName, c.AuthorEmail = parseIdent(strings.TrimPrefix(hline, "tagger "))
		}
	}
	return c, message, nil
}

// parseIdent splits a git identity line "Name <email> ts tz" into name and
// email. Trailing timestamp fields are ignored.
func parseIdent(s string) (name, email string) {
	lb := strings.IndexByte(s, '<')
	rb := strings.IndexByte(s, '>')
	if lb < 0 || rb < lb {
		return strings.TrimSpace(s), ""
	}
	return strings.TrimSpace(s[:lb]), s[lb+1 : rb]
}

// walkDiffs streams one `git log -p` over the whole history and parses it,
// attributing added lines and new files to their commit. \x01 marks the
// commit sentinel line; diff content never starts with it. Files git shows
// only as binary are read from one cat-file process alongside.
func walkDiffs(repoPath, ref string, commits map[string]Commit, v Visitor) error {
	blobs := &blobReader{repoPath: repoPath}
	p := &diffParser{commits: commits, v: v, blobs: blobs}
	if err := streamGit("git log -p", repoPath, logPatchArgs(ref), p.parse); err != nil {
		blobs.kill()
		return err
	}
	return blobs.close()
}

// walkedChanges picks the file changes the walk reads, for the patch and for
// PathsMatching alike. first-parent diffs merge commits so
// conflict-resolution content (which exists in neither parent) is visible;
// without this, merge commits emit no diff at all. T catches symlink<->file
// typechanges, which git splits into synthetic delete+add pairs.
var walkedChanges = []string{"--diff-filter=ACMRT", "--diff-merges=first-parent"}

// logPatchArgs are the arguments of the walk's `git log -p`.
func logPatchArgs(ref string) []string {
	args := []string{"log", ref, "--reverse", "-p", "-U0", "--no-color"}
	args = append(args, walkedChanges...)
	return append(args,
		// git's own patch, whatever the user's or repo's config says: git log
		// runs textconv filters by default, diff.submodule=diff adds lines
		// from another repository, and the path parsing below expects the
		// a/ and b/ prefixes that diff.noprefix or diff.dstPrefix replace.
		"--no-textconv", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/",
		// Full blob ids, so a file shown only as binary can be read.
		"--full-index",
		"--format=%x01%H",
	)
}

// PathsMatching returns the paths of the files the walk of ref reads that git
// matches with pathspecs. The guard hands guard.file_patterns to git as
// pathspecs, so the history scan asks git too rather than match them itself.
// --full-history keeps every commit that changes a matching path, so a
// merged branch whose files the merge leaves out is never skipped.
func PathsMatching(repoPath, ref string, pathspecs []string) (map[string]bool, error) {
	args := []string{"log", ref, "--full-history", "--format=", "--name-only", "-z"}
	args = append(append(args, walkedChanges...), "--")
	out, err := gitOutput(repoPath, append(args, pathspecs...)...)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	for p := range strings.SplitSeq(out, "\x00") {
		if p = strings.TrimPrefix(p, "\n"); p != "" {
			paths[p] = true
		}
	}
	return paths, nil
}

// streamGit runs git with args in repoPath, through repofind.GitCommand like
// gitOutput, and hands its output to read as it comes. When read fails, git
// is stopped first: it may be blocked writing to a pipe nobody reads any
// more, and Wait would never return.
func streamGit(name, repoPath string, args []string, read func(*bufio.Reader) error) error {
	cmd := repofind.GitCommand(repoPath, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("%s pipe: %w", name, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := read(bufio.NewReaderSize(stdout, 64*1024)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// diffParser reads the walk's `git log -p` stream. It keeps the state of the
// commit and the file diff it is in, and nothing of earlier ones.
type diffParser struct {
	commits map[string]Commit
	v       Visitor
	blobs   *blobReader

	current    Commit
	haveCommit bool
	file       fileDiff
	inHunk     bool
	newLine    int
}

// fileDiff is what the parser has read of one file's diff headers.
type fileDiff struct {
	headerPath string // b-side path from "diff --git", for binary and empty files
	movedTo    string // target of a rename or copy
	path       string // from "+++"; binary and empty files have none
	oldID      string // blob ids from the "index" line
	newID      string
	pendingNew bool // "new file mode" seen, OnNewFile not called yet
}

func (p *diffParser) parse(r *bufio.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	for sc.Scan() {
		if err := p.line(sc.Text()); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("parse diff stream: %w", err)
	}
	return p.endFile()
}

func (p *diffParser) line(line string) error {
	switch {
	case strings.HasPrefix(line, "\x01"):
		return p.startCommit(line[1:])
	case !p.haveCommit:
		return nil
	case strings.HasPrefix(line, "diff --git "):
		return p.startFile(line)
	case strings.HasPrefix(line, "@@ "):
		// Hunk headers cannot be confused with content: added lines
		// inside a hunk always carry a "+" prefix first.
		start, err := parseHunkNewStart(line)
		p.newLine, p.inHunk = start, true
		return err
	case p.inHunk:
		// Inside a hunk, everything is content. Header-looking lines such
		// as "+++ i;" (an added "++ i;") must not be parsed as headers.
		return p.hunkLine(line)
	default:
		return p.headerLine(line)
	}
}

func (p *diffParser) startCommit(hash string) error {
	if err := p.endFile(); err != nil {
		return err
	}
	c, ok := p.commits[hash]
	if !ok {
		return fmt.Errorf("diff stream references unknown commit %q", hash)
	}
	p.current, p.haveCommit = c, true
	p.file, p.inHunk = fileDiff{}, false
	return nil
}

func (p *diffParser) startFile(line string) error {
	if err := p.endFile(); err != nil {
		return err
	}
	p.file, p.inHunk = fileDiff{headerPath: parseDiffGitNewPath(line)}, false
	return nil
}

// endFile emits a new-file event for a file whose "+++" line never arrived:
// binary and empty new files carry no such line, so the path comes from the
// "diff --git" header instead. Called when the file's diff ends (next diff,
// next commit, or stream end).
func (p *diffParser) endFile() error {
	if !p.file.pendingNew {
		return nil
	}
	p.file.pendingNew = false
	return p.newFile(p.file.headerPath)
}

func (p *diffParser) hunkLine(line string) error {
	switch {
	case strings.HasPrefix(line, "+"):
		n := p.newLine
		p.newLine++
		if p.v.OnAddedLine == nil || p.file.path == "" {
			return nil
		}
		return p.v.OnAddedLine(p.current, p.file.path, n, line[1:])
	case strings.HasPrefix(line, " "):
		p.newLine++
	}
	// Removed lines and "\ No newline at end of file" markers add nothing.
	return nil
}

func (p *diffParser) headerLine(line string) error {
	switch {
	case strings.HasPrefix(line, "new file mode "):
		p.file.pendingNew = true
	case strings.HasPrefix(line, "rename to "):
		return p.moved(strings.TrimPrefix(line, "rename to "))
	case strings.HasPrefix(line, "copy to "):
		return p.moved(strings.TrimPrefix(line, "copy to "))
	case strings.HasPrefix(line, "index "):
		p.file.oldID, p.file.newID = parseIndexLine(line)
	case strings.HasPrefix(line, "Binary files "):
		return p.binaryFile()
	case strings.HasPrefix(line, "+++ "):
		p.file.path = parseTargetPath(line)
		if p.file.pendingNew {
			p.file.pendingNew = false
			return p.newFile(p.file.path)
		}
	}
	return nil
}

func (p *diffParser) moved(raw string) error {
	p.file.movedTo = parseDiffPath(raw)
	return p.newFile(p.file.movedTo)
}

func (p *diffParser) newFile(path string) error {
	if p.v.OnNewFile == nil || path == "" {
		return nil
	}
	return p.v.OnNewFile(p.current, path)
}

// binaryFile visits the lines a file diff adds when git showed it only as
// "Binary files ... differ" (tools/suspenders/docs/adr/0001).
func (p *diffParser) binaryFile() error {
	if p.v.OnAddedLine == nil {
		return nil
	}
	if p.file.newID == "" {
		return fmt.Errorf("commit %s: binary file diff has no blob id", p.current.Hash)
	}
	if !hasBlob(p.file.newID) {
		// The deleted side of a typechange adds nothing.
		return nil
	}
	path := p.file.movedTo
	if path == "" {
		path = p.file.headerPath
	}
	if path == "" {
		return fmt.Errorf("commit %s: binary file diff has no path", p.current.Hash)
	}
	emit := func(n int, line string) error { return p.v.OnAddedLine(p.current, path, n, line) }
	skip := func(reason string) error { return p.skip(path, reason) }
	return p.blobs.textBlobLines(p.file.oldID, p.file.newID, emit, skip)
}

// skip surfaces a file the walk did not read: to OnSkip when set, otherwise
// to stderr, so it is never silent (tools/suspenders/docs/adr/0001).
func (p *diffParser) skip(path, reason string) error {
	if p.v.OnSkip != nil {
		return p.v.OnSkip(p.current, path, reason)
	}
	fmt.Fprintf(
		os.Stderr,
		"suspenders: skipped %s in commit %s (%s)\n",
		path,
		p.current.Hash,
		reason,
	)
	return nil
}

// parseIndexLine returns the blob ids of an "index <old>..<new> [<mode>]"
// patch line.
func parseIndexLine(line string) (oldID, newID string) {
	ids, _, _ := strings.Cut(strings.TrimPrefix(line, "index "), " ")
	oldID, newID, _ = strings.Cut(ids, "..")
	return oldID, newID
}

// parseDiffGitNewPath recovers the added file's path from a
// "diff --git a/PATH b/PATH" header. For a newly added file the two paths are
// identical, so the b-side is the second half of the remainder; this is the
// only path source for binary and empty new files, whose diffs carry no
// "+++" line. C-quoted paths are unquoted.
func parseDiffGitNewPath(line string) string {
	rest := strings.TrimPrefix(line, "diff --git ")
	if strings.HasPrefix(rest, "\"") {
		if idx := strings.LastIndex(rest, " \""); idx >= 0 {
			if unquoted, err := strconv.Unquote(rest[idx+1:]); err == nil {
				return strings.TrimPrefix(unquoted, "b/")
			}
		}
		return ""
	}
	// Unquoted symmetric form "a/PATH b/PATH": len = 5 + 2*len(PATH).
	if len(rest) >= 5 && (len(rest)-5)%2 == 0 {
		return strings.TrimPrefix(rest[3+(len(rest)-5)/2:], "b/")
	}
	return ""
}

// parseTargetPath extracts the post-image path from a "+++ b/<path>" line.
// Returns "" for /dev/null (pure deletions).
func parseTargetPath(line string) string {
	raw := strings.TrimSuffix(strings.TrimPrefix(line, "+++ "), "\t")
	if raw == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(parseDiffPath(raw), "b/")
}

// parseDiffPath undoes git's C-style quoting of unusual path names.
func parseDiffPath(raw string) string {
	raw = strings.TrimSuffix(raw, "\t")
	if strings.HasPrefix(raw, "\"") {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			return unquoted
		}
	}
	return raw
}

// parseHunkNewStart extracts the post-image start line from a hunk header
// "@@ -a,b +c,d @@". With d == 0 git reports the line before the hunk; that
// is harmless because such hunks contain no added lines.
func parseHunkNewStart(line string) (int, error) {
	_, rest, found := strings.Cut(line, " +")
	if !found {
		return 0, fmt.Errorf("malformed hunk header: %q", line)
	}
	if end := strings.IndexAny(rest, ", "); end >= 0 {
		rest = rest[:end]
	}
	start, err := strconv.Atoi(rest)
	if err != nil {
		return 0, fmt.Errorf("malformed hunk header %q: %w", line, err)
	}
	return start, nil
}
