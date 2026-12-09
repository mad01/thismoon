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
	"github.com/mad01/thismoon/tools/suspenders/internal/config"
)

// Finding represents a blocked name found by a guard check. Staged-diff
// findings carry only Match; working-tree findings also locate the hit.
type Finding struct {
	Match string
	File  string // repo-relative path; empty for staged-diff findings
	Line  int    // 1-based; 0 for staged-diff findings
}

// SkippedFile records a tracked file CheckDir did not read, with the reason
// (too large, unreadable). A skip is surfaced, never silent
// (tools/suspenders/docs/adr/0001).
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
// set, otherwise to stderr.
func (g *Guard) reportSkip(path, reason string) {
	sk := SkippedFile{Path: path, Reason: reason}
	if g.OnSkip != nil {
		g.OnSkip(sk)
		return
	}
	fmt.Fprintf(os.Stderr, "suspenders: skipped %s (%s)\n", path, reason)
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

// Check runs the full guard: collects names and scans the staged diff in
// repoPath. Returns any findings.
func (g *Guard) Check(repoPath string) ([]Finding, error) {
	matcher, err := g.NewMatcher()
	if err != nil {
		return nil, err
	}
	if matcher == nil {
		return nil, nil
	}

	// git's own patch, whatever the user's or repo's config says: an external
	// diff or a textconv filter replaces the lines the guard reads,
	// color.diff=always puts an escape code before each "+", and
	// diff.submodule=diff adds lines from another repository.
	diffArgs := []string{
		"diff", "--cached", "--diff-filter=ACMR", "-U0",
		"--no-ext-diff", "--no-textconv", "--no-color", "--submodule=short", "--",
	}
	diffArgs = append(diffArgs, g.cfg.FilePatterns...)

	out, err := gitOutput(repoPath, diffArgs...)
	if err != nil {
		return nil, err
	}
	added, err := addedLines(out)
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
	return findings, nil
}

// maxLineBytes is the longest diff line Check reads, the scanner's and the
// history walker's cap. A longer line fails the check; the reader's default
// 64 KiB cap used to end it early and pass the rest of the diff unchecked.
const maxLineBytes = 8 << 20

// addedLines returns the text of every line a `git diff -U0` patch adds. A
// file's header lines come before its first "@@", and inside a hunk every
// line is content, so an added line whose text starts with "++" (shown as
// "+++", like a header) is returned too.
func addedLines(diff []byte) ([]string, error) {
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	var added []string
	inHunk := false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			added = append(added, line[1:])
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read staged diff: %w (limit %d bytes per line)", err, maxLineBytes)
	}
	return added, nil
}

// maxFileBytes mirrors the scanner's content cap: tracked files larger than
// this are skipped by CheckDir to bound work.
const maxFileBytes = 1 << 20

// CheckDir collects the blocked names and scans every tracked file in the
// working tree of repoPath, honoring the configured file patterns as git
// pathspecs. Binary files and files larger than maxFileBytes are skipped.
func (g *Guard) CheckDir(repoPath string) ([]Finding, error) {
	matcher, err := g.NewMatcher()
	if err != nil {
		return nil, err
	}
	if matcher == nil {
		return nil, nil
	}

	lsArgs := []string{"ls-files", "-z", "--"}
	lsArgs = append(lsArgs, g.cfg.FilePatterns...)
	out, err := gitOutput(repoPath, lsArgs...)
	if err != nil {
		return nil, err
	}

	var findings []Finding
	for rel := range strings.SplitSeq(string(out), "\000") {
		if rel == "" {
			continue
		}
		abs := filepath.Join(repoPath, rel)
		info, err := os.Stat(abs)
		if err != nil {
			g.reportSkip(abs, "unreadable: "+err.Error())
			continue
		}
		if info.Size() > maxFileBytes {
			g.reportSkip(abs, fmt.Sprintf("exceeds %d bytes", maxFileBytes))
			continue
		}
		content, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", abs, err)
		}
		if isBinary(content) {
			continue
		}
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
	}
	return findings, nil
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
// base name in a quote and hide it from a file pattern such as *.go.
func StagedFiles(repoPath string) ([]string, error) {
	out, err := gitOutput(repoPath, "diff", "--cached", "-z", "--name-only", "--diff-filter=ACMR")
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

// gitOutput runs git in dir and returns its stdout. A failure carries git's
// reason, such as a rejected pathspec, which the exit status alone does not
// name.
func gitOutput(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w%s", args[0], err, gitReason(err))
	}
	return out, nil
}

// gitReason returns ": " and the first non-empty line of git's stderr in
// err, cut to maxGitReasonBytes, or "" when there is none. diff and ls-files
// write file content to stdout only; their stderr holds git's messages and
// those of a configured diff driver, so one bounded line is kept.
func gitReason(err error) string {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return ""
	}
	for line := range strings.SplitSeq(string(exitErr.Stderr), "\n") {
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
