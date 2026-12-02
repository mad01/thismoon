package semantic

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mad01/thismoon/services/csl/internal/docscope"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/repopath"
)

const (
	// DefaultDocsLimit is how many files a docs search returns when the
	// caller sets no limit.
	DefaultDocsLimit = 10
	// docsSectionsPerFile caps the sections shown under one file, best first.
	docsSectionsPerFile = 3
	// docsSnippetRunes caps a section's snippet.
	docsSnippetRunes = 240
)

// DocsQuery is one docs index search.
type DocsQuery struct {
	Dir   string
	Model string
	// ModelSHA256 is the pin a store must have been built under to be
	// searched; "" when none is set.
	ModelSHA256 string
	Embedder    Embedder
	Sources     []config.DocsSource
	Query       string
	// Limit is the number of files to return; zero or less means
	// DefaultDocsLimit.
	Limit int
	// Repo is a case-insensitive regex matched against the org/repo name;
	// empty means every source.
	Repo string
	// Path is a repo-relative folder or file: a folder matches the files
	// under it, a file matches itself. Empty means every file.
	Path string
	// Refresh, when set, brings the stores the search reads up to date with
	// their checkouts before it ranks them (see DocsRefresh). Nil searches
	// the stores as they are.
	Refresh *DocsRefresh
}

// DocsResult is what a docs search found.
type DocsResult struct {
	// Files are the matching files, best first.
	Files []DocsFile
	// Built counts the configured sources whose store is in step with the
	// configured model, before the repo filter; zero means nothing to search.
	Built int
	// Missing names the configured sources with no store yet.
	Missing []string
	// Stale names the sources whose stores were built with another model,
	// width, pin or chunker. They stay out of search until the next build,
	// since their vectors do not compare with the query's, or, under a pin,
	// come from a file nobody checked.
	Stale []string
	// Changed counts the files in the search's scope that changed since the
	// build and that the store on disk still lacks after the search: over
	// the refresh cap, the backend not ready, refused by the model, or
	// embedded for this answer only while another writer held the lock.
	// Zero without a Refresh.
	Changed int
}

// DocsFile is one file and its best matching sections.
type DocsFile struct {
	Repo     string
	Path     string
	Score    float32 // the best section's score
	Sections []DocsSection
}

// DocsSection is one matching section of a file.
type DocsSection struct {
	// Heading is the trail of headings that hold the section, outermost
	// first, joined by " > ". Empty for text before the first heading.
	Heading   string
	StartLine int
	EndLine   int
	Score     float32
	// Snippet is the start of the section's prose on one line.
	Snippet string
}

// SearchDocs embeds the query and ranks the chunks of every configured
// source whose store matches the configured model, then collapses the hits
// per file: files rank by their best section, and each keeps its best few
// sections with a heading trail and a snippet read from the checkout. With
// q.Refresh set it first brings those stores up to date, after the query
// embed, so a backend that cannot embed the query costs no refresh attempt.
func SearchDocs(ctx context.Context, q DocsQuery) (DocsResult, error) {
	repoRe, err := regexp.Compile("(?i)" + q.Repo)
	if err != nil {
		return DocsResult{}, fmt.Errorf("repo %q is not a valid regex: %w", q.Repo, err)
	}
	stores, res := openDocsStores(q, repoRe)
	if len(stores) == 0 {
		return res, nil
	}
	vec, err := q.Embedder.EmbedQuery(ctx, q.Query)
	if err != nil {
		return res, fmt.Errorf("embed query: %w", err)
	}
	if err := checkVector(vec); err != nil {
		return res, fmt.Errorf("embed query: %w", err)
	}

	scope := docsQueryPath(q.Path)
	if q.Refresh != nil {
		res.Changed = q.Refresh.run(ctx, q, scope, stores)
	}
	var hits []Hit
	for _, o := range stores {
		for _, h := range o.store.Search(vec, 0, Filter{}) {
			if docscope.UnderPath(filepath.ToSlash(h.Path), scope) {
				hits = append(hits, h)
			}
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultDocsLimit
	}
	res.Files = groupDocsHits(hits, limit, docsSectionsPerFile)
	return res, nil
}

// docsQueryPath cleans a search's path filter the way config load cleans a
// source's paths, so "docs/adr/", "./docs/adr" and "docs/adr" name one
// folder. Empty means the whole repo.
func docsQueryPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "."
	}
	return path.Clean(filepath.ToSlash(p))
}

// openedStore is a store a docs search reads, with its source and file.
type openedStore struct {
	src   config.DocsSource
	path  string
	store *Store
	// info is the store file's info when store was read from it, so a
	// refresh can tell whether a save replaced the file since.
	info os.FileInfo
}

// openDocsStores loads the store of each configured source whose repo
// matches repoRe and that was built with q's model, width and pin. The
// result carries the sources it searched, and those it left out and why.
func openDocsStores(q DocsQuery, repoRe *regexp.Regexp) ([]openedStore, DocsResult) {
	var res DocsResult
	var stores []openedStore
	for _, src := range q.Sources {
		storePath := docsStorePath(q.Dir, src.Repo)
		if _, err := os.Stat(storePath); err != nil {
			res.Missing = append(res.Missing, src.Repo)
			continue
		}
		store, info, err := loadStoreFile(storePath)
		if err != nil {
			res.Missing = append(res.Missing, src.Repo)
			continue
		}
		if !store.builtWith(q.Model, q.Embedder.Dim(), q.ModelSHA256) {
			res.Stale = append(res.Stale, src.Repo)
			continue
		}
		res.Built++
		if repoRe.MatchString(store.RepoName()) {
			stores = append(stores, openedStore{src: src, path: storePath, store: store, info: info})
		}
	}
	return stores, res
}

// groupDocsHits collapses hits into at most limit files, best first, each
// with at most perFile sections. Ties break by repo, path and line, so the
// order is stable.
func groupDocsHits(hits []Hit, limit, perFile int) []DocsFile {
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.StartLine < b.StartLine
	})
	type fileKey struct{ repo, path string }
	index := make(map[fileKey]int)
	var files []DocsFile
	var roots []string
	for _, h := range hits {
		key := fileKey{h.Repo, h.Path}
		i, ok := index[key]
		if !ok {
			if len(files) == limit {
				continue
			}
			i = len(files)
			index[key] = i
			files = append(files, DocsFile{Repo: h.Repo, Path: h.Path, Score: h.Score})
			roots = append(roots, h.RepoPath)
		}
		if len(files[i].Sections) < perFile {
			files[i].Sections = append(files[i].Sections, DocsSection{
				StartLine: h.StartLine,
				EndLine:   h.EndLine,
				Score:     h.Score,
			})
		}
	}
	for i := range files {
		describeSections(roots[i], &files[i])
	}
	return files
}

// describeSections reads the file behind f once and fills each section's
// heading trail and snippet. Best-effort: a file that cannot be read (moved
// since the last build, say) keeps its line ranges and scores only.
func describeSections(repoRoot string, f *DocsFile) {
	abs, err := repopath.Resolve(repoRoot, "path", f.Path)
	if err != nil {
		return
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return
	}
	lines := strings.Split(string(content), "\n")
	for i := range f.Sections {
		s := &f.Sections[i]
		s.Heading = headingTrail(lines, s.StartLine)
		s.Snippet = sectionSnippet(lines, s.StartLine, s.EndLine)
	}
}

// headingTrail returns the ATX headings that hold line (1-based) of a
// markdown file, outermost first, joined by " > ". The heading on line
// itself counts, since a section chunk starts on its heading. Lines in YAML
// front matter or a fenced code block are never headings.
func headingTrail(lines []string, line int) string {
	var trail [6]string
	start := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				start = i + 1
				break
			}
		}
	}
	fence := ""
	for i := start; i < line && i < len(lines); i++ {
		text := strings.TrimSpace(lines[i])
		if fence != "" {
			if strings.HasPrefix(text, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~") {
			fence = text[:3]
			continue
		}
		level, title := atxHeading(text)
		if level == 0 {
			continue
		}
		trail[level-1] = title
		for j := level; j < len(trail); j++ {
			trail[j] = ""
		}
	}
	var parts []string
	for _, t := range trail {
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " > ")
}

// atxHeading parses a trimmed line as an ATX heading ("## Title"), returning
// its level (1-6) and title, or 0 when the line is no heading. A closing run
// of #s is dropped only when a space sets it off, so "# C#" keeps its #.
func atxHeading(line string) (int, string) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 {
		return 0, ""
	}
	rest := line[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0, ""
	}
	title := strings.TrimSpace(rest)
	if trimmed := strings.TrimRight(title, "#"); trimmed == "" {
		title = ""
	} else if strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t") {
		title = strings.TrimSpace(trimmed)
	}
	return level, title
}

// sectionSnippet returns the prose of lines start..end (1-based, inclusive)
// on one line, headings and blank lines dropped, cut to docsSnippetRunes.
func sectionSnippet(lines []string, start, end int) string {
	var b strings.Builder
	for i := max(start, 1); i <= end && i <= len(lines); i++ {
		text := strings.TrimSpace(lines[i-1])
		if text == "" {
			continue
		}
		if level, _ := atxHeading(text); level > 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(text)
		if b.Len() > docsSnippetRunes*4 {
			break
		}
	}
	snippet := b.String()
	if cut := truncateRunes(snippet, docsSnippetRunes); cut != snippet {
		return cut + "..."
	}
	return snippet
}
