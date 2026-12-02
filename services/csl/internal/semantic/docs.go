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
	"sort"
	"strings"

	"github.com/mad01/thismoon/services/csl"
	"github.com/mad01/thismoon/services/csl/internal/docscope"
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

// emptyDocsPaths returns the paths that hold none of files.
func emptyDocsPaths(paths, files []string) []string {
	var empty []string
	for _, p := range paths {
		if !slices.ContainsFunc(files, func(rel string) bool {
			return docscope.UnderPath(filepath.ToSlash(rel), p)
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
func docsFiles(src docscope.Source) (docsListing, error) {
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
		if !docscope.Contains(rel, src.Paths) {
			continue
		}
		if !linkFree(realRoot, src.Repo.Path, rel) {
			out.excluded = append(out.excluded, rel+": "+linkedReason)
			continue
		}
		out.files = append(out.files, rel)
	}
	for _, rel := range links {
		if docscope.Contains(rel, src.Paths) {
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
	// vector (ErrBadVector). Such a file has no vectors in the store after
	// the pass. The store records the refused content's hash, so a docs
	// search does not send it again; the next build tries it again.
	Refused []string
	// Excluded holds one "path: reason" per markdown file in scope that the
	// pass left out on purpose, such as one reached through a symlink.
	Excluded []string
	// EmptyPaths are the configured paths that hold no markdown file to
	// embed, such as a path written in the wrong letter case.
	EmptyPaths []string
}

// changed reports whether the pass altered the store's contents, a
// refusal it recorded included.
func (s DocsStats) changed() bool {
	return s.FilesEmbedded > 0 || s.FilesRemoved > 0 || len(s.Refused) > 0
}

// warned reports whether the pass has something to say even when it
// changed nothing: a file refused or left out, or a path that is empty.
func (s DocsStats) warned() bool {
	return len(s.Refused) > 0 || len(s.Excluded) > 0 || len(s.EmptyPaths) > 0
}

// DocsModel is what a docs store must have been built with to be searched
// or kept: the model, its width, and the pin it was embedded under.
type DocsModel struct {
	Name string
	Dim  int
	// SHA256 is the pin; "" when none is set.
	SHA256 string
}

// DocsIndexer brings docs index stores in step with their sources: a file
// whose content hash is unchanged keeps its vectors, a changed or new one is
// embedded, and one that is gone or out of scope is dropped.
type DocsIndexer struct {
	// Dir is the docs index directory (DefaultDocsIndexDir).
	Dir string
	// Model names the model Embedder serves. A store built with another
	// model, another width, another pin or another chunker version is
	// rebuilt.
	Model string
	// ModelSHA256 is the pin Embedder checks before each request, stamped
	// on every store the run builds; "" when none is set.
	ModelSHA256 string
	Embedder    Embedder
	// Prepare runs once per run, and its error ends the run. With no pin it
	// runs before the first file is embedded, so a run with nothing to embed
	// never reaches the embedding backend. With ModelSHA256 set, BuildDocs
	// runs it first instead, so every pinned run checks the model file
	// before it touches a store. Nil skips it.
	Prepare func(context.Context) error

	prepared   bool
	prepareErr error
	embedded   bool
}

// Embedded reports whether the run sent the embedding backend a file, so
// the caller knows to unload the model when the run is over. A pin check
// alone loads no model, so it does not count.
func (x *DocsIndexer) Embedded() bool {
	return x.embedded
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
func (x *DocsIndexer) IndexSource(ctx context.Context, src docscope.Source) (DocsStats, error) {
	storePath := docsStorePath(x.Dir, src.Name)
	store, err := LoadStore(storePath)
	if err != nil {
		return DocsStats{}, err
	}
	// A missing file loads as an empty store of width 0, so it lands here
	// too. A store built any other way would let the content hashes skip
	// files whose vectors no longer fit the query side.
	rebuilt := !store.builtWith(x.Model, x.Embedder.Dim(), x.ModelSHA256)
	if rebuilt {
		store = newModelStore(x.Model, x.Embedder.Dim(), x.ModelSHA256)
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
// and drops the store's files that files no longer lists.
func (x *DocsIndexer) embedChanged(
	ctx context.Context,
	store *Store,
	src docscope.Source,
	files []string,
) (DocsStats, error) {
	return x.apply(ctx, store, src.Repo.Name, planDocs(store, src.Repo.Path, files))
}

// docsChange is one file whose content differs from what a store holds.
type docsChange struct {
	rel, hash string
	content   []byte
	// stored is true when the store holds an older version of the file.
	stored bool
	// refusedBefore is true when the store records this very content as
	// refused, so a search leaves it to the next build.
	refusedBefore bool
}

// docsPlan is what a pass changes in one store, worked out with no model
// call: the files whose content hash differs from the store's, new files
// included, and the files the store holds or records as refused that are
// gone or out of scope.
type docsPlan struct {
	// scanned counts the files read.
	scanned int
	embed   []docsChange
	remove  []string
	// stored is the store's path -> content hash map the plan was made
	// from, so a merge can tell whether a file's entry changed since.
	stored map[string]string
}

// size counts the files the plan changes.
func (p docsPlan) size() int {
	return len(p.embed) + len(p.remove)
}

// skipRefused returns the plan without the files whose current content the
// model already refused, and how many it left out. A build sends them
// again; a search does not.
func (p docsPlan) skipRefused() (docsPlan, int) {
	out := p
	out.embed = nil
	for _, c := range p.embed {
		if !c.refusedBefore {
			out.embed = append(out.embed, c)
		}
	}
	return out, len(p.embed) - len(out.embed)
}

// unchanged reports whether now, a store's path -> content hash map, holds
// for rel what the plan was made from: the same content hash, or no entry
// in either.
func (p docsPlan) unchanged(now map[string]string, rel string) bool {
	was, had := p.stored[rel]
	is, has := now[rel]
	return had == has && was == is
}

// within keeps the changes to files under path, a folder or one file, "."
// being the whole repo.
func (p docsPlan) within(path string) docsPlan {
	if path == "." {
		return p
	}
	out := docsPlan{scanned: p.scanned, stored: p.stored}
	for _, c := range p.embed {
		if docscope.UnderPath(filepath.ToSlash(c.rel), path) {
			out.embed = append(out.embed, c)
		}
	}
	for _, rel := range p.remove {
		if docscope.UnderPath(filepath.ToSlash(rel), path) {
			out.remove = append(out.remove, rel)
		}
	}
	return out
}

// planDocs reads files, repo-relative under root, and compares each one's
// content hash with what store holds. A file that cannot be read, or reads
// as binary, counts as gone.
func planDocs(store *Store, root string, files []string) docsPlan {
	plan := docsPlan{stored: store.Files()}
	existing := plan.stored
	refused := store.refusedFiles()
	seen := make(map[string]bool, len(files))
	for _, rel := range files {
		content, err := os.ReadFile(filepath.Join(root, rel))
		// Prose can run a whole paragraph onto one line, so unlike the code
		// index there is no long-line data sniff here; binary is still out.
		if err != nil || looksLikeBinary(content) {
			continue
		}
		seen[rel] = true
		plan.scanned++
		hash := hashContent(content)
		old, stored := existing[rel]
		if old != hash {
			plan.embed = append(plan.embed, docsChange{
				rel: rel, hash: hash, content: content,
				stored: stored, refusedBefore: refused[rel] == hash,
			})
		}
	}
	// A file is in existing or in refused, never both, so none is listed
	// twice.
	for _, held := range []map[string]string{existing, refused} {
		for rel := range held {
			if !seen[rel] {
				plan.remove = append(plan.remove, rel)
			}
		}
	}
	sort.Strings(plan.remove)
	return plan
}

// planSource plans store against src's checkout.
func planSource(store *Store, src docscope.Source) (docsPlan, error) {
	listing, err := docsFiles(src)
	if err != nil {
		return docsPlan{}, err
	}
	return planDocs(store, src.Repo.Path, listing.files), nil
}

// apply carries plan out on store: Prepare before the first embed, then each
// changed file embedded, then the removed files dropped. A refused vector
// fails only its own file (docsEmbedding.put); any other embed error ends
// the pass with store partly changed, so the caller must not save it.
func (x *DocsIndexer) apply(
	ctx context.Context,
	store *Store,
	repoName string,
	plan docsPlan,
) (DocsStats, error) {
	stats := DocsStats{FilesScanned: plan.scanned, FilesSkipped: plan.scanned - len(plan.embed)}
	for _, c := range plan.embed {
		if err := x.prepare(ctx); err != nil {
			return stats, err
		}
		x.embedded = true
		e, err := embedDocsFile(ctx, x.Embedder, repoName, c)
		if err != nil {
			return stats, err
		}
		e.put(store)
		if e.refusal != "" {
			stats.Refused = append(stats.Refused, e.refusal)
			if c.stored {
				stats.FilesRemoved++
			}
			continue
		}
		stats.FilesEmbedded++
		stats.ChunksEmbedded += len(e.chunks)
	}
	for _, rel := range plan.remove {
		store.DeleteFile(rel)
		stats.FilesRemoved++
	}
	return stats, nil
}

// docsEmbedding is one changed file embedded apart from any store: its
// chunks and their vectors, or the model's refusal.
type docsEmbedding struct {
	docsChange
	chunks []Chunk
	vecs   [][]float32
	// refusal is the error of a vector the model refused (ErrBadVector);
	// empty when the file embedded.
	refusal string
}

// embedDocsFile chunks c's content and embeds it, touching no store. A
// refused vector comes back as the embedding's refusal, not as an error;
// any other error means the backend failed.
func embedDocsFile(ctx context.Context, emb Embedder, repoName string, c docsChange) (docsEmbedding, error) {
	e := docsEmbedding{docsChange: c}
	chunks, err := ChunkFile(repoName, c.rel, grammar.LangForPath(c.rel), c.content)
	if err != nil {
		return e, fmt.Errorf("chunk %s: %w", c.rel, err)
	}
	vecs, err := embedChunks(ctx, emb, chunks)
	switch {
	case errors.Is(err, ErrBadVector):
		e.refusal = err.Error()
	case err != nil:
		return e, err
	default:
		e.chunks, e.vecs = chunks, vecs
	}
	return e, nil
}

// put writes e into store: the file's vectors, or for a refused file the
// refusal, which also drops what an earlier pass stored for the file, since
// those vectors no longer match its text.
func (e docsEmbedding) put(store *Store) {
	if e.refusal != "" {
		store.refuse(e.rel, e.hash)
		return
	}
	store.PutFile(e.rel, e.hash, e.chunks, e.vecs)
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
	Skipped []docscope.Skip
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
// ends the run, since every other source would fail the same way. So does a
// pin check that fails partway, after Prepare passed: the source's store is
// left as it was and the error is returned. With a pin set, Prepare runs
// first, whatever needs embedding, and its failure ends the run before any
// store is pruned or read.
func BuildDocs(ctx context.Context, b DocsBuild) (DocsReport, error) {
	var r DocsReport
	if b.Indexer.ModelSHA256 != "" {
		if err := b.Indexer.prepare(ctx); err != nil {
			return r, err
		}
	}
	pruned, err := PruneDocsStores(b.Indexer.Dir, b.Sources)
	r.Pruned = pruned
	if err != nil {
		return r, err
	}
	resolved, skipped := docscope.Resolve(b.Sources, b.Repos)
	r.Skipped = skipped
	for _, src := range resolved {
		stats, err := b.Indexer.IndexSource(ctx, src)
		if b.Indexer.prepareErr != nil {
			return r, b.Indexer.prepareErr
		}
		if pinErr, ok := errors.AsType[*PinError](err); ok {
			return r, fmt.Errorf("embedding backend not ready: %w", pinErr)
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
	// model, width, pin and chunker; a store built any other way is left out
	// of search until the next build.
	Built bool `json:"built"`
	// Model is the model the store holds, when a store exists.
	Model string `json:"model,omitempty"`
	// ModelSHA256 is the pin the store was embedded under, when a store
	// exists and was built with one.
	ModelSHA256 string `json:"model_sha256,omitempty"`
	Files       int    `json:"files"`
	Chunks      int    `json:"chunks"`
	// Changed counts the files a build would embed or drop: changed, new or
	// gone in the checkout the store was built from. Counted for a built
	// store only, and 0 when that checkout cannot be listed.
	Changed int `json:"changed"`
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

// DocsStatus reports each configured source's store, in config order; a
// store counts as built only when it was built with want. For a built store
// it hashes the source's markdown to count the files changed since the
// build, the check a docs search runs.
func DocsStatus(dir string, want DocsModel, sources []config.DocsSource) []DocsSourceStatus {
	out := make([]DocsSourceStatus, len(sources))
	for i, src := range sources {
		st := DocsSourceStatus{Repo: src.Repo}
		storePath := docsStorePath(dir, src.Repo)
		if _, err := os.Stat(storePath); err == nil {
			if store, err := LoadStore(storePath); err == nil {
				files := slices.Collect(maps.Keys(store.Files()))
				st.Built = store.builtWith(want.Name, want.Dim, want.SHA256)
				st.Model = store.Model()
				st.ModelSHA256 = store.ModelSHA256()
				st.Files = len(files)
				st.Chunks = store.chunkCount()
				st.EmptyPaths = emptyDocsPaths(src.Paths, files)
				if st.Built {
					if plan, ok := planBuilt(store, src); ok {
						st.Changed = plan.size()
					}
				}
			}
		}
		out[i] = st
	}
	return out
}

// planBuilt plans a built store against the checkout it was built from, the
// path the store records. ok is false when the store records no path or the
// checkout cannot be listed. It does not look for the source's current
// checkout: that takes a walk of every configured dir on every search, and
// following a moved repo means pointing the store at the new path, which
// is a build's job (BuildDocs resolves each source on every csl sync, web
// refresh and csl index --docs run).
func planBuilt(store *Store, src config.DocsSource) (docsPlan, bool) {
	if store.RepoPath() == "" {
		return docsPlan{}, false
	}
	plan, err := planSource(store, docscope.Source{
		Name:  src.Repo,
		Repo:  finder.Repo{Name: store.RepoName(), Path: store.RepoPath()},
		Paths: src.Paths,
	})
	return plan, err == nil
}
