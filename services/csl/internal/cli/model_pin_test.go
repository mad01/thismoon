package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/lexical/lexicaltest"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
)

// wrongPin is a well-formed SHA-256 the stand-in's file never hashes to.
const wrongPin = "1111111111111111111111111111111111111111111111111111111111111111"

// pinTestConfig points csl at the docs fixture with the docs index on, its
// model served by srv, pin as semantic.docs.model_sha256, and acme/a as the
// one source.
func pinTestConfig(t *testing.T, srv *pintest.Server, pin string) {
	t.Helper()
	pinTestConfigFor(t, srv, pin, "acme/a")
}

// pinTestConfigFor is pinTestConfig with repo as the one source, and
// returns the fixture.
func pinTestConfigFor(t *testing.T, srv *pintest.Server, pin, repo string) lexicaltest.DocsFixture {
	t.Helper()
	fx := lexicaltest.Docs(t)
	setupTestConfig(t, "dirs:\n  - "+fx.Dirs+"\nsemantic:\n  ollama_url: "+srv.URL+
		"\n  docs:\n    enabled: true\n    embed_model: "+pintest.Model+
		"\n    dim: "+strconv.Itoa(pintest.Dim)+"\n    model_sha256: '"+pin+"'"+
		"\n    sources:\n      - repo: "+repo+"\n        paths: [\".\"]\n")
	return fx
}

// runDocsBuild runs csl index --docs and returns its stdout and error.
func runDocsBuild(t *testing.T) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := runIndexDocs(indexTestCmd(&out, &errOut), progstatus.NewWriter(nil, "csl"))
	return out.String(), err
}

// docsStores lists the store files in the docs index directory.
func docsStores(t *testing.T) []string {
	t.Helper()
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*.gob"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// TestIndexDocsUnderPin pins csl index --docs under a pin: with the right
// one it embeds and stamps the store; with a wrong one it exits 1 naming
// the pin, before any embed request, and writes no store.
func TestIndexDocsUnderPin(t *testing.T) {
	t.Run("match", func(t *testing.T) {
		srv := pintest.New(t)
		pinTestConfig(t, srv, srv.SHA256)
		out, err := runDocsBuild(t)
		if err != nil {
			t.Fatalf("csl index --docs = %v\n%s", err, out)
		}
		if srv.Embeds() == 0 || len(docsStores(t)) != 1 {
			t.Errorf("embeds %d, stores %v; want the source embedded and stored",
				srv.Embeds(), docsStores(t))
		}
	})
	t.Run("mismatch", func(t *testing.T) {
		srv := pintest.New(t)
		pinTestConfig(t, srv, wrongPin)
		out, err := runDocsBuild(t)
		want := "embedding backend not ready: docs model pin: Ollama serves " + pintest.Model
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Fatalf("csl index --docs = %v, want %q\n%s", err, want, out)
		}
		if srv.Embeds() != 0 || len(docsStores(t)) != 0 {
			t.Errorf("embeds %d, stores %v; want none", srv.Embeds(), docsStores(t))
		}
	})
}

// TestIndexDocsChecksPinWithNothingToEmbed pins the check a pinned csl
// index --docs runs whatever needs embedding: a wrong pin exits 1 when no
// source resolves, and a model file swapped under an up-to-date store exits
// 1 and leaves the store as it was.
func TestIndexDocsChecksPinWithNothingToEmbed(t *testing.T) {
	t.Run("no source resolves", func(t *testing.T) {
		srv := pintest.New(t)
		pinTestConfigFor(t, srv, wrongPin, "acme/missing")
		out, err := runDocsBuild(t)
		want := "embedding backend not ready: docs model pin: Ollama serves " + pintest.Model
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Fatalf("csl index --docs = %v, want %q\n%s", err, want, out)
		}
		if srv.Embeds() != 0 || len(docsStores(t)) != 0 {
			t.Errorf("embeds %d, stores %v; want none", srv.Embeds(), docsStores(t))
		}
	})
	t.Run("model file swapped under an up-to-date store", func(t *testing.T) {
		srv := pintest.New(t)
		pinTestConfig(t, srv, srv.SHA256)
		if out, err := runDocsBuild(t); err != nil {
			t.Fatalf("first csl index --docs = %v\n%s", err, out)
		}
		stores := docsStores(t)
		if len(stores) != 1 {
			t.Fatalf("stores = %v, want one", stores)
		}
		before, err := os.ReadFile(stores[0])
		if err != nil {
			t.Fatal(err)
		}
		embeds := srv.Embeds()
		if err := os.WriteFile(srv.BlobPath, []byte("swapped weights\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		out, err := runDocsBuild(t)
		if err == nil ||
			!strings.Contains(err.Error(), "docs model pin: file "+srv.BlobPath+" hashes to ") {
			t.Fatalf("csl index --docs = %v, want the hash mismatch\n%s", err, out)
		}
		after, readErr := os.ReadFile(stores[0])
		if readErr != nil || string(after) != string(before) || srv.Embeds() != embeds {
			t.Errorf(
				"store changed %v (%v), embeds %d -> %d; want the store as it was and no embed",
				string(after) != string(before),
				readErr,
				embeds,
				srv.Embeds(),
			)
		}
	})
}

// TestSemanticDocsUnderPinMismatch pins csl semantic docs after the model
// file changes under a built index: the query is refused with the pin
// error, so the command exits 1, and no embed request goes out.
func TestSemanticDocsUnderPinMismatch(t *testing.T) {
	srv := pintest.New(t)
	pinTestConfig(t, srv, srv.SHA256)
	if out, err := runDocsBuild(t); err != nil {
		t.Fatalf("csl index --docs = %v\n%s", err, out)
	}
	other, _ := pintest.WriteBlob(t, filepath.Dir(srv.BlobPath), []byte("swapped\n"))
	srv.SetModelfile(pintest.Modelfile(other))
	before := srv.Embeds()

	var out, errOut bytes.Buffer
	err := runSemanticDocs(indexTestCmd(&out, &errOut), []string{"what is the rule"})
	if err == nil || !strings.Contains(err.Error(), "docs model pin: Ollama serves") {
		t.Fatalf("csl semantic docs = %v, want the pin error", err)
	}
	if srv.Embeds() != before {
		t.Errorf("embed requests went from %d to %d, want none", before, srv.Embeds())
	}
}

// TestDocsStatusShowsModelCheck pins the model file lines of csl index
// --docs --status and their JSON, for a match, a mismatch, a manifest that
// lists a second weight file and no pin. A mismatch names its reason, since
// with a second weight file the hash seen is the pin.
func TestDocsStatusShowsModelCheck(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(*testing.T, *pintest.Server)
		pin        func(*pintest.Server) string
		wantLines  []string
		wantState  string
		wantSeenBy string
	}{
		{
			name: "match",
			pin:  func(s *pintest.Server) string { return s.SHA256 },
			wantLines: []string{
				"model file seen: %s (hashed)",
				"model file check: match",
			},
			wantState:  semantic.PinMatch,
			wantSeenBy: semantic.SeenByHash,
		},
		{
			name: "mismatch",
			pin:  func(*pintest.Server) string { return wrongPin },
			wantLines: []string{
				"model file pinned: " + wrongPin,
				"model file seen: %s (name only, not hashed)",
				"model file check: MISMATCH: Ollama serves " + pintest.Model +
					" from file sha256 %s, the pin is " + wrongPin,
			},
			wantState:  semantic.PinMismatch,
			wantSeenBy: semantic.SeenByName,
		},
		{
			name: "second weight file",
			arrange: func(t *testing.T, s *pintest.Server) {
				s.SetLayers(t, pintest.WeightLayer(s.SHA256), pintest.WeightLayer(wrongPin))
			},
			pin: func(s *pintest.Server) string { return s.SHA256 },
			wantLines: []string{
				"model file seen: %s (hashed)",
				"model file check: MISMATCH: the manifest for " + pintest.Model + " at %m" +
					" holds 2 model layers; a pin covers a model of exactly one",
			},
			wantState:  semantic.PinMismatch,
			wantSeenBy: semantic.SeenByHash,
		},
		{
			name: "no pin",
			pin:  func(*pintest.Server) string { return "" },
			wantLines: []string{
				"model file pinned: none",
				"model file seen: %s (name only, not hashed)",
				"model file check: off",
			},
			wantState:  semantic.PinOff,
			wantSeenBy: semantic.SeenByName,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := pintest.New(t)
			if tt.arrange != nil {
				tt.arrange(t, srv)
			}
			pinTestConfig(t, srv, tt.pin(srv))
			t.Cleanup(func() { indexJSONFlag = false })

			var out, errOut bytes.Buffer
			if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
				t.Fatalf("printDocsStatus: %v", err)
			}
			for _, line := range tt.wantLines {
				line = strings.NewReplacer("%s", srv.SHA256, "%m", srv.ManifestPath).Replace(line)
				if !strings.Contains(out.String(), line+"\n") {
					t.Errorf("status lacks %q:\n%s", line, out.String())
				}
			}
			if !strings.Contains(out.String(), "PIN") {
				t.Errorf("status table has no PIN column:\n%s", out.String())
			}

			indexJSONFlag = true
			out.Reset()
			if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
				t.Fatalf("printDocsStatus --json: %v", err)
			}
			var got docsStatusJSON
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("decode %q: %v", out.String(), err)
			}
			c := got.ModelCheck
			if c == nil || c.State != tt.wantState || c.Seen != srv.SHA256 ||
				c.SeenBy != tt.wantSeenBy || c.Pinned != tt.pin(srv) {
				t.Errorf("model_check = %+v, want state %s seen %s by %s",
					c, tt.wantState, srv.SHA256, tt.wantSeenBy)
			}
		})
	}
}

// TestDocsStatusPinColumn pins the PIN column after a build under a pin:
// the start of the store's stamp.
func TestDocsStatusPinColumn(t *testing.T) {
	srv := pintest.New(t)
	pinTestConfig(t, srv, srv.SHA256)
	if out, err := runDocsBuild(t); err != nil {
		t.Fatalf("csl index --docs = %v\n%s", err, out)
	}
	var out, errOut bytes.Buffer
	if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
		t.Fatalf("printDocsStatus: %v", err)
	}
	row := ""
	for line := range strings.SplitSeq(out.String(), "\n") {
		if strings.HasPrefix(line, "acme/a ") {
			row = line
		}
	}
	if fields := strings.Fields(row); len(fields) < 7 || fields[1] != "yes" ||
		fields[5] != srv.SHA256[:pinShortLen] {
		t.Errorf("source row = %q, want built with pin %s", row, srv.SHA256[:pinShortLen])
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(docsStores(t)[0]), "model-file.json")); err != nil {
		t.Errorf("hash cache: %v, want it beside the stores", err)
	}
}
