package selfcheck

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
)

// pinConfig is a config body with the docs index switched by enabled and
// its model served by srv under pin.
func pinConfig(srv *pintest.Server, pin string, enabled bool) string {
	return "semantic:\n  ollama_url: " + srv.URL +
		"\n  docs:\n    enabled: " + strconv.FormatBool(enabled) +
		"\n    embed_model: " + pintest.Model + "\n    dim: " + strconv.Itoa(pintest.Dim) +
		"\n    model_sha256: '" + pin + "'\n    sources:\n      - repo: acme/a\n        paths: [\".\"]\n"
}

// TestDocsModelPin covers docs-model-pin in each state: disabled and no pin
// pass with a note, a match passes with the file's hash as its note, a
// mismatch fails naming both hashes, and a manifest that lists a second
// weight file fails naming it.
func TestDocsModelPin(t *testing.T) {
	const wrongPin = "1111111111111111111111111111111111111111111111111111111111111111"
	tests := []struct {
		name      string
		arrange   func(*testing.T, *pintest.Server)
		pin       func(*pintest.Server) string
		enabled   bool
		wantSkip  bool
		want      func(*pintest.Server) string
		wantShows bool
	}{
		{
			name:     "disabled",
			pin:      func(s *pintest.Server) string { return s.SHA256 },
			wantSkip: true,
			want: func(*pintest.Server) string {
				return "docs index is disabled; no model file to check"
			},
		},
		{
			name:     "no pin",
			pin:      func(*pintest.Server) string { return "" },
			enabled:  true,
			wantSkip: true,
			want: func(s *pintest.Server) string {
				return "no pin set (semantic.docs.model_sha256); Ollama serves " + pintest.Model +
					" from file sha256 " + s.SHA256 + ", not hashed"
			},
			wantShows: true,
		},
		{
			name:     "match",
			pin:      func(s *pintest.Server) string { return s.SHA256 },
			enabled:  true,
			wantSkip: true,
			want: func(s *pintest.Server) string {
				return "file sha256 " + s.SHA256 + " matches the pin"
			},
			wantShows: true,
		},
		{
			name:    "mismatch",
			pin:     func(*pintest.Server) string { return wrongPin },
			enabled: true,
			want: func(s *pintest.Server) string {
				return "Ollama serves " + pintest.Model + " from file sha256 " + s.SHA256 +
					", the pin is " + wrongPin
			},
			wantShows: true,
		},
		{
			name: "second weight file",
			arrange: func(t *testing.T, s *pintest.Server) {
				s.SetLayers(t, pintest.WeightLayer(s.SHA256), pintest.WeightLayer(wrongPin))
			},
			pin:     func(s *pintest.Server) string { return s.SHA256 },
			enabled: true,
			want: func(s *pintest.Server) string {
				return "the manifest for " + pintest.Model + " at " + s.ManifestPath +
					" holds 2 model layers; a pin covers a model of exactly one"
			},
			wantShows: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := pintest.New(t)
			if tt.arrange != nil {
				tt.arrange(t, srv)
			}
			configureCSL(t, pinConfig(srv, tt.pin(srv), tt.enabled))
			err := docsModelPin(newShared()).Run(context.Background())
			if err == nil {
				t.Fatal("docs-model-pin passed silently, want a note or a failure")
			}
			if isSkip(err) != tt.wantSkip || err.Error() != tt.want(srv) {
				t.Errorf("docs-model-pin = %q (skip %v), want %q (skip %v)",
					err, isSkip(err), tt.want(srv), tt.wantSkip)
			}
			if (srv.Shows() > 0) != tt.wantShows {
				t.Errorf("/api/show calls = %d, want any: %v", srv.Shows(), tt.wantShows)
			}
			if srv.Embeds() != 0 {
				t.Errorf("embed requests = %d, want 0", srv.Embeds())
			}
		})
	}
}

// TestDocsModelPinNamesPublishedFile pins the note that a pin is the file
// csl publishes for the default model.
func TestDocsModelPinNamesPublishedFile(t *testing.T) {
	if got := withPublishedNote("x", "06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439"); !strings.Contains(
		got,
		"the file csl publishes for qwen3-embedding:0.6b",
	) {
		t.Errorf("note = %q, want it to name the published file", got)
	}
	if got := withPublishedNote("x", "1111"); got != "x" {
		t.Errorf("note = %q, want no addition", got)
	}
}
