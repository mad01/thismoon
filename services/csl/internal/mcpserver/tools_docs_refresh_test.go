package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// refreshEnv builds the docs index for the docs fixture's acme/a, served by
// a keyword-ranking Ollama stand-in under pin ("" for none), and returns the
// stand-in and acme/a's checkout. HOME and the XDG dirs sit in a temp folder.
func refreshEnv(t *testing.T, pin func(*pintest.Server) string) (*pintest.Server, string) {
	t.Helper()
	srv := pintest.New(t)
	srv.SetVectors(pintest.Keywords("docsmarker", "rollback", "canary"))
	cfg, fx := pinEnv(t, srv, pin(srv), true)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(os.Getenv("HOME"), ".cache"))
	emb := semantic.NewDocsEmbedder(cfg)
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	ix := &semantic.DocsIndexer{
		Dir: dir, Model: emb.Model, ModelSHA256: emb.ModelPin(), Embedder: emb, Prepare: emb.CheckModel,
	}
	if _, err := semantic.BuildDocs(context.Background(), semantic.DocsBuild{
		Indexer: ix, Sources: cfg.DocsSources(), Repos: fx.Repos,
	}); err != nil {
		t.Fatalf("BuildDocs: %v", err)
	}
	return srv, fx.Repos[0].Path
}

func noPin(*pintest.Server) string { return "" }

// docsStore is acme/a's store file.
func docsStore(t *testing.T) string {
	t.Helper()
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	return semantic.StorePathForRepo(dir, finder.Repo{Name: "acme/a"})
}

func readStore(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(docsStore(t))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// writeNote writes body to root/rel, making its folders.
func writeNote(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// stageAll stages every change under root, so git tracks new files.
func stageAll(t *testing.T, root string) {
	t.Helper()
	if out, err := exec.Command("git", "-C", root, "add", "-A", ".").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
}

func docsSearch(t *testing.T, query string) DocsSearchOutput {
	t.Helper()
	in := docsSearchInput{DocsSearchRequest: DocsSearchRequest{Query: query}}
	_, out, err := handleDocsSearch(context.Background(), nil, in)
	if err != nil {
		t.Fatalf("csl_docs_search: %v", err)
	}
	return out
}

// TestDocsSearchEmbedsChangedNote: csl_docs_search embeds a note edited
// since the build before it ranks, so the new text ranks and the store on
// disk holds it; a second search, with nothing changed, embeds the query
// alone.
func TestDocsSearchEmbedsChangedNote(t *testing.T) {
	srv, root := refreshEnv(t, noPin)
	body := "# Intro\n\nRollback plan, rollback steps.\n"
	writeNote(t, root, "docs/guide/intro.md", body)

	out := docsSearch(t, "rollback")
	if len(out.Files) == 0 || out.Files[0].Path != "docs/guide/intro.md" || out.Note != "" {
		t.Fatalf("csl_docs_search = %+v, want docs/guide/intro.md first and no note", out)
	}
	store, err := semantic.LoadStore(docsStore(t))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	if got := store.Files()["docs/guide/intro.md"]; got != hex.EncodeToString(sum[:]) {
		t.Errorf("stored hash = %s, want the edited text's", got)
	}

	before := srv.Embeds()
	docsSearch(t, "rollback")
	if got := srv.Embeds() - before; got != 1 {
		t.Errorf("a search with nothing changed sent %d embed requests, want 1 (the query)", got)
	}
}

// TestDocsSearchNotesChangedFiles: with the sync lock held, or more files
// changed than a search embeds, csl_docs_search answers with one note
// giving the count and the command, and leaves the store file byte for
// byte. Over the cap it embeds the query alone; with the lock held it
// embeds the changed note first and answers from it without saving it.
func TestDocsSearchNotesChangedFiles(t *testing.T) {
	tests := []struct {
		name       string
		edits      int
		hold       bool
		wantEmbeds int
	}{
		{name: "lock held", edits: 1, hold: true, wantEmbeds: 2},
		{name: "over the cap", edits: semantic.DocsRefreshMaxFiles + 1, wantEmbeds: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, root := refreshEnv(t, noPin)
			for i := range tt.edits {
				writeNote(t, root, fmt.Sprintf("notes/n%d.md", i), "# N\n\nRollback.\n")
			}
			stageAll(t, root)
			if tt.hold {
				indexDir, err := search.DefaultIndexDir()
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := syncer.Lock(indexDir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(unlock)
			}
			before, embeds := readStore(t), srv.Embeds()

			out := docsSearch(t, "docsmarker")
			want := fmt.Sprintf("%d file(s) changed since the build: run csl index --docs", tt.edits)
			if !out.Available || len(out.Files) == 0 || out.Note != want {
				t.Errorf("csl_docs_search = %+v, want results and the note %q", out, want)
			}
			if string(readStore(t)) != string(before) {
				t.Error("store file changed, want it as built")
			}
			if got := srv.Embeds() - embeds; got != tt.wantEmbeds {
				t.Errorf("embed requests = %d, want %d", got, tt.wantEmbeds)
			}
		})
	}
}

// TestDocsSearchPinMismatchLeavesStore: with the model file swapped under a
// pinned index and a note changed, the search fails on the query's pin
// check as before, sends nothing to embed and leaves the store as built.
func TestDocsSearchPinMismatchLeavesStore(t *testing.T) {
	srv, root := refreshEnv(t, func(s *pintest.Server) string { return s.SHA256 })
	writeNote(t, root, "docs/guide/intro.md", "# Intro\n\nRollback.\n")
	other, _ := pintest.WriteBlob(t, filepath.Dir(srv.BlobPath), []byte("swapped\n"))
	srv.SetModelfile(pintest.Modelfile(other))
	before, embeds := readStore(t), srv.Embeds()

	in := docsSearchInput{DocsSearchRequest: DocsSearchRequest{Query: "rollback"}}
	_, _, err := handleDocsSearch(context.Background(), nil, in)
	if err == nil || !strings.Contains(err.Error(), "docs model pin: Ollama serves") {
		t.Fatalf("csl_docs_search = %v, want the pin error", err)
	}
	if string(readStore(t)) != string(before) || srv.Embeds() != embeds {
		t.Errorf("store changed %v, embeds %d -> %d; want the store as built and no embed",
			string(readStore(t)) != string(before), embeds, srv.Embeds())
	}
}

// TestDocsSearchConcurrentEmbedsOnce: two searches at once in one server
// embed each changed note once, and both answer from the fresh store.
func TestDocsSearchConcurrentEmbedsOnce(t *testing.T) {
	srv, root := refreshEnv(t, noPin)
	writeNote(t, root, "docs/guide/intro.md", "# Intro\n\nRollback plan.\n")
	writeNote(t, root, "README.md", "# Readme\n\nCanary first.\n")
	built := len(srv.Inputs())

	var wg sync.WaitGroup
	outs := make([]DocsSearchOutput, 2)
	errs := make([]error, 2)
	for i := range outs {
		wg.Go(func() {
			in := docsSearchInput{DocsSearchRequest: DocsSearchRequest{Query: "docsmarker"}}
			_, outs[i], errs[i] = handleDocsSearch(context.Background(), nil, in)
		})
	}
	wg.Wait()
	for i := range outs {
		if errs[i] != nil || outs[i].Note != "" || len(outs[i].Files) == 0 {
			t.Errorf("search %d = %+v, %v; want results and no note", i, outs[i], errs[i])
		}
	}
	counts := map[string]int{}
	for _, text := range srv.Inputs()[built:] {
		for _, word := range []string{"Rollback plan", "Canary first"} {
			if strings.Contains(text, word) {
				counts[word]++
			}
		}
	}
	if counts["Rollback plan"] != 1 || counts["Canary first"] != 1 {
		t.Errorf("embedded %v, want each changed note once", counts)
	}
}

// TestIndexInfoDocsChanged: csl_index_info's docs block names the built
// source with a changed note and the count.
func TestIndexInfoDocsChanged(t *testing.T) {
	_, root := refreshEnv(t, noPin)
	cfgInfo := func() *docsIndexInfo {
		t.Helper()
		info := docsIndexSummary(context.Background())
		if info == nil {
			t.Fatal("no docs block")
		}
		return info
	}
	if got := cfgInfo().Changed; len(got) != 0 {
		t.Errorf("changed right after a build = %+v, want none", got)
	}
	writeNote(t, root, "docs/guide/intro.md", "# Intro\n\nRollback.\n")
	got := cfgInfo().Changed
	if len(got) != 1 || got[0].Repo != "acme/a" || got[0].Files != 1 {
		t.Errorf("changed = %+v, want acme/a with 1 file", got)
	}
}
