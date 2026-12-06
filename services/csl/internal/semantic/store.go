package semantic

import (
	"encoding/gob"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// storedChunk is the persisted, lean form of a Chunk: locator metadata plus its
// L2-normalized embedding. The chunk's Text/EmbedText are deliberately NOT
// stored — result snippets are re-read from the source file by line range.
type storedChunk struct {
	Path      string
	Lang      string
	Kind      string
	StartLine int
	EndLine   int
	Vector    []float32
}

// fileEntry is the set of chunks for a single source file, keyed by a content
// hash so re-indexing can skip unchanged files.
type fileEntry struct {
	ContentHash string
	Chunks      []storedChunk
}

// Store is a flat, file-level-incremental vector store for ONE repo. It holds
// every chunk's normalized embedding in memory and scores queries by dot
// product. Safe for concurrent use.
type Store struct {
	mu         sync.RWMutex
	dim        int
	chunkerVer int    // chunkerVersion the stored embeddings were chunked with
	model      string // embedding model; "" in code index stores, which never set it
	// modelSHA256 is the docs model pin the vectors were embedded under; ""
	// for a store built with no pin, and in every code index store.
	modelSHA256 string
	repoName    string
	repoPath    string               // absolute path to the repo on disk
	files       map[string]fileEntry // key: repo-relative file path
	// refused maps a docs file's repo-relative path to the content hash
	// whose vector the model refused (ErrBadVector), so a docs search does
	// not send that content again; a build does. A file is in files or in
	// refused, never both. Nil in every code index store.
	refused map[string]string
}

// NewStore returns an empty store of the given embedding dimensionality,
// stamped with the current chunker version.
func NewStore(dim int) *Store {
	return &Store{dim: dim, chunkerVer: chunkerVersion, files: make(map[string]fileEntry)}
}

// newModelStore returns an empty store stamped with the model its vectors
// come from, their width and the pin they are embedded under, so a later
// run can tell a swap to another model of the same width, or a pin set,
// changed or dropped.
func newModelStore(model string, dim int, sha256 string) *Store {
	s := NewStore(dim)
	s.model = model
	s.modelSHA256 = sha256
	return s
}

// Model returns the embedding model the store's vectors come from, or ""
// for a store that never recorded one.
func (s *Store) Model() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.model
}

// ModelSHA256 returns the pin the store's vectors were embedded under, or
// "" for a store built with no pin.
func (s *Store) ModelSHA256() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.modelSHA256
}

// builtWith reports whether the store's vectors come from model at width
// dim under the pin sha256 ("" for none), chunked by the current chunker.
// Any other store must be rebuilt before a per-file content hash can be
// trusted to skip a file. The pin must match exactly: a store built before
// a pin was set holds vectors of unknown origin.
func (s *Store) builtWith(model string, dim int, sha256 string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.model == model && s.dim == dim && s.modelSHA256 == sha256 &&
		s.chunkerVer == chunkerVersion
}

// setRepo records the repo the store covers, so a store with no files yet
// still names its repo.
func (s *Store) setRepo(name, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repoName = name
	s.repoPath = path
}

// Dim returns the embedding dimensionality.
func (s *Store) Dim() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dim
}

// ChunkerVersion returns the chunker version the store's embeddings were
// produced with. Stores persisted before versioning report 0.
func (s *Store) ChunkerVersion() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.chunkerVer
}

// RepoName returns the repo name this store covers ("" in a new store until
// setRepo or the first PutFile sets it).
func (s *Store) RepoName() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repoName
}

// RepoPath returns the absolute path to the repo this store covers ("" in a
// new store until SetRepoPath or setRepo sets it).
func (s *Store) RepoPath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repoPath
}

// SetRepoPath records the repo's absolute on-disk path so search hits can be
// expanded against the original source files.
func (s *Store) SetRepoPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repoPath = path
}

// chunkCount returns the total number of chunks held across all files.
func (s *Store) chunkCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, e := range s.files {
		n += len(e.Chunks)
	}
	return n
}

// Files returns a copy of the path -> contentHash map for incremental diffing.
func (s *Store) Files() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.files))
	for path, e := range s.files {
		out[path] = e.ContentHash
	}
	return out
}

// PutFile replaces all chunks for path with chunks, normalizing vecs. The
// caller must pass len(chunks) == len(vecs).
func (s *Store) PutFile(path, contentHash string, chunks []Chunk, vecs [][]float32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.repoName == "" && len(chunks) > 0 {
		s.repoName = chunks[0].Repo
	}
	stored := make([]storedChunk, len(chunks))
	for i, c := range chunks {
		stored[i] = storedChunk{
			Path:      c.Path,
			Lang:      c.Lang,
			Kind:      c.Kind,
			StartLine: c.StartLine,
			EndLine:   c.EndLine,
			Vector:    normalize(vecs[i]),
		}
	}
	s.files[path] = fileEntry{ContentHash: contentHash, Chunks: stored}
	delete(s.refused, path)
}

// DeleteFile removes a file and all its chunks from the store, and any
// refusal recorded for it.
func (s *Store) DeleteFile(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, path)
	delete(s.refused, path)
}

// refuse drops path's chunks, whose vectors no longer match its text, and
// records contentHash as the content the model refused for it.
func (s *Store) refuse(path, contentHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, path)
	if s.refused == nil {
		s.refused = make(map[string]string)
	}
	s.refused[path] = contentHash
}

// refusedFiles returns a copy of the path -> content hash map of the files
// whose content the model refused.
func (s *Store) refusedFiles() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.refused)
}

// Filter narrows a search. Empty slices mean no filter. Repos matches as a
// substring against the store's repo name; Langs matches exactly.
type Filter struct {
	Repos []string
	Langs []string
}

// Hit is a single scored search result.
type Hit struct {
	Repo      string
	RepoPath  string
	Path      string
	Lang      string
	Kind      string
	StartLine int
	EndLine   int
	Score     float32
}

// Search returns the top-k chunks by cosine similarity (dot product over
// normalized vectors) among chunks passing f. Ties break by path then
// StartLine. k <= 0 returns all matching hits.
func (s *Store) Search(query []float32, k int, f Filter) []Hit {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if !s.repoMatches(f) {
		return nil
	}
	q := normalize(query)
	langOK := langMatcher(f.Langs)

	var hits []Hit
	for _, e := range s.files {
		for _, c := range e.Chunks {
			if !langOK(c.Lang) {
				continue
			}
			hits = append(hits, Hit{
				Repo:      s.repoName,
				RepoPath:  s.repoPath,
				Path:      c.Path,
				Lang:      c.Lang,
				Kind:      c.Kind,
				StartLine: c.StartLine,
				EndLine:   c.EndLine,
				Score:     dot(q, c.Vector),
			})
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		return hits[i].StartLine < hits[j].StartLine
	})
	if k > 0 && len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

// repoMatches reports whether the store's repo passes f.Repos.
func (s *Store) repoMatches(f Filter) bool {
	if len(f.Repos) == 0 {
		return true
	}
	for _, want := range f.Repos {
		if want != "" && strings.Contains(s.repoName, want) {
			return true
		}
	}
	return false
}

// langMatcher returns a predicate that accepts a lang against the filter set.
func langMatcher(langs []string) func(string) bool {
	if len(langs) == 0 {
		return func(string) bool { return true }
	}
	set := make(map[string]bool, len(langs))
	for _, l := range langs {
		set[l] = true
	}
	return func(lang string) bool { return set[lang] }
}

// persisted is the on-disk gob representation. encoding/gob keeps this simple
// (KISS); a denser binary format is a future optimization.
type persisted struct {
	Dim            int
	ChunkerVersion int    // 0 in stores written before chunker versioning
	Model          string // "" in stores written before models were recorded
	ModelSHA256    string // "" in stores written before pins were recorded, or with none
	RepoName       string
	RepoPath       string
	Files          map[string]fileEntry
	// Refused is absent in stores written before refusals were recorded,
	// and in every code index store; an older csl ignores it.
	Refused map[string]string
}

// Save writes the store to path atomically (temp file then rename).
func (s *Store) Save(path string) error {
	s.mu.RLock()
	snap := persisted{
		Dim:            s.dim,
		ChunkerVersion: s.chunkerVer,
		Model:          s.model,
		ModelSHA256:    s.modelSHA256,
		RepoName:       s.repoName,
		RepoPath:       s.repoPath,
		Files:          s.files,
		Refused:        s.refused,
	}
	s.mu.RUnlock()

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create store dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp store file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()

	if err := gob.NewEncoder(tmp).Encode(snap); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("encode store %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close store %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename store %s -> %s: %w", tmpPath, path, err)
	}
	return nil
}

// LoadStore reads a store from path. A missing file yields a fresh empty store.
func LoadStore(path string) (*Store, error) {
	s, _, err := loadStoreFile(path)
	return s, err
}

// loadStoreFile is LoadStore that also returns the info of the file it
// read, nil for a missing one, so a caller can tell later whether a save
// replaced the file since (sameStoreFile).
func loadStoreFile(path string) (*Store, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return NewStore(0), nil, nil
		}
		return nil, nil, fmt.Errorf("open store %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("stat store %s: %w", path, err)
	}

	var snap persisted
	if err := gob.NewDecoder(f).Decode(&snap); err != nil {
		return nil, nil, fmt.Errorf("decode store %s: %w", path, err)
	}
	if snap.Files == nil {
		snap.Files = make(map[string]fileEntry)
	}
	return &Store{
		dim:         snap.Dim,
		chunkerVer:  snap.ChunkerVersion,
		model:       snap.Model,
		modelSHA256: snap.ModelSHA256,
		repoName:    snap.RepoName,
		repoPath:    snap.RepoPath,
		files:       snap.Files,
		refused:     snap.Refused,
	}, info, nil
}

// sameStoreFile reports whether the file at path is still the one info
// describes. Save replaces a store file whole, by rename, so a save since
// gives it another identity, size or modification time, unless the
// filesystem reuses inodes and keeps mtimes in whole seconds. That makes it
// a hint only: a caller about to save over the file reads it again instead.
func sameStoreFile(info os.FileInfo, path string) bool {
	if info == nil {
		return false
	}
	now, err := os.Stat(path)
	return err == nil && os.SameFile(info, now) && sameShape(info, now)
}

// normalize returns an L2-normalized copy of v (unchanged if its norm is zero).
func normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	out := make([]float32, len(v))
	if sum == 0 {
		copy(out, v)
		return out
	}
	inv := float32(1 / math.Sqrt(sum))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

// dot returns the dot product of two equal-length-ish vectors.
func dot(a, b []float32) float32 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s float32
	for i := 0; i < n; i++ {
		s += a[i] * b[i]
	}
	return s
}
