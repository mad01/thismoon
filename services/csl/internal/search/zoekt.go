package search

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"
	zoektsearch "github.com/sourcegraph/zoekt/search"

	"github.com/mad01/thismoon/kit/cslignore"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/symbols"
)

// IndexRepo indexes a single repo's working tree into the zoekt index directory.
// It walks the filesystem (not git objects) so uncommitted changes are included.
// hiddenDirs names the hidden directories the walk enters on top of the
// built-in ones (the config's index.allow_hidden_dirs; see WalkRepo).
// Symbol sections come from csl's own tree-sitter extractor rather than ctags,
// so the builder's ctags run stays disabled and never looks for a binary.
func IndexRepo(indexDir string, repo finder.Repo, hiddenDirs []string) error {
	_, err := IndexRepoFiles(indexDir, repo, hiddenDirs)
	return err
}

// IndexRepoFiles is IndexRepo that also returns the files the walk handed
// to the index, for a caller that checks afterwards whether one of them
// changed while the build read it.
func IndexRepoFiles(indexDir string, repo finder.Repo, hiddenDirs []string) ([]WalkFile, error) {
	opts := index.Options{
		IndexDir:     indexDir,
		SizeMax:      cslignore.SizeMax,
		DisableCTags: true,
		RepositoryDescription: zoekt.Repository{
			Name:   repo.Name,
			Source: repo.Path,
		},
	}
	opts.SetDefaults()

	builder, err := index.NewBuilder(opts)
	if err != nil {
		return nil, fmt.Errorf("create index builder for %s: %w", repo.Name, err)
	}

	var files []WalkFile
	walkErr := WalkRepo(repo.Path, int64(opts.SizeMax), hiddenDirs, func(f WalkFile) error {
		files = append(files, f)
		return addFile(builder, repo.Name, f.Rel, f.Abs)
	})

	if walkErr != nil {
		// zoekt asks for Finish on failure too, to remove the temporary
		// shards; it returns the same build error the walk already did.
		_ = builder.Finish()
		return nil, fmt.Errorf("walk %s: %w", repo.Path, walkErr)
	}

	if err := builder.Finish(); err != nil {
		return nil, fmt.Errorf("finish index for %s: %w", repo.Name, err)
	}
	return files, nil
}

// addFile reads one file and adds it to the builder with its symbol
// sections. A file that cannot be read is skipped; a file whose symbols
// cannot be extracted is logged and indexed without them, so one odd file
// never fails its repo.
func addFile(builder *index.Builder, repoName, relPath, path string) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	doc := index.Document{Name: relPath, Content: content}
	syms, err := symbols.Extract(relPath, content)
	if err != nil {
		log.Printf("csl: index %s: %s: %v (indexed without symbols)", repoName, relPath, err)
	}
	doc.Symbols, doc.SymbolsMetaData = symbolSections(syms)
	return builder.Add(doc)
}

// symbolSections converts extracted symbols into the paired slices zoekt's
// Document carries. Both are nil when there are no symbols: the builder
// requires the metadata slice to match the sections slice exactly or be nil.
func symbolSections(syms []symbols.Symbol) ([]index.DocumentSection, []*zoekt.Symbol) {
	if len(syms) == 0 {
		return nil, nil
	}
	sections := make([]index.DocumentSection, len(syms))
	meta := make([]*zoekt.Symbol, len(syms))
	for i, s := range syms {
		sections[i] = index.DocumentSection{Start: s.Start, End: s.End}
		meta[i] = &zoekt.Symbol{Kind: s.Kind, Parent: s.Parent, ParentKind: s.ParentKind}
	}
	return sections, meta
}

// IndexRepos indexes multiple repos, calling progress after each one completes.
// progress receives the current index (0-based) and total count; hiddenDirs
// is IndexRepo's.
func IndexRepos(
	indexDir string,
	repos []finder.Repo,
	hiddenDirs []string,
	progress func(i, total int, repo finder.Repo),
) error {
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		return fmt.Errorf("create index dir %s: %w", indexDir, err)
	}

	for i, repo := range repos {
		if err := IndexRepo(indexDir, repo, hiddenDirs); err != nil {
			return err
		}
		if progress != nil {
			progress(i, len(repos), repo)
		}
	}
	return nil
}

// Search queries the zoekt index and returns matches.
// Opens a new searcher per call. For reusing an existing searcher, use SearchWith.
func Search(
	ctx context.Context,
	indexDir string,
	opts SearchOptions,
	repoNames map[string]string,
) ([]Match, error) {
	searcher, err := zoektsearch.NewDirectorySearcher(indexDir)
	if err != nil {
		return nil, fmt.Errorf(
			"open index at %s: %w\n\nHint: run 'csl index' to build the search index",
			indexDir,
			err,
		)
	}
	defer searcher.Close()
	return SearchWith(ctx, searcher, opts, repoNames)
}

// SearchWith queries an existing searcher and returns matches.
// Use this with a long-lived searcher (e.g. from the daemon) to avoid per-call mmap overhead.
func SearchWith(
	ctx context.Context,
	searcher zoekt.Searcher,
	opts SearchOptions,
	repoNames map[string]string,
) ([]Match, error) {
	q, err := parseQuery(BuildQueryString(opts))
	if err != nil {
		return nil, parseFailure(err, opts.Pattern)
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}

	// Fix the match caps to a constant sized for RankUniverse files, regardless
	// of the requested page. zoekt's per-shard cap decides which matches (and so
	// which files) are collected and ranked, so a cap that grew with offset+limit
	// would make each page rank a different universe: consecutive pages would
	// then overlap or drop files at their boundaries. A constant cap means every
	// page ranks the same list and offset slicing is stable. The extra matches a
	// first page collects are cheap against the daemon's warm in-memory index.
	sOpts := zoekt.SearchOptions{
		NumContextLines:    opts.ContextLines,
		TotalMaxMatchCount: RankUniverse * 10,
		ShardMaxMatchCount: RankUniverse * 5,
	}

	result, err := searcher.Search(ctx, q, &sOpts)
	if err != nil {
		return nil, fmt.Errorf("search failed: %w", err)
	}

	return convertResults(result.Files, offset, limit, repoNames), nil
}

// Count queries the zoekt index and returns match counts.
// Opens a new searcher per call. For reusing an existing searcher, use CountWith.
func Count(ctx context.Context, indexDir string, opts CountOptions) ([]CountResult, int, error) {
	searcher, err := zoektsearch.NewDirectorySearcher(indexDir)
	if err != nil {
		return nil, 0, fmt.Errorf(
			"open index at %s: %w\n\nHint: run 'csl index' to build the search index",
			indexDir,
			err,
		)
	}
	defer searcher.Close()
	return CountWith(ctx, searcher, opts)
}

// CountWith queries an existing searcher and returns match counts.
// Use this with a long-lived searcher (e.g. from the daemon) to avoid per-call mmap overhead.
func CountWith(
	ctx context.Context,
	searcher zoekt.Searcher,
	opts CountOptions,
) ([]CountResult, int, error) {
	qStr := opts.ScopedPattern()
	if opts.RepoFilter != "" {
		qStr += " repo:" + opts.RepoFilter
	}
	if opts.Lang != "" {
		qStr += " lang:" + opts.Lang
	}

	q, err := parseQuery(qStr)
	if err != nil {
		return nil, 0, parseFailure(err, opts.Pattern)
	}

	result, err := searcher.Search(ctx, q, &zoekt.SearchOptions{})
	if err != nil {
		return nil, 0, fmt.Errorf("search failed: %w", err)
	}

	total := 0
	groups := make(map[string]int)
	for _, f := range result.Files {
		count := len(f.LineMatches) + len(f.ChunkMatches)
		if count == 0 {
			count = 1
		}
		total += count

		var key string
		switch opts.GroupBy {
		case "repo":
			key = f.Repository
		case "language":
			key = f.Language
		default:
			key = "all"
		}
		groups[key] += count
	}

	results := make([]CountResult, 0, len(groups))
	for group, count := range groups {
		results = append(results, CountResult{Group: group, Count: count})
	}
	return results, total, nil
}

// ValidateQuery parses a query through the same pipeline a search runs and
// returns the tree zoekt would search, or why the query cannot run.
func ValidateQuery(pattern string) QueryInfo {
	q, err := parseQuery(pattern)
	if err != nil {
		return invalidQuery(err)
	}
	return QueryInfo{
		Valid:  true,
		Parsed: q.String(),
	}
}

// invalidQuery describes a query parseQuery rejected: a refused sym: term
// with its fix, or zoekt's parse error with a hint when the message is a
// known one.
func invalidQuery(err error) QueryInfo {
	var shape *SymbolShapeError
	if errors.As(err, &shape) {
		return QueryInfo{Error: shape.problem(), Hint: shape.Fix}
	}
	hint := ""
	errStr := err.Error()
	if strings.Contains(errStr, "missing closing") || strings.Contains(errStr, "missing )") {
		hint = "Escape special regex characters with backslash, e.g. \"func \\(Walk\""
	} else if strings.Contains(errStr, "invalid") {
		hint = "Check your query syntax. Use 'csl search --help' for examples."
	}
	return QueryInfo{Error: errStr, Hint: hint}
}

// BuildQueryString combines SearchOptions into the zoekt query string a
// search actually runs, with the scope and the repo/file/lang/case filters
// folded in. Exported so zero-result hints can show the effective query as
// zoekt parsed it.
func BuildQueryString(opts SearchOptions) string {
	parts := []string{opts.ScopedPattern()}
	if opts.RepoFilter != "" {
		parts = append(parts, "repo:"+opts.RepoFilter)
	}
	if opts.FileFilter != "" {
		parts = append(parts, "file:"+opts.FileFilter)
	}
	if opts.Lang != "" {
		parts = append(parts, "lang:"+opts.Lang)
	}
	if opts.CaseSensitive {
		parts = append(parts, "case:yes")
	}
	return strings.Join(parts, " ")
}

// convertResults transforms zoekt FileMatches into our Match type.
func convertResults(
	files []zoekt.FileMatch,
	offset, limit int,
	repoNames map[string]string,
) []Match {
	var matches []Match
	fileCount := 0
	for i, f := range files {
		if i < offset {
			continue
		}
		if fileCount >= limit {
			break
		}
		fileCount++

		repoPath := repoNames[f.Repository]

		if len(f.LineMatches) > 0 {
			for _, lm := range f.LineMatches {
				col := 1
				if len(lm.LineFragments) > 0 {
					col = lm.LineFragments[0].LineOffset + 1
				}
				m := Match{
					Repo:     f.Repository,
					RepoPath: repoPath,
					File:     f.FileName,
					Line:     lm.LineNumber,
					Column:   col,
					Text:     strings.TrimSuffix(string(lm.Line), "\n"),
				}
				if len(lm.Before) > 0 {
					m.Before = string(lm.Before)
				}
				if len(lm.After) > 0 {
					m.After = string(lm.After)
				}
				m.Kind, m.Parent = fragmentSymbol(lm.LineFragments)
				matches = append(matches, m)
			}
		} else if len(f.ChunkMatches) > 0 {
			for _, cm := range f.ChunkMatches {
				for i, r := range cm.Ranges {
					m := Match{
						Repo:     f.Repository,
						RepoPath: repoPath,
						File:     f.FileName,
						Line:     int(r.Start.LineNumber),
						Column:   int(r.Start.Column),
						Text:     strings.TrimSuffix(string(cm.Content), "\n"),
					}
					if i < len(cm.SymbolInfo) && cm.SymbolInfo[i] != nil {
						m.Kind, m.Parent = cm.SymbolInfo[i].Kind, cm.SymbolInfo[i].Parent
					}
					matches = append(matches, m)
				}
			}
		} else {
			matches = append(matches, Match{
				Repo:     f.Repository,
				RepoPath: repoPath,
				File:     f.FileName,
				Line:     1,
				Column:   1,
			})
		}
	}
	return matches
}

// fragmentSymbol returns the kind and parent of the first fragment zoekt
// hydrated with symbol info, which it does only for sym: hits.
func fragmentSymbol(frags []zoekt.LineFragmentMatch) (kind, parent string) {
	for _, fr := range frags {
		if fr.SymbolInfo != nil {
			return fr.SymbolInfo.Kind, fr.SymbolInfo.Parent
		}
	}
	return "", ""
}

// ShardHealth describes the health of a single index shard file.
type ShardHealth struct {
	Path  string   `json:"path"`
	Size  int64    `json:"size"`
	Repos []string `json:"repos,omitempty"`
	OK    bool     `json:"ok"`
	Error string   `json:"error,omitempty"`
}

// ValidateShards checks all .zoekt shard files in the index directory.
// Returns health info for each shard and a list of corrupted shard paths.
func ValidateShards(indexDir string) ([]ShardHealth, []string, error) {
	entries, err := os.ReadDir(indexDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("read index dir: %w", err)
	}

	var results []ShardHealth
	var corrupted []string

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".zoekt") {
			continue
		}

		path := filepath.Join(indexDir, e.Name())
		info, _ := e.Info()
		size := int64(0)
		if info != nil {
			size = info.Size()
		}

		health := ShardHealth{Path: path, Size: size}

		f, err := os.Open(path)
		if err != nil {
			health.Error = fmt.Sprintf("cannot open: %v", err)
			results = append(results, health)
			corrupted = append(corrupted, path)
			continue
		}

		iFile, err := index.NewIndexFile(f)
		if err != nil {
			_ = f.Close()
			health.Error = fmt.Sprintf("cannot read index file: %v", err)
			results = append(results, health)
			corrupted = append(corrupted, path)
			continue
		}

		repos, _, err := index.ReadMetadata(iFile)
		iFile.Close()
		if err != nil {
			health.Error = fmt.Sprintf("corrupted metadata: %v", err)
			results = append(results, health)
			corrupted = append(corrupted, path)
			continue
		}

		health.OK = true
		for _, r := range repos {
			health.Repos = append(health.Repos, r.Name)
		}
		results = append(results, health)
	}

	return results, corrupted, nil
}

// RepairIndex removes corrupted shard files and clears their state entries.
// Returns the list of removed shard paths.
func RepairIndex(indexDir string, state *IndexState) ([]string, error) {
	_, corrupted, err := ValidateShards(indexDir)
	if err != nil {
		return nil, err
	}

	var removed []string
	for _, path := range corrupted {
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("remove corrupted shard %s: %w", path, err)
		}
		removed = append(removed, path)
	}

	// Clear state for repos whose shards were removed so they get re-indexed.
	if len(removed) > 0 && state != nil {
		shards, _, _ := ValidateShards(indexDir)
		// Build set of repos still indexed
		indexedRepos := make(map[string]bool)
		for _, s := range shards {
			if s.OK {
				for _, r := range s.Repos {
					indexedRepos[r] = true
				}
			}
		}
		// Remove state for repos no longer indexed
		state.mu.Lock()
		for path := range state.Repos {
			// Check if any shard still covers this repo
			found := false
			for _, s := range shards {
				if s.OK {
					for _, r := range s.Repos {
						if r == filepath.Base(path) {
							found = true
						}
					}
				}
			}
			if !found {
				delete(state.Repos, path)
			}
		}
		state.mu.Unlock()
	}

	return removed, nil
}
