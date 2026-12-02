package syncer

import (
	"context"
	"fmt"
	"io"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
)

// runDocsSync brings the docs index in step with semantic.docs.sources after
// the lexical reindex. It runs on every sync rather than only for repos that
// changed: hashing the markdown of a few sources costs little, and it catches
// a source added, a path narrowed or a model swapped, which no repo
// fingerprint shows. It reaches Ollama only when a file needs embedding, or,
// with a pin set, once to check the model file, and like the code index's
// pass it is best-effort: a failure, a failed pin check included, is
// reported, never returned. A run with nothing to report prints nothing.
func runDocsSync(ctx context.Context, w io.Writer, cfg *config.Config, repos []finder.Repo) {
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		fmt.Fprintf(w, "docs: skipped (%v)\n", err)
		return
	}
	emb := semantic.NewDocsEmbedder(cfg)
	ix := &semantic.DocsIndexer{
		Dir:         dir,
		Model:       emb.Model,
		ModelSHA256: emb.ModelPin(),
		Embedder:    emb,
		Prepare:     emb.CheckModel,
	}
	report, err := semantic.BuildDocs(ctx, semantic.DocsBuild{
		Indexer: ix,
		Sources: cfg.DocsSources(),
		Repos:   repos,
	})
	if ix.Embedded() {
		// Bulk indexing shouldn't leave the model resident for the
		// keep-alive window once the run is over.
		_ = emb.Unload(context.Background())
	}
	if err != nil {
		report.WritePruned(w)
		fmt.Fprintf(w, "docs: skipped (%v)\n", err)
		return
	}
	if !report.Quiet() {
		report.Write(w)
	}
}
