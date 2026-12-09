package secretscan

import "testing"

// TestTermSafe: text a terminal draws as written passes byte for byte,
// non-ASCII letters included; a control character, an escape, a format rune
// or invalid UTF-8 comes back quoted. A content line keeps its tabs.
func TestTermSafe(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantPath string // TermSafe
		wantLine string // TermSafeLine
	}{
		{"plain path", "cmd/main.go", "cmd/main.go", "cmd/main.go"},
		{"space", "my notes.md", "my notes.md", "my notes.md"},
		{"non-ASCII letters", "café/é.txt", "café/é.txt", "café/é.txt"},
		{"newline", "a\nb", `"a\nb"`, `"a\nb"`},
		{"carriage return", "a\rb", `"a\rb"`, `"a\rb"`},
		{"tab", "a\tb", `"a\tb"`, "a\tb"},
		{"escape sequence", "a\x1b[2Kb", `"a\x1b[2Kb"`, `"a\x1b[2Kb"`},
		{"C1 control", "a\u009bb", `"a\u009bb"`, `"a\u009bb"`},
		{"bidi override", "a\u202eb", `"a\u202eb"`, `"a\u202eb"`},
		{"invalid UTF-8", "a\xffb", `"a\xffb"`, `"a\xffb"`},
		{"indented line with escape", "\tx\x1b[1A", `"\tx\x1b[1A"`, `"\tx\x1b[1A"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TermSafe(tt.in); got != tt.wantPath {
				t.Errorf("TermSafe(%q) = %q, want %q", tt.in, got, tt.wantPath)
			}
			if got := TermSafeLine(tt.in); got != tt.wantLine {
				t.Errorf("TermSafeLine(%q) = %q, want %q", tt.in, got, tt.wantLine)
			}
		})
	}
}
