package semantic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mad01/thismoon/services/csl"
	"github.com/mad01/thismoon/services/csl/internal/grammar"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// docsIndexDirName is the docs index's directory inside csl's state
// directory, beside semantic-index: one store per configured source.
const docsIndexDirName = "docs-index"

const (
	// DefaultDocsModel is the docs index's embedding model when
	// semantic.docs.embed_model is unset. It is set apart from the code
	// model because a measured test ranked prose better with it.
	DefaultDocsModel = "qwen3-embedding:0.6b"
	// DefaultDocsDim is DefaultDocsModel's embedding width.
	DefaultDocsDim = 1024
)

// DefaultDocsIndexDir returns the docs index directory under csl's state
// directory.
func DefaultDocsIndexDir() (string, error) {
	return csl.StatePath(docsIndexDirName)
}

// docsStorePath returns the store file of the source config names name.
// Config matches a source's repo case-insensitively, so the file name is
// lowercased to give one file per source whatever the case it was written in.
func docsStorePath(dir, name string) string {
	return StorePathForRepo(dir, finder.Repo{Name: strings.ToLower(name)})
}

// DocsSource is a configured source resolved to its main checkout.
type DocsSource struct {
	// Name is the repo as config lists it; it keys the store file.
	Name string
	// Repo is the main checkout the source resolved to.
	Repo finder.Repo
	// Paths are the clean repo-relative folders or files the source covers;
	// "." is the whole repo. Config load refuses a source without one.
	Paths []string
}

// DocsSkip is a configured source a run could not build, with the reason.
type DocsSkip struct {
	Name   string
	Reason string
}

// ResolveDocsSources matches each configured source to exactly one main
// checkout among repos, by org/repo name, case-insensitively. A linked
// worktree never matches: its .git is a file, and the docs index holds main
// checkouts only. A source with no match, or with more than one, comes back
// in the second return with the reason, so one missing checkout never stops
// the others.
func ResolveDocsSources(
	sources []config.DocsSource,
	repos []finder.Repo,
) ([]DocsSource, []DocsSkip) {
	var resolved []DocsSource
	var skipped []DocsSkip
	for _, src := range sources {
		var matches []finder.Repo
		for _, r := range repos {
			if strings.EqualFold(r.Name, src.Repo) && isMainCheckout(r.Path) {
				matches = append(matches, r)
			}
		}
		switch len(matches) {
		case 0:
			skipped = append(skipped, DocsSkip{
				Name:   src.Repo,
				Reason: "no main checkout under the configured dirs ('csl repo --list' names what csl sees)",
			})
		case 1:
			resolved = append(
				resolved,
				DocsSource{Name: src.Repo, Repo: matches[0], Paths: src.Paths},
			)
		default:
			paths := make([]string, len(matches))
			for i, m := range matches {
				paths[i] = m.Path
			}
			skipped = append(skipped, DocsSkip{
				Name:   src.Repo,
				Reason: "more than one checkout: " + strings.Join(paths, ", "),
			})
		}
	}
	return resolved, skipped
}

// isMainCheckout reports whether dir holds a repo's own .git directory. A
// linked worktree carries a .git file pointing back at its main checkout.
func isMainCheckout(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && info.IsDir()
}

// underDocsPath reports whether the slash-separated repo-relative path rel
// is the clean path p or lies inside it: a folder holds itself and what is
// under it, a file matches itself only, and "." holds the whole repo. It is
// the one rule for a source's paths at build time and for the path filter
// at search time.
func underDocsPath(rel, p string) bool {
	return p == "." || rel == p || strings.HasPrefix(rel, p+"/")
}

// inDocsScope reports whether the repo-relative path rel is markdown inside
// one of paths.
func inDocsScope(rel string, paths []string) bool {
	if grammar.LangForPath(rel) != "markdown" {
		return false
	}
	slashed := filepath.ToSlash(rel)
	return slices.ContainsFunc(paths, func(p string) bool { return underDocsPath(slashed, p) })
}

// emptyDocsPaths returns the paths that hold none of files.
func emptyDocsPaths(paths, files []string) []string {
	var empty []string
	for _, p := range paths {
		if !slices.ContainsFunc(files, func(rel string) bool {
			return underDocsPath(filepath.ToSlash(rel), p)
		}) {
			empty = append(empty, p)
		}
	}
	return empty
}

// docsListing is what docsFiles found in one source.
type docsListing struct {
	// files is the markdown to embed.
	files []string
	// excluded is the markdown in scope left out, one "path: reason" each.
	excluded []string
	// emptyPaths are the configured paths that hold no file to embed.
	emptyPaths []string
}

// linkedReason is why docsFiles leaves out a file reached through a symlink.
const linkedReason = "reached through a symlink, which the docs index never follows"

// docsFiles lists the tracked markdown files inside src's paths, after the
// same name, size and .cslignore rules the code index applies. A file reached
// through a symlink is left out, since its real location can be outside the
// repo: a tracked symlink, or a file under a folder a symlink stands in for.
func docsFiles(src DocsSource) (docsListing, error) {
	files, links, err := trackedFiles(src.Repo.Path)
	if err != nil {
		return docsListing{}, fmt.Errorf("list files in %s: %w", src.Repo.Path, err)
	}
	realRoot, err := filepath.EvalSymlinks(src.Repo.Path)
	if err != nil {
		return docsListing{}, fmt.Errorf("resolve %s: %w", src.Repo.Path, err)
	}
	var out docsListing
	for _, rel := range files {
		if !inDocsScope(rel, src.Paths) {
			continue
		}
		if !linkFree(realRoot, src.Repo.Path, rel) {
			out.excluded = append(out.excluded, rel+": "+linkedReason)
			continue
		}
		out.files = append(out.files, rel)
	}
	for _, rel := range links {
		if inDocsScope(rel, src.Paths) {
			out.excluded = append(out.excluded, rel+": "+linkedReason)
		}
	}
	out.emptyPaths = emptyDocsPaths(src.Paths, out.files)
	return out, nil
}

// linkFree reports whether root/rel is reached through no symlink: its real
// path is realRoot, root's own real path, joined with rel.
func linkFree(realRoot, root, rel string) bool {
	real, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	return err == nil && real == filepath.Join(realRoot, rel)
}

// DocsStats summarizes one source's pass.
type DocsStats struct {
	FilesScanned  int
	FilesEmbedded int
	FilesSkipped  int // unchanged since the last pass
	// FilesRemoved counts the store entries dropped: the file is gone from
	// the checkout or out of scope, or its new content was refused.
	FilesRemoved   int
	ChunksEmbedded int
	// Refused holds one error per file whose embed returned an unusable
	// vector (ErrBadVector). Such a file has no entry in the store after
	// the pass; the next pass tries it again.
	Refused []string
	// Excluded holds one "path: reason" per markdown file in scope that the
	// pass left out on purpose, such as one reached through a symlink.
	Excluded []string
	// EmptyPaths are the configured paths that hold no markdown file to
	// embed, such as a path written in the wrong letter case.
	EmptyPaths []string
}

// changed reports whether the pass altered the store's contents.
func (s DocsStats) changed() bool {
	return s.FilesEmbedded > 0 || s.FilesRemoved > 0
}

// warned reports whether the pass has something to say even when it
// changed nothing: a file refused or left out, or a path that is empty.
func (s DocsStats) warned() bool {
	return len(s.Refused) > 0 || len(s.Excluded) > 0 || len(s.EmptyPaths) > 0
}

// DocsIndexer brings docs index stores in step with their sources: a file
// whose content hash is unchanged keeps its vectors, a changed or new one is
// embedded, and one that is gone or out of scope is dropped.
type DocsIndexer struct {
	// Dir is the docs index directory (DefaultDocsIndexDir).
	Dir string
	// Model names the model Embedder serves. A store built with another
	// model, another width or another chunker version is rebuilt.
	Model    string
	Embedder Embedder
	// Prepare runs once, before the first file of the run is embedded, so a
	// run with nothing to embed never reaches the embedding backend. Its
	// error ends the run. Nil skips it.
	Prepare func(context.Context) error

	prepared   bool
	prepareErr error
}

// Prepared reports whether the run reached the embedding backend, so the
// caller knows to unload the model when the run is over.
func (x *DocsIndexer) Prepared() bool {
	return x.prepared
}

// prepare runs Prepare the first time it is called and returns its error
// on every call after.
func (x *DocsIndexer) prepare(ctx context.Context) error {
	if !x.prepared {
		x.prepared = true
		if x.Prepare != nil {
			if err := x.Prepare(ctx); err != nil {
				x.prepareErr = fmt.Errorf("embedding backend not ready: %w", err)
			}
		}
	}
	return x.prepareErr
}

// IndexSource brings src's store in step with its checkout and saves it
// when anything changed.
func (x *DocsIndexer) IndexSource(ctx context.Context, src DocsSource) (DocsStats, error) {
	storePath := docsStorePath(x.Dir, src.Name)
	store, err := LoadStore(storePath)
	if err != nil {
		return DocsStats{}, err
	}
	// A missing file loads as an empty store of width 0, so it lands here
	// too. A store built any other way would let the content hashes skip
	// files whose vectors no longer fit the query side.
	rebuilt := !store.builtWith(x.Model, x.Embedder.Dim())
	if rebuilt {
		store = newModelStore(x.Model, x.Embedder.Dim())
	}
	moved := store.RepoName() != src.Repo.Name || store.RepoPath() != src.Repo.Path
	store.setRepo(src.Repo.Name, src.Repo.Path)

	listing, err := docsFiles(src)
	if err != nil {
		return DocsStats{}, err
	}
	stats, err := x.embedChanged(ctx, store, src, listing.files)
	stats.Excluded, stats.EmptyPaths = listing.excluded, listing.emptyPaths
	if err != nil {
		return stats, err
	}
	if rebuilt || moved || stats.changed() {
		if err := store.Save(storePath); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

// embedChanged embeds the files whose content hash differs from the store's
// and drops the store's files that files no longer lists. A refused vector
// fails only its own file, and drops what an earlier pass stored for it,
// whose vectors no longer match the text; any other embed error ends the
// pass.
func (x *DocsIndexer) embedChanged(
	ctx context.Context,
	store *Store,
	src DocsSource,
	files []string,
) (DocsStats, error) {
	var stats DocsStats
	existing := store.Files()
	seen := make(map[string]bool, len(files))
	for _, rel := range files {
		content, err := os.ReadFile(filepath.Join(src.Repo.Path, rel))
		// Prose can run a whole paragraph onto one line, so unlike the code
		// index there is no long-line data sniff here; binary is still out.
		if err != nil || looksLikeBinary(content) {
			continue
		}
		seen[rel] = true
		stats.FilesScanned++
		hash := hashContent(content)
		if existing[rel] == hash {
			stats.FilesSkipped++
			continue
		}
		if err := x.prepare(ctx); err != nil {
			return stats, err
		}
		var one IndexStats
		err = embedFile(ctx, store, x.Embedder, src.Repo.Name, rel, hash, content, &one)
		switch {
		case errors.Is(err, ErrBadVector):
			// Unseen, so the prune below drops the file's old entry.
			delete(seen, rel)
			stats.Refused = append(stats.Refused, err.Error())
		case err != nil:
			return stats, err
		}
		stats.FilesEmbedded += one.FilesEmbedded
		stats.ChunksEmbedded += one.ChunksEmbedded
	}
	for rel := range existing {
		if !seen[rel] {
			store.DeleteFile(rel)
			stats.FilesRemoved++
		}
	}
	return stats, nil
}

// PruneDocsStores removes the store of every source sources no longer
// lists, and returns the removed store names. A missing dir has nothing to
// prune.
func PruneDocsStores(dir string, sources []config.DocsSource) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read docs index dir %s: %w", dir, err)
	}
	keep := make(map[string]bool, len(sources))
	for _, src := range sources {
		keep[filepath.Base(docsStorePath(dir, src.Repo))] = true
	}
	var removed []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".gob") || keep[name] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return removed, fmt.Errorf("remove docs store %s: %w", name, err)
		}
		removed = append(removed, strings.TrimSuffix(name, ".gob"))
	}
	return removed, nil
}

// DocsBuild is one run that brings the docs index in step with the config.
type DocsBuild struct {
	Indexer *DocsIndexer
	// Sources are the configured sources (semantic.docs.sources).
	Sources []config.DocsSource
	// Repos are the discovered checkouts the sources resolve against.
	Repos []finder.Repo
}

// DocsSourceResult is what a run did to one resolved source.
type DocsSourceResult struct {
	Name  string
	Stats DocsStats
	Err   error
}

// DocsReport is what one BuildDocs run did.
type DocsReport struct {
	Pruned  []string // stores removed because their source left the config
	Skipped []DocsSkip
	Sources []DocsSourceResult
}

// Failed counts the sources that failed and the files whose vector was
// refused.
func (r DocsReport) Failed() int {
	n := 0
	for _, s := range r.Sources {
		if s.Err != nil {
			n++
		}
		n += len(s.Stats.Refused)
	}
	return n
}

// Quiet reports whether the run changed nothing and found nothing wrong:
// no store removed, no source skipped or failed, no file embedded, dropped,
// refused or left out, and no empty path. A periodic sync prints nothing
// for such a run.
func (r DocsReport) Quiet() bool {
	if len(r.Pruned) > 0 || len(r.Skipped) > 0 || r.Failed() > 0 {
		return false
	}
	for _, s := range r.Sources {
		if s.Stats.changed() || s.Stats.warned() {
			return false
		}
	}
	return true
}

// WritePruned prints one line per store the run removed.
func (r DocsReport) WritePruned(w io.Writer) {
	for _, name := range r.Pruned {
		fmt.Fprintf(w, "docs: removed the store of %s, no longer a source\n", name)
	}
}

// Write prints the report, one line per event and a closing total, each
// line led by "docs".
func (r DocsReport) Write(w io.Writer) {
	r.WritePruned(w)
	for _, s := range r.Skipped {
		fmt.Fprintf(w, "docs: %s skipped: %s\n", s.Name, s.Reason)
	}
	var files, chunks int
	for _, s := range r.Sources {
		if s.Err != nil {
			fmt.Fprintf(w, "docs: %s failed: %v\n", s.Name, s.Err)
			continue
		}
		for _, msg := range s.Stats.Refused {
			fmt.Fprintf(w, "docs: %s refused %s\n", s.Name, msg)
		}
		for _, msg := range s.Stats.Excluded {
			fmt.Fprintf(w, "docs: %s skipped %s\n", s.Name, msg)
		}
		for _, p := range s.Stats.EmptyPaths {
			fmt.Fprintf(w, "docs: warning: %s: %s\n", s.Name, EmptyPathNote(p))
		}
		fmt.Fprintf(w, "docs: %s: %d files, %d embedded, %d chunks, %d removed",
			s.Name, s.Stats.FilesScanned, s.Stats.FilesEmbedded,
			s.Stats.ChunksEmbedded, s.Stats.FilesRemoved)
		if n := len(s.Stats.Excluded); n > 0 {
			fmt.Fprintf(w, ", %d skipped", n)
		}
		fmt.Fprintln(w)
		files += s.Stats.FilesEmbedded
		chunks += s.Stats.ChunksEmbedded
	}
	fmt.Fprintf(w, "docs index: %d source(s), %d file(s) embedded, %d chunk(s)\n",
		len(r.Sources), files, chunks)
}

// BuildDocs prunes the stores of sources the config dropped, then brings
// every source that resolves to one main checkout in step with it. A source
// that fails is recorded and the run goes on; a backend that is not ready
// ends the run, since every other source would fail the same way.
func BuildDocs(ctx context.Context, b DocsBuild) (DocsReport, error) {
	var r DocsReport
	pruned, err := PruneDocsStores(b.Indexer.Dir, b.Sources)
	r.Pruned = pruned
	if err != nil {
		return r, err
	}
	resolved, skipped := ResolveDocsSources(b.Sources, b.Repos)
	r.Skipped = skipped
	for _, src := range resolved {
		stats, err := b.Indexer.IndexSource(ctx, src)
		if b.Indexer.prepareErr != nil {
			return r, b.Indexer.prepareErr
		}
		r.Sources = append(r.Sources, DocsSourceResult{Name: src.Repo.Name, Stats: stats, Err: err})
	}
	return r, nil
}

// DocsSourceStatus is one configured source's store as a status report
// shows it.
type DocsSourceStatus struct {
	Repo string `json:"repo"`
	// Built is true when a store exists and was built with the configured
	// model, width and chunker; a store built any other way is left out of
	// search until the next build.
	Built bool `json:"built"`
	// Model is the model the store holds, when a store exists.
	Model  string `json:"model,omitempty"`
	Files  int    `json:"files"`
	Chunks int    `json:"chunks"`
	// EmptyPaths are the configured paths the store holds no file under,
	// when a store exists.
	EmptyPaths []string `json:"empty_paths,omitempty"`
}

// EmptyPathNote is the warning for a configured path that holds no
// markdown file to embed.
func EmptyPathNote(path string) string {
	return fmt.Sprintf(
		"path %s holds no markdown file to embed; paths match the letter case exactly",
		path,
	)
}

// DocsStatus reports each configured source's store, in config order.
func DocsStatus(dir, model string, dim int, sources []config.DocsSource) []DocsSourceStatus {
	out := make([]DocsSourceStatus, len(sources))
	for i, src := range sources {
		st := DocsSourceStatus{Repo: src.Repo}
		storePath := docsStorePath(dir, src.Repo)
		if _, err := os.Stat(storePath); err == nil {
			if store, err := LoadStore(storePath); err == nil {
				files := slices.Collect(maps.Keys(store.Files()))
				st.Built = store.builtWith(model, dim)
				st.Model = store.Model()
				st.Files = len(files)
				st.Chunks = store.chunkCount()
				st.EmptyPaths = emptyDocsPaths(src.Paths, files)
			}
		}
		out[i] = st
	}
	return out
}
