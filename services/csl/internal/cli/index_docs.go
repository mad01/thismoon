package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/mcpserver"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
)

// runIndexDocs brings the docs index in step with semantic.docs.sources:
// the stores of sources the list dropped go, and each listed source is
// re-embedded where its markdown changed. It holds the sync lock like every
// other index writer, and reaches Ollama only when a file needs embedding.
// With the docs index disabled it touches nothing, stores on disk included,
// and says how to turn it on.
func runIndexDocs(cmd *cobra.Command, status *progstatus.Reporter) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	if !cfg.DocsEnabled() {
		fmt.Fprintln(cmd.OutOrStdout(), mcpserver.DocsDisabledNote(cfg))
		status.Done("docs index disabled")
		return nil
	}
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		return err
	}
	lexDir, err := search.DefaultIndexDir()
	if err != nil {
		return err
	}
	repos, err := cfg.DiscoverRepos()
	if err != nil {
		return err
	}

	ctx := context.Background()
	emb := semantic.NewDocsEmbedder(cfg)
	ix := &semantic.DocsIndexer{Dir: dir, Model: emb.Model, Embedder: emb, Prepare: emb.CheckModel}
	var report semantic.DocsReport
	err = withIndexLock(lexDir, func() error {
		status.Working(fmt.Sprintf("embedding docs from %d sources", len(cfg.DocsSources())))
		var buildErr error
		report, buildErr = semantic.BuildDocs(ctx, semantic.DocsBuild{
			Indexer: ix,
			Sources: cfg.DocsSources(),
			Repos:   repos,
		})
		return buildErr
	})
	if ix.Prepared() {
		// Bulk indexing shouldn't leave the model resident for the
		// keep-alive window once the run is over.
		_ = emb.Unload(context.Background())
	}
	report.Write(cmd.OutOrStdout())
	if err != nil {
		return err
	}
	if n := report.Failed(); n > 0 {
		return fmt.Errorf("docs index: %d failure(s), listed above; the rest is saved", n)
	}
	status.Done(fmt.Sprintf("docs index: %d sources", len(report.Sources)))
	return nil
}

// printDocsStatus prints each configured source's store: built or not,
// with its model, file and chunk counts. Disabled, it says so and lists the
// configured sources without reading their stores.
func printDocsStatus(cmd *cobra.Command) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	w := cmd.OutOrStdout()
	if !cfg.DocsEnabled() {
		return printDocsDisabledStatus(w, cfg)
	}
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		return err
	}
	emb := semantic.NewDocsEmbedder(cfg)
	rows := semantic.DocsStatus(dir, emb.Model, emb.Dim(), cfg.DocsSources())
	if indexJSONFlag {
		return writeJSON(w, docsStatusJSON{
			Enabled: true,
			Model:   emb.Model,
			Dim:     emb.Dim(),
			Sources: rows,
		})
	}
	fmt.Fprintf(w, "docs index model: %s (%d)\n", emb.Model, emb.Dim())
	fmt.Fprintf(w, "%-40s %-8s %-8s %-8s %s\n", "SOURCE", "BUILT", "FILES", "CHUNKS", "MODEL")
	for _, r := range rows {
		built := "no"
		if r.Built {
			built = "yes"
		}
		fmt.Fprintf(w, "%-40s %-8s %-8d %-8d %s\n", r.Repo, built, r.Files, r.Chunks, r.Model)
	}
	for _, r := range rows {
		for _, p := range r.EmptyPaths {
			fmt.Fprintf(w, "warning: %s: %s\n", r.Repo, semantic.EmptyPathNote(p))
		}
	}
	return nil
}

// printDocsDisabledStatus is the --docs --status output while the docs
// index is disabled: the note that turns it on, then the configured
// sources, whose stores it leaves unread.
func printDocsDisabledStatus(w io.Writer, cfg *config.Config) error {
	if indexJSONFlag {
		rows := make([]semantic.DocsSourceStatus, 0, len(cfg.DocsSources()))
		for _, src := range cfg.DocsSources() {
			rows = append(rows, semantic.DocsSourceStatus{Repo: src.Repo})
		}
		return writeJSON(w, docsStatusJSON{Note: mcpserver.DocsDisabledNote(cfg), Sources: rows})
	}
	fmt.Fprintln(w, mcpserver.DocsDisabledNote(cfg))
	for _, src := range cfg.DocsSources() {
		fmt.Fprintf(w, "  source: %s\n", src.Repo)
	}
	return nil
}

// docsStatusJSON is the --status --docs --json shape. While Enabled is
// false the sources carry their repo only: their stores are not read.
type docsStatusJSON struct {
	Enabled bool                        `json:"enabled"`
	Model   string                      `json:"model,omitempty"`
	Dim     int                         `json:"dim,omitempty"`
	Note    string                      `json:"note,omitempty"`
	Sources []semantic.DocsSourceStatus `json:"sources"`
}

// docsStatusLine summarizes the docs index in one line for the plain
// `csl index --status` table. Disabled with sources listed, the line says
// it is disabled; with no sources either, it returns "".
func docsStatusLine(cfg *config.Config) string {
	if !cfg.DocsEnabled() {
		if len(cfg.DocsSources()) == 0 {
			return ""
		}
		return mcpserver.DocsDisabledNote(cfg)
	}
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		return ""
	}
	emb := semantic.NewDocsEmbedder(cfg)
	rows := semantic.DocsStatus(dir, emb.Model, emb.Dim(), cfg.DocsSources())
	built, chunks := 0, 0
	var missing []string
	for _, r := range rows {
		if r.Built {
			built++
			chunks += r.Chunks
			continue
		}
		missing = append(missing, r.Repo)
	}
	line := fmt.Sprintf("docs index: %s, %d of %d sources built, %d chunks",
		emb.Model, built, len(rows), chunks)
	if len(missing) > 0 {
		line += "; not built: " + strings.Join(missing, ", ") + " (run csl index --docs)"
	}
	return line
}

// writeJSON writes v to w as indented JSON.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
