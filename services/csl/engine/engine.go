package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
)

// ErrNotIndexed is the error Search and Count return while the index
// directory holds no index shard at all: before the first Index, or after
// an Index over no repos.
var ErrNotIndexed = errors.New("engine: no index built yet, call Index first")

// Repo is one checkout the engine indexes and reads from.
type Repo struct {
	// Name identifies the repo in results and in ReadRequest, as org/repo.
	Name string
	// Path is the absolute path to the checkout's root.
	Path string
}

// Options names everything an Engine works with.
type Options struct {
	// IndexDir is the absolute directory the index lives in. Index creates
	// it and writes each repo's index shards into it. Search and Count
	// answer only for Repos, so the directory may hold other repos' shards
	// too; the engine never deletes a shard, so a repo dropped from Repos
	// keeps its shards there. In such a directory a repo not yet indexed
	// gives no matches, not ErrNotIndexed.
	IndexDir string
	// Repos are the checkouts to index and read from, each with a unique
	// Name.
	Repos []Repo
}

// Engine indexes and searches a fixed set of repos. It holds no mutable
// state, so Search, Count and Read are safe for concurrent use. Run one
// Index at a time per index directory, counting any other program that
// writes into it.
type Engine struct {
	indexDir string
	repos    []Repo
	byName   map[string]Repo
	// scope is the zoekt query that keeps every search and count to repos;
	// empty when there are none, and then nothing is searched.
	scope string
}

// Open checks opts and returns an Engine over them. It touches no file:
// Index builds the index.
func Open(opts Options) (*Engine, error) {
	if opts.IndexDir == "" {
		return nil, errors.New("engine: IndexDir is required")
	}
	if !filepath.IsAbs(opts.IndexDir) {
		return nil, fmt.Errorf("engine: IndexDir must be absolute, got %q", opts.IndexDir)
	}
	e := &Engine{
		indexDir: filepath.Clean(opts.IndexDir),
		repos:    make([]Repo, 0, len(opts.Repos)),
		byName:   make(map[string]Repo, len(opts.Repos)),
	}
	for _, r := range opts.Repos {
		if err := e.add(r); err != nil {
			return nil, err
		}
	}
	if len(e.repos) > 0 {
		e.scope = repoScope(e.repos)
	}
	return e, nil
}

// repoScope returns one repo: atom that matches exactly the names of repos:
// each name quoted as a literal, the alternation anchored at both ends, so
// acme/a never matches acme/ab and acme/a.b never matches acme/axb.
func repoScope(repos []Repo) string {
	names := make([]string, len(repos))
	for i, r := range repos {
		names[i] = literal(r.Name)
	}
	return "repo:^(?:" + strings.Join(names, "|") + ")$"
}

// literal quotes s for a regexp inside a zoekt atom: regexp.QuoteMeta for
// the regexp, then \xHH for the bytes zoekt's query parser would end the
// atom on or read as the start of a phrase (space and the other control
// bytes, and the double quote). It is the quoting csl's docs scope uses.
func literal(s string) string {
	var b strings.Builder
	for _, r := range regexp.QuoteMeta(s) {
		if r <= ' ' || r == '"' || r == 0x7f {
			fmt.Fprintf(&b, `\x%02x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// add checks one repo and records it.
func (e *Engine) add(r Repo) error {
	if r.Name == "" {
		return fmt.Errorf("engine: the repo at %q has no Name", r.Path)
	}
	if !filepath.IsAbs(r.Path) {
		return fmt.Errorf("engine: repo %s: Path must be absolute, got %q", r.Name, r.Path)
	}
	if _, dup := e.byName[r.Name]; dup {
		return fmt.Errorf("engine: repo %s is listed twice", r.Name)
	}
	r.Path = filepath.Clean(r.Path)
	e.repos = append(e.repos, r)
	e.byName[r.Name] = r
	return nil
}

// Index builds the index for every repo into the index directory. A repo
// indexed before is rebuilt, replacing its old index. It reads each working
// tree as it is on disk, uncommitted changes included, and stops between
// repos once ctx is done.
func (e *Engine) Index(ctx context.Context) error {
	if err := os.MkdirAll(e.indexDir, 0o755); err != nil {
		return fmt.Errorf("engine: create index dir: %w", err)
	}
	for _, r := range e.repos {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("engine: index: %w", err)
		}
		if err := indexRepo(e.indexDir, r); err != nil {
			return err
		}
	}
	return nil
}

// indexRepo builds one repo's index. A root that is not a directory fails
// here, since the walk passes over a missing root without an error.
func indexRepo(indexDir string, r Repo) error {
	info, err := os.Stat(r.Path)
	if err != nil {
		return fmt.Errorf("engine: repo %s: %w", r.Name, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("engine: repo %s: %s is not a directory", r.Name, r.Path)
	}
	// No extra hidden directories: the walk enters only csl's built-in ones.
	if err := search.IndexRepo(indexDir, finder.Repo{Name: r.Name, Path: r.Path}, nil); err != nil {
		return fmt.Errorf("engine: index %s: %w", r.Name, err)
	}
	return nil
}
