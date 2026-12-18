// Package secretscan detects secrets in files, lines, and the git index. It
// is the scanning engine behind the suspenders pre-commit hook and its scan
// and history commands, kept in kit so other components scan with the same
// rules.
//
// DefaultRules and DefaultFileRules are the built-in rule sets, and New
// builds a Scanner over a rule slice. A Finding keeps the unredacted match in
// RawMatch, so print Match or Context, or pass the text through Redact. A
// file the scanner skips (too large, unreadable) goes to OnSkip, or stderr
// when OnSkip is nil, and a line over the size cap fails the scan instead of
// passing it. Per-repo suppression comes
// from a .suspenders.yaml read by LoadIgnoreConfig and from the inline
// suspenders:ignore marker.
package secretscan

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/gobwas/glob"

	"github.com/mad01/thismoon/kit/repofind"
)

// ErrFindingsFound is returned when scan finds secrets and --fail-on-findings is set.
var ErrFindingsFound = errors.New("scanner: secrets detected")

// inlineIgnoreMarker suppresses all findings on a line that contains it,
// e.g. `password = "example-not-real" // suspenders:ignore`.
const inlineIgnoreMarker = "suspenders:ignore"

// maxLineBytes is the longest single line the scanner will process. Lines
// beyond this (e.g. enormous minified bundles) make the scan fail closed
// rather than being silently skipped.
const maxLineBytes = 8 << 20

// maxFileBytes is the largest tracked file ScanDir reads for content scanning.
// Larger files (build artifacts, vendored blobs) are skipped to bound work;
// file-name rules still apply to them.
const maxFileBytes = 1 << 20

// Allowance represents a known-safe exact value that should be permitted.
type Allowance struct {
	Match       string
	Description string
	Paths       []*glob.Pattern
}

// SkippedFile records a tracked or staged file that was not content-scanned,
// with the reason it was skipped (too large, unreadable, a submodule pointer).
// A skip is surfaced, never silent (tools/suspenders/docs/adr/0001).
type SkippedFile struct {
	Path   string
	Reason string
}

// Scanner holds the detection rules and optional per-repo ignore configuration.
type Scanner struct {
	Rules     []Rule
	FileRules []FileRule
	Allowlist []Allowance

	// IgnoreFile is the per-repo .suspenders.yaml to apply, "" for none.
	IgnoreFile string
	// IgnoreChecksOnly applies only the entries of IgnoreFile that add
	// checks (IgnoreConfig.ChecksOnly). The whole file must still parse and
	// compile. A caller sets it when it does not trust the file's author.
	IgnoreChecksOnly bool

	// OnSkip, when set, is called for each file ScanDir/ScanStaged skips
	// instead of content-scanning it. Set it once before scanning; if the
	// Scanner is shared across goroutines the callback must be safe for
	// concurrent use. When nil, skips are logged to stderr.
	OnSkip func(SkippedFile)

	ignoreOnce sync.Once
	ignoreCfg  *IgnoreConfig
	ignoreErr  error
}

// reportSkip surfaces a file the scanner did not read. It routes to OnSkip
// when set, otherwise to stderr in TermSafe form: the path, and the OS error
// in an unreadable file's reason, come from the repo.
func (s *Scanner) reportSkip(path, reason string) {
	sk := SkippedFile{Path: path, Reason: reason}
	if s.OnSkip != nil {
		s.OnSkip(sk)
		return
	}
	fmt.Fprintf(os.Stderr, "suspenders: skipped %s (%s)\n", TermSafe(path), TermSafe(reason))
}

// New returns a Scanner using the provided rules and the default file rules.
func New(rules []Rule) *Scanner {
	return &Scanner{Rules: rules, FileRules: DefaultFileRules}
}

// NewWatchRule compiles a user-defined watch pattern into a Rule.
func NewWatchRule(id, description, pattern, severity string) (Rule, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return Rule{}, fmt.Errorf("invalid watch pattern %q: %w", id, err)
	}
	if severity == "" {
		severity = "medium"
	}
	return Rule{
		ID:          id,
		Description: description,
		Pattern:     re,
		Severity:    severity,
	}, nil
}

// AddAllowance adds a known-safe value to the allowlist.
func (s *Scanner) AddAllowance(match, description string, paths []string) error {
	a, err := newAllowance(match, description, paths)
	if err != nil {
		return err
	}
	s.Allowlist = append(s.Allowlist, a)
	return nil
}

// newAllowance compiles an allowlist entry's path globs.
func newAllowance(match, description string, paths []string) (Allowance, error) {
	a := Allowance{Match: match, Description: description}
	for _, p := range paths {
		g, err := glob.Compile(p, '/')
		if err != nil {
			return Allowance{}, fmt.Errorf("invalid allowlist path glob %q: %w", p, err)
		}
		a.Paths = append(a.Paths, g)
	}
	return a, nil
}

func (s *Scanner) isAllowed(rawMatch, filePath string) bool {
	for _, a := range s.Allowlist {
		if a.Match != rawMatch {
			continue
		}
		if len(a.Paths) == 0 {
			return true
		}
		for _, g := range a.Paths {
			if g.Match(filePath) {
				return true
			}
		}
	}
	return false
}

// loadIgnoreOnce loads the per-repo ignore config exactly once and applies
// its watch rules and allowlist entries to the scanner, or only its watch
// rules under IgnoreChecksOnly.
func (s *Scanner) loadIgnoreOnce() (*IgnoreConfig, error) {
	s.ignoreOnce.Do(func() {
		if s.IgnoreFile == "" {
			return
		}
		ic, err := LoadIgnoreConfig(s.IgnoreFile)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err != nil {
			s.ignoreErr = err
			return
		}
		ic, err = s.applyIgnoreConfig(ic)
		if err != nil {
			s.ignoreErr = fmt.Errorf("%s: %w", s.IgnoreFile, err)
			return
		}
		s.ignoreCfg = ic
	})
	return s.ignoreCfg, s.ignoreErr
}

// applyIgnoreConfig checks that every entry of ic compiles, then adds the
// per-repo allowlist entries and watch rules to the scanner and returns the
// config the scan applies. Under IgnoreChecksOnly that is ic.ChecksOnly(),
// and only the watch rules are added (tools/suspenders/docs/adr/0003). An
// entry that does not compile is an error, never skipped, a dropped one
// included: a skipped watch rule weakens the scan, and a skipped allowance
// or ignore glob silently does nothing (tools/suspenders/docs/adr/0001).
func (s *Scanner) applyIgnoreConfig(ic *IgnoreConfig) (*IgnoreConfig, error) {
	var allowances []Allowance
	for i, a := range ic.Allowlist {
		allowance, err := newAllowance(a.Match, a.Description, a.Paths)
		if err != nil {
			return nil, fmt.Errorf("allowlist entry %d: %w", i+1, err)
		}
		allowances = append(allowances, allowance)
	}
	var rules []Rule
	for _, w := range ic.Watch {
		r, err := NewWatchRule(w.ID, w.Description, w.Pattern, w.Severity)
		if err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	for _, p := range ic.Paths {
		if _, err := glob.Compile(p, '/'); err != nil {
			return nil, fmt.Errorf("invalid ignore path glob %q: %w", p, err)
		}
	}
	s.Rules = append(s.Rules, rules...)
	if s.IgnoreChecksOnly {
		return ic.ChecksOnly(), nil
	}
	s.Allowlist = append(s.Allowlist, allowances...)
	return ic, nil
}

// ScanFile scans a single file for secrets. It skips binary files detected by
// the presence of a null byte in the first 512 bytes.
func (s *Scanner) ScanFile(path string) ([]Finding, error) {
	ic, err := s.loadIgnoreOnce()
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return s.scanContent(path, content, ic)
}

// ScanContent scans content as if it were the file at path, for content that
// has not reached disk yet, such as a note about to be written. path decides
// which rules apply and what the ignore config's path globs match against.
// It applies the same binary skip, line cap and suppression as ScanFile.
func (s *Scanner) ScanContent(path string, content []byte) ([]Finding, error) {
	ic, err := s.loadIgnoreOnce()
	if err != nil {
		return nil, err
	}
	return s.scanContent(path, content, ic)
}

func isBinary(content []byte) bool {
	header := content
	if len(header) > 512 {
		header = header[:512]
	}
	return bytes.IndexByte(header, 0) >= 0
}

// applicableRules filters the scanner's rules down to those that apply to
// the file at path, honoring per-rule ExcludeFiles basename globs.
func (s *Scanner) applicableRules(path string) []Rule {
	base := filepath.Base(path)
	rules := make([]Rule, 0, len(s.Rules))
	for _, rule := range s.Rules {
		excluded := false
		for _, pattern := range rule.ExcludeFiles {
			if ok, _ := filepath.Match(pattern, base); ok {
				excluded = true
				break
			}
		}
		if !excluded {
			rules = append(rules, rule)
		}
	}
	return rules
}

type span struct{ start, end int }

func overlaps(spans []span, m span) bool {
	for _, sp := range spans {
		if m.start < sp.end && sp.start < m.end {
			return true
		}
	}
	return false
}

// scanLine runs rules over a single line and returns its findings plus the
// matched spans. Context redaction is left to the caller. A line carrying
// the inline ignore marker yields no findings.
func (s *Scanner) scanLine(
	rules []Rule,
	path string,
	lineNum int,
	line string,
	ic *IgnoreConfig,
) ([]Finding, []span) {
	if strings.Contains(line, inlineIgnoreMarker) {
		return nil, nil
	}

	var findings []Finding
	var spans []span
	for _, rule := range rules {
		for _, m := range rule.Pattern.FindAllStringSubmatchIndex(line, -1) {
			matchSpan := span{m[0], m[1]}
			match := line[matchSpan.start:matchSpan.end]

			secret := match
			if len(m) >= 4 && m[2] >= 0 {
				secret = line[m[2]:m[3]]
			}
			if rule.SkipOverlapping && overlaps(spans, matchSpan) {
				continue
			}
			if rule.MinEntropy > 0 && shannonEntropy(secret) < rule.MinEntropy {
				continue
			}
			if rule.Filter != nil && !rule.Filter(match, secret) {
				continue
			}
			if s.isAllowed(match, path) {
				continue
			}

			finding := Finding{
				File:     path,
				Line:     lineNum,
				Column:   matchSpan.start + 1,
				Rule:     rule,
				RawMatch: match,
				Match:    Redact(match),
			}
			if ic != nil && ic.ShouldIgnore(finding) {
				continue
			}
			findings = append(findings, finding)
			spans = append(spans, matchSpan)
		}
	}
	return findings, spans
}

// redactContext masks every matched span in line so one finding's context
// never exposes another finding's raw secret. Redact is length-preserving,
// so overlapping spans are safe.
func redactContext(line string, spans []span) string {
	ctx := []byte(line)
	for _, sp := range spans {
		copy(ctx[sp.start:sp.end], Redact(line[sp.start:sp.end]))
	}
	return string(ctx)
}

// ScanLine scans a single line as if it were line lineNum of the file at
// path. Used for content that never touches the working tree, e.g. added
// diff lines and commit messages during a history scan.
func (s *Scanner) ScanLine(path string, lineNum int, line string) ([]Finding, error) {
	ic, err := s.loadIgnoreOnce()
	if err != nil {
		return nil, err
	}
	findings, spans := s.scanLine(s.applicableRules(path), path, lineNum, line, ic)
	if len(findings) == 0 {
		return nil, nil
	}
	ctx := redactContext(line, spans)
	for i := range findings {
		findings[i].Context = ctx
	}
	return findings, nil
}

// scanContent runs all applicable rules over content line by line.
// Binary content (null byte in the first 512 bytes) is skipped.
func (s *Scanner) scanContent(path string, content []byte, ic *IgnoreConfig) ([]Finding, error) {
	if isBinary(content) {
		return nil, nil
	}

	rules := s.applicableRules(path)

	var findings []Finding
	sc := bufio.NewScanner(bytes.NewReader(content))
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := sc.Text()

		lineFindings, spans := s.scanLine(rules, path, lineNum, line, ic)
		if len(lineFindings) == 0 {
			continue
		}
		ctx := redactContext(line, spans)
		for i := range lineFindings {
			lineFindings[i].Context = ctx
		}
		findings = append(findings, lineFindings...)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", path, err)
	}
	return findings, nil
}

// checkFileRules returns file-level findings for a staged or tracked file,
// based on its name alone. rel is the repo-relative path, abs the display path.
func (s *Scanner) checkFileRules(rel, abs string, ic *IgnoreConfig) []Finding {
	base := filepath.Base(rel)
	var findings []Finding
	for _, fr := range s.FileRules {
		if !fr.Matches(base) {
			continue
		}
		if s.isAllowed(rel, rel) || s.isAllowed(rel, abs) {
			continue
		}
		finding := Finding{
			File:     abs,
			Rule:     Rule{ID: fr.ID, Description: fr.Description, Severity: fr.Severity},
			RawMatch: rel,
			Match:    rel,
			Context:  "sensitive file type; flagged by name regardless of content",
		}
		if ic != nil && ic.ShouldIgnore(finding) {
			continue
		}
		findings = append(findings, finding)
	}
	return findings
}

// CheckFileName runs the file-name rules against a repo-relative path that
// may not exist in the working tree, e.g. a file added in a past commit.
func (s *Scanner) CheckFileName(rel string) ([]Finding, error) {
	ic, err := s.loadIgnoreOnce()
	if err != nil {
		return nil, err
	}
	return s.checkFileRules(rel, rel, ic), nil
}

// ScanDir scans the files under root. Inside a git working tree it scans the
// tracked files (`git ls-files`), so .gitignore is respected and untracked
// files are skipped, and a checked-out submodule is skipped as a submodule
// pointer; anywhere else it walks the filesystem, so plain directories can be
// scanned too.
func (s *Scanner) ScanDir(root string) ([]Finding, error) {
	ic, err := s.loadIgnoreOnce()
	if err != nil {
		return nil, err
	}

	files, err := scanPaths(root)
	if err != nil {
		return nil, err
	}

	var findings []Finding
	for _, f := range files {
		abs := filepath.Join(root, f.rel)
		findings = append(findings, s.checkFileRules(f.rel, abs, ic)...)

		info, err := os.Lstat(abs)
		if err != nil {
			s.reportSkip(abs, "unreadable: "+err.Error())
			continue
		}
		if !info.Mode().IsRegular() {
			s.reportSkip(abs, notRegularReason(f))
			continue
		}
		if info.Size() > maxFileBytes {
			s.reportSkip(abs, fmt.Sprintf("exceeds %d bytes", maxFileBytes))
			continue
		}
		content, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", abs, err)
		}
		ff, err := s.scanContent(abs, content, ic)
		if err != nil {
			return nil, err
		}
		findings = append(findings, ff...)
	}
	return findings, nil
}

// trackedFile is a file ScanDir visits: its root-relative path, and whether
// the git index holds it as a submodule pointer (a gitlink).
type trackedFile struct {
	rel     string
	gitlink bool
}

// notRegularReason is the skip reason for a file that is not a regular file.
// A gitlink's folder is a checked-out submodule, named as the staged scan
// names it (tools/suspenders/docs/adr/0001).
func notRegularReason(f trackedFile) string {
	if f.gitlink {
		return gitlinkSkipReason
	}
	return "not a regular file"
}

// scanPaths lists the root-relative files ScanDir visits: git-tracked files
// inside a working tree, every file under root otherwise. --stage gives each
// tracked file's index mode, which marks a gitlink.
func scanPaths(root string) ([]trackedFile, error) {
	if !repofind.InsideWorkTree(root) {
		return walkPaths(root)
	}
	out, err := repofind.GitCommand(root, "ls-files", "-z", "--stage").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %w", root, err)
	}
	return parseLsFilesStage(out)
}

// parseLsFilesStage parses `git ls-files -z --stage` output, one
// "<mode> <oid> <stage>\t<path>" record per index entry.
func parseLsFilesStage(out []byte) ([]trackedFile, error) {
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

// walkPaths lists every file under root, skipping the .git directories of any
// nested repositories.
func walkPaths(root string) ([]trackedFile, error) {
	var files []trackedFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, trackedFile{rel: rel})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	return files, nil
}

// ScanStaged scans the files currently staged in the git index at repoPath.
// Content is read from the index, not the working tree, so what gets scanned
// is exactly what would be committed. Three git processes do the reading
// whatever the number of files: one diff lists the staged blobs, one
// `cat-file --batch-check` sizes them and one `cat-file --batch` streams the
// ones under the size cap. Errors fail the scan rather than silently passing
// a file. A staged submodule pointer (gitlink) is not read; it goes to OnSkip.
func (s *Scanner) ScanStaged(repoPath string) ([]Finding, error) {
	ic, err := s.loadIgnoreOnce()
	if err != nil {
		return nil, err
	}

	entries, err := stagedEntries(repoPath)
	if err != nil {
		return nil, err
	}
	entries, linkFindings := s.skipGitlinks(repoPath, entries, ic)
	if len(entries) == 0 {
		return linkFindings, nil
	}
	// Bound work the same way ScanDir does, but read the size from the
	// index. A blob we cannot read fails closed (returns an error, per
	// tools/suspenders/docs/adr/0001); one that merely exceeds the cap is surfaced as a skip.
	if err := blobSizes(repoPath, entries); err != nil {
		return nil, err
	}
	var readable []stagedEntry
	for _, e := range entries {
		if e.size <= maxFileBytes {
			readable = append(readable, e)
		}
	}
	blobs, err := openBlobStream(repoPath, readable)
	if err != nil {
		return nil, err
	}
	findings, err := s.scanStagedEntries(repoPath, entries, blobs, ic)
	if closeErr := blobs.close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	return append(linkFindings, findings...), nil
}

// scanStagedEntries runs the file-name rules over every entry and the content
// rules over each one under the size cap, whose content blobs streams in
// entry order.
func (s *Scanner) scanStagedEntries(
	repoPath string,
	entries []stagedEntry,
	blobs *blobStream,
	ic *IgnoreConfig,
) ([]Finding, error) {
	var findings []Finding
	for _, e := range entries {
		abs := filepath.Join(repoPath, e.rel)
		findings = append(findings, s.checkFileRules(e.rel, abs, ic)...)
		if e.size > maxFileBytes {
			s.reportSkip(abs, fmt.Sprintf("staged blob exceeds %d bytes", maxFileBytes))
			continue
		}
		content, err := blobs.next(e)
		if err != nil {
			return nil, err
		}
		ff, err := s.scanContent(abs, content, ic)
		if err != nil {
			return nil, err
		}
		findings = append(findings, ff...)
	}
	return findings, nil
}
