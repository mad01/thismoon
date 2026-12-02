package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
)

// docsNotBuiltNote is the note when no configured source has a usable store.
const docsNotBuiltNote = "docs index not built: run csl index --docs"

// DocsSearchRequest is one docs index search, the same for csl_docs_search
// and `csl semantic docs`.
type DocsSearchRequest struct {
	Query string `json:"query"          jsonschema:"a question or topic in plain words, matched by meaning against the sections of the configured docs sources"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum number of files to return (default 10)"`
	Repo  string `json:"repo,omitempty"  jsonschema:"case-insensitive regex or substring matched against the org/repo name of a docs source"`
	Path  string `json:"path,omitempty"  jsonschema:"repo-relative folder or file, such as docs/adr/: a folder matches the files under it, a file matches itself"`
}

// docsSearchInput is the typed input of the csl_docs_search tool.
type docsSearchInput struct {
	DocsSearchRequest
	formatParam
}

// DocsSection is one matching section of a file.
type DocsSection struct {
	Heading   string  `json:"heading,omitempty" jsonschema:"the headings that hold the section, outermost first, joined by ' > '"`
	StartLine int     `json:"start_line"`
	EndLine   int     `json:"end_line"`
	Score     float32 `json:"score"             jsonschema:"cosine similarity; higher is closer in meaning"`
	Snippet   string  `json:"snippet,omitempty" jsonschema:"the start of the section's text on one line"`
}

// DocsFile is one file with its best matching sections.
type DocsFile struct {
	Repo     string        `json:"repo"`
	Path     string        `json:"path"     jsonschema:"file path relative to the repo root"`
	Score    float32       `json:"score"    jsonschema:"the best section's score; files are ordered by it"`
	Sections []DocsSection `json:"sections" jsonschema:"the file's best matching sections, best first"`
}

// DocsSearchOutput is what a docs search returns.
type DocsSearchOutput struct {
	Available bool       `json:"available"      jsonschema:"false when no configured source has a store built with the configured model; see note"`
	Files     []DocsFile `json:"files,omitempty"`
	Note      string     `json:"note,omitempty" jsonschema:"why results are missing or partial, and the command that fixes it"`
}

func registerDocsTools(s *mcp.Server) {
	addFormattedTool(s, &mcp.Tool{
		Name: "csl_docs_search",
		Description: "Search the docs index by meaning: the markdown of the repos and folders configured as docs sources (standards, decision records, runbooks), split into sections. " +
			"Use it for questions such as 'what is our rule for retries' or 'why did we pick this database', where the answer is written down in prose rather than in code. " +
			"Returns files best first, each with its best sections (heading trail, line range, score, snippet); read a section with csl_read. " +
			"Filter by repo (regex) or path (a folder such as docs/adr/, or one file). " +
			"For exact words or code, use csl_search; csl_docs_search never sees code. " +
			"Embedding runs on a local Ollama server, so a cold query pays the model load. " +
			"When the index is not built yet it returns available=false with a note instead of an error.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
	}, handleDocsSearch, RenderDocsText)
}

func handleDocsSearch(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in docsSearchInput,
) (*mcp.CallToolResult, DocsSearchOutput, error) {
	out, err := DocsSearch(ctx, in.DocsSearchRequest)
	return nil, out, err
}

// DocsSearch loads the config and runs req against the docs index in
// process. The daemon does not hold the docs index: its stores are small,
// so loading them per call costs little next to the query's embed. With the
// docs index off it returns DocsDisabledNote as its error and calls no model.
func DocsSearch(ctx context.Context, req DocsSearchRequest) (DocsSearchOutput, error) {
	if strings.TrimSpace(req.Query) == "" {
		return DocsSearchOutput{}, errors.New("query is required")
	}
	cfg, err := config.Load()
	if err != nil {
		return DocsSearchOutput{}, fmt.Errorf("load config: %w", err)
	}
	if !cfg.DocsEnabled() {
		// The tool is not registered while the index is off, so only the
		// CLI, or a server started before the config turned it off, gets here.
		return DocsSearchOutput{}, errors.New(DocsDisabledNote(cfg))
	}
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		return DocsSearchOutput{}, fmt.Errorf("resolve docs index dir: %w", err)
	}
	emb := semantic.NewDocsEmbedder(cfg)
	res, err := semantic.SearchDocs(ctx, semantic.DocsQuery{
		Dir:         dir,
		Model:       emb.Model,
		ModelSHA256: emb.ModelPin(),
		Embedder:    emb,
		Sources:     cfg.DocsSources(),
		Query:       req.Query,
		Limit:       req.Limit,
		Repo:        req.Repo,
		Path:        req.Path,
	})
	if err != nil {
		return DocsSearchOutput{}, fmt.Errorf("docs search: %w", err)
	}
	return docsOutput(res), nil
}

// DocsDisabledNote is the one line every docs command prints while the docs
// index is off: that it is off, and the keys and file that turn it on.
func DocsDisabledNote(cfg *config.Config) string {
	file := "config.yaml ('csl config' prints its path)"
	if cfg != nil && cfg.Path != "" {
		file = cfg.Path
	}
	if len(cfg.DocsSources()) == 0 {
		return "docs index is disabled: set semantic.docs.enabled: true and list sources " +
			"under semantic.docs.sources in " + file
	}
	return "docs index is disabled: set semantic.docs.enabled: true in " + file
}

// docsOutput maps a search result to the tool's output, with a note for
// the sources it left out.
func docsOutput(res semantic.DocsResult) DocsSearchOutput {
	out := DocsSearchOutput{Available: res.Built > 0}
	var notes []string
	if !out.Available {
		notes = append(notes, docsNotBuiltNote)
	}
	if len(res.Stale) > 0 {
		notes = append(notes, fmt.Sprintf(
			"left out until csl index --docs rebuilds them (built with another model, pin or chunker): %s",
			strings.Join(res.Stale, ", "),
		))
	}
	if out.Available && len(res.Missing) > 0 {
		notes = append(
			notes,
			"not built yet, run csl index --docs: "+strings.Join(res.Missing, ", "),
		)
	}
	out.Note = strings.Join(notes, "; ")
	for _, f := range res.Files {
		file := DocsFile{Repo: f.Repo, Path: f.Path, Score: f.Score}
		for _, s := range f.Sections {
			file.Sections = append(file.Sections, DocsSection{
				Heading:   s.Heading,
				StartLine: s.StartLine,
				EndLine:   s.EndLine,
				Score:     s.Score,
				Snippet:   s.Snippet,
			})
		}
		out.Files = append(out.Files, file)
	}
	return out
}
