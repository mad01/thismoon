package config

import (
	"strconv"
	"strings"
	"testing"
)

// TestCheckPathspecs: a guard pathspec git takes without an error but can
// never match is rejected, and one git matches with is accepted, including
// the bracket forms path.Match refuses. Each case was checked against
// git ls-files.
func TestCheckPathspecs(t *testing.T) {
	tests := []struct {
		pattern string
		want    string // "" when the pattern is valid
	}{
		{"*.go", ""},
		{"src/", ""},
		{"[]a]*", ""},
		{"[-a]*", ""},
		{"[a-]*", ""},
		{"[!a]*", ""},
		{"[^a]*", ""},
		{"[[:alpha:]]*", ""},
		{"[[:]*", ""},
		{"[[:a]*", ""},
		{`[\]-a]*`, ""},
		{`\[x`, ""},
		{":(literal)[x", ""},
		{":(glob)**/*.go", ""},
		{":!*.md", ""},
		{"*.go[", "unclosed '['"},
		{"[bad", "unclosed '['"},
		{"[!]", "unclosed '['"},
		{`[a-\]*`, "unclosed '['"},
		{"[[:alpha:]", "unclosed '['"},
		{"[[:alpha:", "unclosed '['"},
		{"[[:bogus:]]*", "unknown class [:bogus:]"},
		{`src\`, `trailing '\'`},
		{`[a\`, "unclosed '['"},
		{":(glob)*.go[", "unclosed '['"},
		{":!*.md[", "unclosed '['"},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			err := checkPathspecs([]string{"*.go", tt.pattern})
			if tt.want == "" {
				if err != nil {
					t.Errorf("checkPathspecs(%q) = %v, want nil", tt.pattern, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkPathspecs(%q) = nil, want an error", tt.pattern)
			}
			for _, want := range []string{strconv.Quote(tt.pattern), tt.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to contain %q", err, want)
				}
			}
		})
	}
}
