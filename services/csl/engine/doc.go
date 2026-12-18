// Package engine is csl's lexical code search as a library. It indexes a set
// of checkouts into a zoekt index, then answers searches, match counts and
// file reads over them, in the query language the csl CLI takes.
//
// The caller names everything through Options: the index directory and the
// repos. The package reads no config file, no environment variable and no
// state under the home directory, and it starts no background process. It
// shares no index with a csl install unless the caller points it at one.
//
// Index writes each repo's index shards into the index directory. Search
// and Count match only in the engine's own repos, so the directory may hold
// other repos' shards too. The engine never deletes a shard.
//
// zoekt and the indexer log through the process's default log and log/slog
// loggers, which write to stderr. The importer controls those loggers.
//
// An importer needs:
//
//   - cgo, because indexing extracts symbols with tree-sitter grammars that
//     are compiled from C;
//   - the git binary on PATH: the index takes a file under .github or
//     .claude only when git tracks it, and without git it leaves those
//     files out;
//   - a unix system (macOS or Linux); csl has no Windows build.
//
// Search and Count return ErrNotIndexed until Index has written the index.
//
// This is csl's one public package. Its exported signatures are
// additive-only and use only its own types, never an internal or a zoekt
// one (docs/adr/0064).
package engine
