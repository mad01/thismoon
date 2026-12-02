package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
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
// other index writer, and reaches Ollama only when a file needs embedding,
// or, with a pin set, once at the start to check the model file, whose
// failure exits 1 before any store is touched. With the docs index disabled
// it touches nothing, stores on disk included, and says how to turn it on.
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
	ix := &semantic.DocsIndexer{
		Dir:         dir,
		Model:       emb.Model,
		ModelSHA256: emb.ModelPin(),
		Embedder:    emb,
		Prepare:     emb.CheckModel,
	}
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
	if ix.Embedded() {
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

// printDocsStatus prints the model file check and each configured source's
// store: built or not, with its pin, model, file and chunk counts, and for a
// built store the files changed since the build (DocsSourceStatus.Changed,
// the check a docs search runs). Disabled,
// it says so and lists the configured sources without reading their stores
// or calling Ollama.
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
	rows := semantic.DocsStatus(dir, emb.DocsModel(), cfg.DocsSources())
	check := statusModelCheck(emb)
	if indexJSONFlag {
		return writeJSON(w, docsStatusJSON{
			Enabled:    true,
			Model:      emb.Model,
			Dim:        emb.Dim(),
			ModelCheck: &check,
			Sources:    rows,
		})
	}
	fmt.Fprintf(w, "docs index model: %s (%d)\n", emb.Model, emb.Dim())
	writeModelCheck(w, check)
	fmt.Fprintf(w, "%-40s %-8s %-8s %-8s %-8s %-14s %s\n",
		"SOURCE", "BUILT", "FILES", "CHUNKS", "CHANGED", "PIN", "MODEL")
	for _, r := range rows {
		built, changed := "no", "-"
		if r.Built {
			built, changed = "yes", strconv.Itoa(r.Changed)
		}
		fmt.Fprintf(w, "%-40s %-8s %-8d %-8d %-8s %-14s %s\n",
			r.Repo, built, r.Files, r.Chunks, changed, shortPin(r.ModelSHA256), r.Model)
	}
	for _, r := range rows {
		for _, p := range r.EmptyPaths {
			fmt.Fprintf(w, "warning: %s: %s\n", r.Repo, semantic.EmptyPathNote(p))
		}
	}
	return nil
}

// statusModelCheck runs the pin check a status report shows: from the hash
// cache when it holds this file, bounded by semantic.PinStatusTimeout.
func statusModelCheck(emb *semantic.OllamaEmbedder) semantic.ModelCheck {
	ctx, cancel := context.WithTimeout(context.Background(), semantic.PinStatusTimeout)
	defer cancel()
	return emb.CheckModelFile(ctx, false)
}

// pinShortLen is how many hex characters of a store's pin the status table
// shows.
const pinShortLen = 12

// shortPin returns the start of a store's pin for the status table, or "-"
// for a store built with none.
func shortPin(sha string) string {
	if sha == "" {
		return "-"
	}
	return sha[:min(len(sha), pinShortLen)]
}

// writeModelCheck prints the three model file lines of the docs status:
// the pin, the file seen and how, and the check's verdict.
func writeModelCheck(w io.Writer, c semantic.ModelCheck) {
	pinned := "none"
	if c.Pinned != "" {
		pinned = c.Pinned
		if note := semantic.PublishedNote(c.Pinned); note != "" {
			pinned += " (" + note + ")"
		}
	}
	fmt.Fprintf(w, "model file pinned: %s\n", pinned)
	seen := "unknown"
	switch {
	case c.Seen == "":
	case c.SeenBy == semantic.SeenByHash:
		seen = c.Seen + " (hashed)"
	default:
		seen = c.Seen + " (name only, not hashed)"
	}
	fmt.Fprintf(w, "model file seen: %s\n", seen)
	fmt.Fprintf(w, "model file check: %s\n", checkVerdict(c))
}

// checkVerdict is the model file check line's value: match, MISMATCH or
// unchecked with its reason, or off. A mismatch names its reason too, since
// a manifest that lists other weights leaves the hash seen equal to the pin.
func checkVerdict(c semantic.ModelCheck) string {
	switch c.State {
	case semantic.PinMatch:
		return "match"
	case semantic.PinMismatch:
		return "MISMATCH: " + c.Detail
	case semantic.PinUnchecked:
		return "unchecked: " + c.Detail
	default:
		return "off"
	}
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
// false the sources carry their repo only: their stores are not read, and
// there is no model check.
type docsStatusJSON struct {
	Enabled    bool                        `json:"enabled"`
	Model      string                      `json:"model,omitempty"`
	Dim        int                         `json:"dim,omitempty"`
	ModelCheck *semantic.ModelCheck        `json:"model_check,omitempty"`
	Note       string                      `json:"note,omitempty"`
	Sources    []semantic.DocsSourceStatus `json:"sources"`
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
	rows := semantic.DocsStatus(dir, emb.DocsModel(), cfg.DocsSources())
	built, chunks, changed := 0, 0, 0
	var missing []string
	for _, r := range rows {
		if r.Built {
			built++
			chunks += r.Chunks
			changed += r.Changed
			continue
		}
		missing = append(missing, r.Repo)
	}
	line := fmt.Sprintf("docs index: %s, %d of %d sources built, %d chunks",
		emb.Model, built, len(rows), chunks)
	if changed > 0 {
		line += fmt.Sprintf("; %d file(s) changed since the build", changed)
	}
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
