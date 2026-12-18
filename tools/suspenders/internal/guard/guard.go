// Package guard blocks commits that reference internal repository names.
// It scans workspace directories to collect org/repo names, then checks
// staged diffs for case-insensitive matches.
package guard

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mad01/thismoon/kit/repofind"
	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
)

// Finding represents a blocked name found by a guard check. A staged-diff
// finding in an added line carries only Match, one in a file's path (staged
// or tracked) also names that File, and a working-tree finding in a line
// locates the line too.
type Finding struct {
	Match string
	File  string // repo-relative path; empty for a staged added-line finding
	Line  int    // 1-based; 0 for staged-diff findings
}

// SkippedFile records a tracked file CheckDir did not read, with the reason
// (too large, unreadable, a submodule pointer). A skip is surfaced, never
// silent (tools/suspenders/docs/adr/0001).
type SkippedFile struct {
	Path   string
	Reason string
}

// Guard checks staged diffs for internal repository name references.
type Guard struct {
	cfg config.GuardConfig

	// OnSkip, when set, is called for each file CheckDir skips instead of
	// scanning it. Set it once before checking. When nil, skips are logged to
	// stderr.
	OnSkip func(SkippedFile)
}

func New(cfg config.GuardConfig) *Guard {
	return &Guard{cfg: cfg}
}

// reportSkip surfaces a file the guard did not read. It routes to OnSkip when
// set, otherwise to stderr in TermSafe form: the path, and the OS error in an
// unreadable file's reason, come from the repo.
func (g *Guard) reportSkip(path, reason string) {
	sk := SkippedFile{Path: path, Reason: reason}
	if g.OnSkip != nil {
		g.OnSkip(sk)
		return
	}
	fmt.Fprintf(os.Stderr, "suspenders: skipped %s (%s)\n",
		secretscan.TermSafe(path), secretscan.TermSafe(reason))
}

// CollectNames discovers internal repo names from workspace directories and
// adds the blocked words, dropping any name the allowlist holds. Returns the
// names sorted and deduplicated without regard to case.
func (g *Guard) CollectNames() ([]string, error) {
	var expandedDirs []string
	for _, d := range g.cfg.WorkspaceDirs {
		expandedDirs = append(expandedDirs, config.ExpandPath(d))
	}

	repos, err := repofind.Find(expandedDirs, nil)
	if err != nil {
		return nil, fmt.Errorf("discover repos: %w", err)
	}

	// Matching is case-insensitive, so allowlist filtering and dedup must be
	// too: an allowlist entry "Monitoring" suppresses a discovered repo named
	// "monitoring", and one casing of a name is enough for the (?i) pattern.
	allowed := make(map[string]bool, len(g.cfg.Allowlist))
	for _, a := range g.cfg.Allowlist {
		allowed[strings.ToLower(a)] = true
	}

	seen := make(map[string]bool)
	var names []string
	add := func(name string) {
		key := strings.ToLower(name)
		if name == "" || allowed[key] || seen[key] {
			return
		}
		seen[key] = true
		names = append(names, name)
	}

	// A repo contributes its org and repo name as separate entries, never
	// the combined "org/repo" string: a nested checkout like
	// ~/workspace/foo/bar must block "foo" and "bar", and allowlisting one
	// segment must not require knowing every combination it appears in.
	for _, r := range repos {
		for seg := range strings.SplitSeq(r.Name, "/") {
			add(seg)
		}
		add(filepath.Base(r.Path))
	}

	for _, w := range g.cfg.BlockedWords {
		add(w)
	}

	sort.Strings(names)
	return names, nil
}

// Matcher matches blocked names in arbitrary content, case-insensitively.
// Allowed phrases are neutralized before the names are matched, so a
// sanctioned compound that contains a blocked name is never a hit.
type Matcher struct {
	pattern *regexp.Regexp
	allowed []*regexp.Regexp
}

// NewMatcher collects the blocked names and compiles them into a Matcher.
// Returns nil (and no error) when there are no names to match.
func (g *Guard) NewMatcher() (*Matcher, error) {
	names, err := g.CollectNames()
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}

	// Longest name first: Go regexp alternation is leftmost-first, so
	// overlapping entries (docs.example.net vs docs.example.net/runbook)
	// must try the more specific string first. Cleanup then replaces whole
	// references, not fragments.
	sort.SliceStable(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })

	escaped := make([]string, len(names))
	for i, n := range names {
		escaped[i] = namePattern(n)
	}
	pattern, err := regexp.Compile("(?i)(" + strings.Join(escaped, "|") + ")")
	if err != nil {
		return nil, fmt.Errorf("compile pattern: %w", err)
	}
	return &Matcher{pattern: pattern, allowed: allowPhrasePatterns(g.cfg.AllowPhrases)}, nil
}

// allowPhrasePatterns compiles each non-blank allowed phrase into a
// case-insensitive literal match. QuoteMeta output always compiles, so a
// failure here is a broken invariant rather than bad input.
func allowPhrasePatterns(phrases []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range phrases {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, regexp.MustCompile("(?i)"+regexp.QuoteMeta(p)))
	}
	return out
}

// namePattern converts a blocked name into its regex form. Entries are
// matched literally except `*`, which matches a run of non-whitespace
// characters, so `*.example.net` blocks every subdomain and the whole
// matched reference (scheme and all) becomes one cleanup replacement.
// Edges that are word characters get a \b guard so a short entry cannot
// match inside an ordinary word (a 3-letter host alias must not hit the
// middle of "higher"); wildcard and punctuation edges keep their reach.
func namePattern(name string) string {
	parts := strings.Split(name, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	pattern := strings.Join(parts, `\S*`)

	runes := []rune(name)
	if len(runes) > 0 && isWordChar(runes[0]) {
		pattern = `\b` + pattern
	}
	if len(runes) > 0 && isWordChar(runes[len(runes)-1]) {
		pattern += `\b`
	}
	return pattern
}

// isWordChar reports whether r counts as a word character for regexp \b
// (RE2 defines word boundaries over ASCII [0-9A-Za-z_]).
func isWordChar(r rune) bool {
	return r == '_' ||
		r >= '0' && r <= '9' ||
		r >= 'a' && r <= 'z' ||
		r >= 'A' && r <= 'Z'
}

// Find returns the blocked-name matches in line, in original case. Allowed
// phrases are blanked to a single space first, which keeps the word
// boundaries around them intact: `dotfiles-<name>` passes while a bare
// `<name>` elsewhere on the same line still matches. Every caller (staged
// diff, working tree, history scan and clean) goes through here, so the
// phrases are honored the same way everywhere.
func (m *Matcher) Find(line string) []string {
	for _, re := range m.allowed {
		line = re.ReplaceAllString(line, " ")
	}
	return m.pattern.FindAllString(line, -1)
}

// Check runs the full guard: collects names and checks the staged changes in
// repoPath, both the lines they add and the paths of the files they add,
// copy or rename. Returns any findings.
func (g *Guard) Check(repoPath string) ([]Finding, error) {
	matcher, err := g.NewMatcher()
	if err != nil {
		return nil, err
	}
	if matcher == nil {
		return nil, nil
	}

	changes, err := stagedChanges(repoPath, g.cfg.FilePatterns)
	if err != nil {
		return nil, err
	}
	added, err := g.stagedAddedLines(repoPath, changes)
	if err != nil {
		return nil, err
	}

	matched := make(map[string]bool)
	for _, line := range added {
		for _, m := range matcher.Find(line) {
			matched[strings.ToLower(m)] = true
		}
	}

	var findings []Finding
	for m := range matched {
		findings = append(findings, Finding{Match: m})
	}
	sort.Slice(findings, func(i, j int) bool {
		return findings[i].Match < findings[j].Match
	})
	return append(findings, pathFindings(matcher, changes)...), nil
}

// pathFindings returns the blocked names in the path of each file the staged
// changes add, copy or rename. A modified or type-changed file keeps the
// path it already had, so its path is not checked again.
func pathFindings(matcher *Matcher, changes []stagedChange) []Finding {
	var findings []Finding
	for _, c := range changes {
		if c.status == 'M' || c.status == 'T' {
			continue
		}
		findings = append(findings, findingsInPath(matcher, c.path)...)
	}
	return findings
}

// findingsInPath returns one finding per blocked name in path. A path finding
// names the File and leaves Line 0, which the commands print as a file path.
func findingsInPath(matcher *Matcher, path string) []Finding {
	var findings []Finding
	seen := make(map[string]bool)
	for _, m := range matcher.Find(path) {
		key := strings.ToLower(m)
		if !seen[key] {
			seen[key] = true
			findings = append(findings, Finding{Match: key, File: path})
		}
	}
	return findings
}

// maxLineBytes is the longest diff line Check reads, the scanner's and the
// history walker's cap. A longer line fails the check; the reader's default
// 64 KiB cap used to end it early and pass the rest of the diff unchecked.
const maxLineBytes = 8 << 20

// addedLines returns the text of every line a `git diff -U0` patch adds.
func addedLines(diff []byte) ([]string, error) {
	p, err := parsePatch(diff)
	if err != nil {
		return nil, err
	}
	return p.added, nil
}

// stagedPatch is what the guard reads from a `git diff -U0 --full-index`
// patch: the text of every added line, and the index blob id of each file
// the patch shows only as "Binary files ... differ".
type stagedPatch struct {
	added  []string
	binary map[string]bool
}

// parsePatch reads a `git diff -U0` patch. A file's header lines come before
// its first "@@", and inside a hunk every line is content, so an added line
// whose text starts with "++" (shown as "+++", like a header) is returned
// too.
func parsePatch(diff []byte) (stagedPatch, error) {
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	p := stagedPatch{binary: make(map[string]bool)}
	inHunk := false
	newID := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk, newID = false, ""
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
		case inHunk:
			if strings.HasPrefix(line, "+") {
				p.added = append(p.added, line[1:])
			}
		case strings.HasPrefix(line, "index "):
			newID = indexLineNewID(line)
		case strings.HasPrefix(line, "Binary files "):
			if newID == "" {
				return stagedPatch{}, fmt.Errorf("read staged diff: %q has no blob id", line)
			}
			// An all-zero id is the deleted side of a typechange, which adds
			// nothing.
			if strings.Trim(newID, "0") != "" {
				p.binary[newID] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return stagedPatch{}, fmt.Errorf(
			"read staged diff: %w (limit %d bytes per line)", err, maxLineBytes,
		)
	}
	return p, nil
}

// indexLineNewID returns the second blob id of an "index <old>..<new>
// [<mode>]" patch line.
func indexLineNewID(line string) string {
	ids, _, _ := strings.Cut(strings.TrimPrefix(line, "index "), " ")
	_, newID, _ := strings.Cut(ids, "..")
	return newID
}

// maxFileBytes mirrors the scanner's content cap: tracked files larger than
// this are skipped by CheckDir to bound work.
const maxFileBytes = 1 << 20

// CheckDir collects the blocked names and checks every tracked file in the
// working tree of repoPath, its path and its content, honoring the configured
// file patterns as git pathspecs. The content of a binary file or one larger
// than maxFileBytes is skipped, and so is a checked-out submodule; its path is
// still checked. A symlink's content is its link text.
func (g *Guard) CheckDir(repoPath string) ([]Finding, error) {
	matcher, err := g.NewMatcher()
	if err != nil {
		return nil, err
	}
	if matcher == nil {
		return nil, nil
	}

	files, err := g.trackedFiles(repoPath)
	if err != nil {
		return nil, err
	}

	var findings []Finding
	for _, f := range files {
		// The path is published with the repo like the content, so it is
		// checked even when the content is skipped below.
		findings = append(findings, findingsInPath(matcher, f.rel)...)
		found, err := g.contentFindings(matcher, repoPath, f)
		if err != nil {
			return nil, err
		}
		findings = append(findings, found...)
	}
	return findings, nil
}

// contentFindings returns the blocked names in the working-tree content of
// one tracked file. A file it skips goes to reportSkip and adds none.
func (g *Guard) contentFindings(
	matcher *Matcher,
	repoPath string,
	f trackedFile,
) ([]Finding, error) {
	abs := filepath.Join(repoPath, f.rel)
	// Lstat, so a symlink is never followed: git tracks its link text, not
	// what it points to (tools/suspenders/docs/adr/0001).
	info, err := os.Lstat(abs)
	if err != nil {
		g.reportSkip(abs, "unreadable: "+err.Error())
		return nil, nil
	}
	// A checked-out submodule is a folder, which the read below fails
	// on (tools/suspenders/docs/adr/0001).
	if f.gitlink && !info.Mode().IsRegular() {
		g.reportSkip(abs, "submodule pointer, not scanned")
		return nil, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(abs)
		if err != nil {
			return nil, fmt.Errorf("read link %s: %w", abs, err)
		}
		return lineFindings(matcher, f.rel, []byte(target)), nil
	}
	if info.Size() > maxFileBytes {
		g.reportSkip(abs, fmt.Sprintf("exceeds %d bytes", maxFileBytes))
		return nil, nil
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", abs, err)
	}
	if isBinary(content) {
		return nil, nil
	}
	return lineFindings(matcher, f.rel, content), nil
}

// gitlinkMode is the index mode of a submodule pointer (a gitlink).
const gitlinkMode = "160000"

// trackedFile is a file CheckDir checks: its repo-relative path, and whether
// the index holds it as a gitlink.
type trackedFile struct {
	rel     string
	gitlink bool
}

// trackedFiles lists the tracked files the configured file patterns match,
// from `git ls-files -z --stage`, whose "<mode> <oid> <stage>\t<path>"
// records give the index mode that marks a gitlink.
func (g *Guard) trackedFiles(repoPath string) ([]trackedFile, error) {
	args := append([]string{"ls-files", "-z", "--stage", "--"}, g.cfg.FilePatterns...)
	out, err := gitOutput(repoPath, args...)
	if err != nil {
		return nil, err
	}
	var files []trackedFile
	for rec := range strings.SplitSeq(string(out), "\000") {
		if rec == "" {
			continue
		}
		meta, rel, ok := strings.Cut(rec, "\t")
		if !ok || rel == "" {
			return nil, fmt.Errorf("parse git ls-files --stage: unexpected record %q", rec)
		}
		mode, _, _ := strings.Cut(meta, " ")
		files = append(files, trackedFile{rel: rel, gitlink: mode == gitlinkMode})
	}
	return files, nil
}

// lineFindings returns the blocked names in each line of a tracked file's
// content, located by file and line.
func lineFindings(matcher *Matcher, rel string, content []byte) []Finding {
	var findings []Finding
	lineNum := 0
	for line := range strings.SplitSeq(string(content), "\n") {
		lineNum++
		matches := matcher.Find(line)
		if len(matches) == 0 {
			continue
		}
		// Dedup per line by exact string; distinct casings stay
		// distinct (tools/suspenders/docs/adr/0002).
		seen := make(map[string]bool, len(matches))
		for _, m := range matches {
			if seen[m] {
				continue
			}
			seen[m] = true
			findings = append(findings, Finding{Match: m, File: rel, Line: lineNum})
		}
	}
	return findings
}

// isBinary reports whether content looks binary (null byte in the first 512
// bytes), matching the scanner's heuristic.
func isBinary(content []byte) bool {
	header := content
	if len(header) > 512 {
		header = header[:512]
	}
	return bytes.IndexByte(header, 0) >= 0
}

// StagedFiles returns the list of staged file paths in the given repo. -z
// keeps git from quoting a name with non-ASCII bytes, which would end its
// base name in a quote and hide it from a file pattern such as *.go. T lists
// a path whose type changed, such as a symlink replaced by a file.
func StagedFiles(repoPath string) ([]string, error) {
	out, err := gitOutput(repoPath, "diff", "--cached", "-z", "--name-only", "--diff-filter=ACMRT")
	if err != nil {
		return nil, err
	}
	var files []string
	for name := range strings.SplitSeq(string(out), "\000") {
		if name != "" {
			files = append(files, name)
		}
	}
	return files, nil
}

// maxGitReasonBytes bounds the part of git's stderr an error carries.
const maxGitReasonBytes = 200

// gitOutput runs git in dir through repofind.GitCommand, so the tree's own
// fsmonitor and hooks never run, and returns its stdout. A failure carries
// git's reason, such as a rejected pathspec, which the exit status alone
// does not name.
func gitOutput(dir string, args ...string) ([]byte, error) {
	out, err := repofind.GitCommand(dir, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w%s", args[0], err, gitReason(err))
	}
	return out, nil
}

// gitReason returns stderrReason of git's stderr in err, or "" when err
// carries none.
func gitReason(err error) string {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return ""
	}
	return stderrReason(exitErr.Stderr)
}

// stderrReason returns ": " and the first non-empty line of git's stderr,
// cut to maxGitReasonBytes, or "" when there is none. diff, ls-files and
// cat-file write file content to stdout only; their stderr holds git's
// messages and those of a configured diff driver, so one bounded line is
// kept.
func stderrReason(stderr []byte) string {
	for line := range strings.SplitSeq(string(stderr), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > maxGitReasonBytes {
			// The cut can split a UTF-8 sequence; drop the broken tail.
			line = strings.ToValidUTF8(line[:maxGitReasonBytes], "") + "..."
		}
		return ": " + line
	}
	return ""
}
