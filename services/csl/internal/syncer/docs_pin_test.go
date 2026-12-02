package syncer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
)

// wrongPin is a well-formed SHA-256 the stand-in's file never hashes to.
const wrongPin = "1111111111111111111111111111111111111111111111111111111111111111"

// pinSyncConfig is a config with the docs index on over sources, its model
// served by srv under pin.
func pinSyncConfig(srv *pintest.Server, pin string, sources []config.DocsSource) *config.Config {
	cfg := &config.Config{}
	cfg.Semantic.OllamaURL = srv.URL
	cfg.Semantic.Docs = config.DocsConfig{
		Enabled:     true,
		EmbedModel:  pintest.Model,
		Dim:         pintest.Dim,
		ModelSHA256: pin,
		Sources:     sources,
	}
	return cfg
}

// docsStores lists the store files in the docs index directory.
func docsStores(t *testing.T) []string {
	t.Helper()
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	stores, err := filepath.Glob(filepath.Join(dir, "*.gob"))
	if err != nil {
		t.Fatal(err)
	}
	return stores
}

// TestDocsSyncSkipsOnPinMismatch pins the sync pass under a pin that does
// not match: one "docs: skipped" line naming the pin, no embed request, no
// store written, and no error to end the sync. It holds when no source
// resolves too, since a pinned pass checks whatever needs embedding.
func TestDocsSyncSkipsOnPinMismatch(t *testing.T) {
	fx := lexicaltest.Docs(t)
	for name, sources := range map[string][]config.DocsSource{
		"sources to embed":   fx.Sources,
		"no source resolves": {{Repo: "acme/missing", Paths: []string{"."}}},
	} {
		t.Run(name, func(t *testing.T) {
			isolateState(t)
			srv := pintest.New(t)
			var out bytes.Buffer
			runDocsSync(context.Background(), &out, pinSyncConfig(srv, wrongPin, sources), fx.Repos)

			want := "docs: skipped (embedding backend not ready: docs model pin: Ollama serves " +
				pintest.Model
			if !strings.HasPrefix(out.String(), want) || strings.Count(out.String(), "\n") != 1 {
				t.Errorf("sync output = %q, want one line starting %q", out.String(), want)
			}
			if srv.Embeds() != 0 {
				t.Errorf("embed requests = %d, want 0", srv.Embeds())
			}
			if stores := docsStores(t); len(stores) != 0 {
				t.Errorf("stores written = %v, want none", stores)
			}
		})
	}
}

// TestDocsSyncChecksPinOverUpToDateStores pins a model file swapped under
// stores that need no embedding: the pass prints one "docs: skipped" line
// with the hash mismatch and leaves every store as it was.
func TestDocsSyncChecksPinOverUpToDateStores(t *testing.T) {
	isolateState(t)
	srv := pintest.New(t)
	fx := lexicaltest.Docs(t)
	cfg := pinSyncConfig(srv, srv.SHA256, fx.Sources)
	var out bytes.Buffer
	runDocsSync(context.Background(), &out, cfg, fx.Repos)
	stores := docsStores(t)
	if len(stores) == 0 || strings.Contains(out.String(), "skipped (") {
		t.Fatalf("first sync built %v:\n%s", stores, out.String())
	}
	before := storeBytes(t, stores)
	if err := os.WriteFile(srv.BlobPath, []byte("swapped weights\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	embeds := srv.Embeds()

	out.Reset()
	runDocsSync(context.Background(), &out, cfg, fx.Repos)
	want := "docs: skipped (embedding backend not ready: docs model pin: file " + srv.BlobPath +
		" hashes to "
	if !strings.HasPrefix(out.String(), want) || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("sync output = %q, want one line starting %q", out.String(), want)
	}
	if after := storeBytes(t, stores); after != before || srv.Embeds() != embeds {
		t.Errorf("stores changed %v, embeds %d -> %d; want them as they were and no embed",
			after != before, embeds, srv.Embeds())
	}
}

// storeBytes joins the bytes of the files at paths, in order.
func storeBytes(t *testing.T, paths []string) string {
	t.Helper()
	var all strings.Builder
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(data)
	}
	return all.String()
}
