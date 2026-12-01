package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/mcptest"
	"github.com/mad01/thismoon/kit/progstatus"
	"github.com/mad01/thismoon/services/csl/internal/mcpserver"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
)

// docsDisabledLine is the start of the line every docs command prints while
// the docs index is off.
const docsDisabledLine = "docs index is disabled: set semantic.docs.enabled: true"

// refusingOllama returns the URL of an Ollama stand-in that fails the test
// on any request, for runs that must never reach the embedding model.
func refusingOllama(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("docs index is off, yet Ollama got %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected call", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// docsOffConfigs are config bodies with the docs index off, keyed by what
// they show: a source list without the switch, and no docs block at all.
func docsOffConfigs(ollamaURL string) map[string]string {
	return map[string]string{
		"sources without enabled": "semantic:\n  ollama_url: " + ollamaURL +
			"\n  docs:\n    sources:\n      - repo: acme/a\n        paths: [\".\"]\n",
		"no docs block": "semantic:\n  ollama_url: " + ollamaURL + "\n",
	}
}

// writeLeftoverStore puts a docs store file no source names into the docs
// index directory, the file a prune would remove, and returns its path.
func writeLeftoverStore(t *testing.T) string {
	t.Helper()
	dir, err := semantic.DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "leftover.gob")
	if err := os.WriteFile(path, []byte("store"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestIndexDocsDisabledTouchesNothing pins `csl index --docs` with the docs
// index off: one line saying how to turn it on, exit 0, no model call, and
// every store on disk left where it was.
func TestIndexDocsDisabledTouchesNothing(t *testing.T) {
	for name, body := range docsOffConfigs(refusingOllama(t)) {
		t.Run(name, func(t *testing.T) {
			setupTestConfig(t, body)
			store := writeLeftoverStore(t)

			var out, errOut bytes.Buffer
			err := runIndexDocs(indexTestCmd(&out, &errOut), progstatus.NewWriter(nil, "csl"))
			if err != nil {
				t.Fatalf("runIndexDocs: %v", err)
			}
			if !strings.HasPrefix(out.String(), docsDisabledLine) ||
				strings.Count(out.String(), "\n") != 1 {
				t.Errorf("stdout = %q, want the one disabled line", out.String())
			}
			if _, err := os.Stat(store); err != nil {
				t.Errorf("store left on disk: %v, want it kept while the docs index is off", err)
			}
		})
	}
}

// TestSemanticDocsDisabledFails pins `csl semantic docs` with the docs
// index off: the same line, as an error, so the command exits non-zero.
func TestSemanticDocsDisabledFails(t *testing.T) {
	for name, body := range docsOffConfigs(refusingOllama(t)) {
		t.Run(name, func(t *testing.T) {
			setupTestConfig(t, body)
			var out, errOut bytes.Buffer
			err := runSemanticDocs(indexTestCmd(&out, &errOut), []string{"what is our retry rule"})
			if err == nil || !strings.HasPrefix(err.Error(), docsDisabledLine) {
				t.Fatalf("err = %v, want the disabled line", err)
			}
		})
	}
}

// TestDocsStatusDisabled pins `csl index --docs --status` with the docs
// index off: it says disabled and still lists the configured sources, in
// text and in JSON.
func TestDocsStatusDisabled(t *testing.T) {
	setupTestConfig(t, docsOffConfigs(refusingOllama(t))["sources without enabled"])

	var out, errOut bytes.Buffer
	if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
		t.Fatalf("printDocsStatus: %v", err)
	}
	text := out.String()
	if !strings.HasPrefix(text, docsDisabledLine) || !strings.Contains(text, "source: acme/a") {
		t.Errorf("status = %q, want the disabled line and the source acme/a", text)
	}

	indexJSONFlag = true
	t.Cleanup(func() { indexJSONFlag = false })
	out.Reset()
	if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
		t.Fatalf("printDocsStatus --json: %v", err)
	}
	var got docsStatusJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	if got.Enabled || !strings.HasPrefix(got.Note, docsDisabledLine) ||
		len(got.Sources) != 1 || got.Sources[0].Repo != "acme/a" {
		t.Errorf("status JSON = %+v, want disabled with source acme/a", got)
	}
}

// TestMCPOptionsFollowDocsSwitch pins the MCP gate on the config switch:
// csl_docs_search is registered with semantic.docs.enabled on and a source
// listed, and with a source listed alone it is not.
func TestMCPOptionsFollowDocsSwitch(t *testing.T) {
	tests := []struct {
		name, body string
		want       bool
	}{
		{
			"sources without enabled",
			"semantic:\n  docs:\n    sources:\n      - repo: acme/a\n        paths: [\".\"]\n",
			false,
		},
		{
			"enabled false",
			"semantic:\n  docs:\n    enabled: false\n    sources:\n      - repo: acme/a\n        paths: [\".\"]\n",
			false,
		},
		{
			"enabled with a source",
			"semantic:\n  docs:\n    enabled: true\n    sources:\n      - repo: acme/a\n        paths: [\".\"]\n",
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tt.body), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadFrom(path)
			if err != nil {
				t.Fatalf("LoadFrom: %v", err)
			}
			opts := mcpOptions(cfg, nil)
			if opts.DocsEnabled != tt.want {
				t.Errorf("DocsEnabled = %v, want %v", opts.DocsEnabled, tt.want)
			}
			var names []string
			for _, tool := range mcptest.ListTools(t, mcpserver.New("test", opts)) {
				names = append(names, tool.Name)
			}
			if got := slices.Contains(names, "csl_docs_search"); got != tt.want {
				t.Errorf("csl_docs_search registered = %v, want %v", got, tt.want)
			}
		})
	}
	if mcpOptions(nil, errors.New("bad config")).DocsEnabled {
		t.Error("an unloadable config turns the docs tool on, want off")
	}
}
