package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/config/configtest"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
)

// pinEnv points csl at a config with the docs index switched by enabled,
// its model served by srv under pin, and the docs fixture as its one
// source, and returns the loaded config and the fixture.
func pinEnv(
	t *testing.T,
	srv *pintest.Server,
	pin string,
	enabled bool,
) (*config.Config, lexicaltest.DocsFixture) {
	t.Helper()
	fx := lexicaltest.Docs(t)
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "csl")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "dirs:\n  - " + fx.Dirs + "\nsemantic:\n  ollama_url: " + srv.URL +
		"\n  docs:\n    enabled: " + strconv.FormatBool(enabled) +
		"\n    embed_model: " + pintest.Model + "\n    dim: " + strconv.Itoa(pintest.Dim) +
		"\n    model_sha256: '" + pin + "'\n    sources:\n      - repo: acme/a\n        paths: [\".\"]\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	configtest.Isolate(t, home)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg, fx
}

// TestDocsSearchUnderPinMismatch pins csl_docs_search when the model file
// changes under a built index: a tool error carrying the pin error, and no
// embed request.
func TestDocsSearchUnderPinMismatch(t *testing.T) {
	srv := pintest.New(t)
	cfg, fx := pinEnv(t, srv, srv.SHA256, true)
	emb := semantic.NewDocsEmbedder(cfg)
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	ix := &semantic.DocsIndexer{
		Dir: dir, Model: emb.Model, ModelSHA256: emb.ModelPin(), Embedder: emb, Prepare: emb.CheckModel,
	}
	ctx := context.Background()
	if _, err := semantic.BuildDocs(ctx, semantic.DocsBuild{
		Indexer: ix, Sources: cfg.DocsSources(), Repos: fx.Repos,
	}); err != nil {
		t.Fatalf("BuildDocs: %v", err)
	}
	in := docsSearchInput{DocsSearchRequest: DocsSearchRequest{Query: "what is the rule"}}
	if _, out, err := handleDocsSearch(ctx, nil, in); err != nil || !out.Available {
		t.Fatalf("csl_docs_search under a match = %+v, %v; want results", out, err)
	}

	other, _ := pintest.WriteBlob(t, filepath.Dir(srv.BlobPath), []byte("swapped\n"))
	srv.SetModelfile(pintest.Modelfile(other))
	before := srv.Embeds()
	_, _, err = handleDocsSearch(ctx, nil, in)
	if err == nil || !strings.Contains(err.Error(), "docs model pin: Ollama serves") {
		t.Fatalf("csl_docs_search = %v, want the pin error", err)
	}
	if srv.Embeds() != before {
		t.Errorf("embed requests went from %d to %d, want none", before, srv.Embeds())
	}
}

// TestIndexInfoDocsModelCheck pins csl_index_info's docs.model_check: the
// check's state while enabled, a manifest that lists a second weight file
// included, and no check, and no Ollama call, while disabled.
func TestIndexInfoDocsModelCheck(t *testing.T) {
	const wrongPin = "1111111111111111111111111111111111111111111111111111111111111111"
	secondWeights := func(t *testing.T, s *pintest.Server) {
		s.SetLayers(t, pintest.WeightLayer(s.SHA256), pintest.WeightLayer(wrongPin))
	}
	tests := []struct {
		name    string
		arrange func(*testing.T, *pintest.Server)
		pin     func(*pintest.Server) string
		state   string
	}{
		{"match", nil, func(s *pintest.Server) string { return s.SHA256 }, semantic.PinMatch},
		{"mismatch", nil, func(*pintest.Server) string { return wrongPin }, semantic.PinMismatch},
		{
			"second weight file", secondWeights,
			func(s *pintest.Server) string { return s.SHA256 }, semantic.PinMismatch,
		},
		{"no pin", nil, func(*pintest.Server) string { return "" }, semantic.PinOff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := pintest.New(t)
			if tt.arrange != nil {
				tt.arrange(t, srv)
			}
			cfg, _ := pinEnv(t, srv, tt.pin(srv), true)
			info := docsIndexSummaryFor(context.Background(), cfg)
			if c := info.ModelCheck; c == nil || c.State != tt.state || c.Seen != srv.SHA256 {
				t.Errorf("model_check = %+v, want state %s seen %s", c, tt.state, srv.SHA256)
			}
		})
	}
	t.Run("disabled", func(t *testing.T) {
		srv := pintest.New(t)
		cfg, _ := pinEnv(t, srv, srv.SHA256, false)
		if info := docsIndexSummaryFor(context.Background(), cfg); info.ModelCheck != nil {
			t.Errorf("model_check = %+v while disabled, want none", info.ModelCheck)
		}
		if srv.Shows() != 0 {
			t.Errorf("Ollama got %d /api/show calls while disabled, want 0", srv.Shows())
		}
	})
}
