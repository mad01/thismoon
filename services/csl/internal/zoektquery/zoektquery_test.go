package zoektquery_test

import (
	"regexp"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/zoektquery"
)

// TestLiteral pins the quoting a string needs to stay one zoekt atom: regexp
// metacharacters escaped, and the bytes zoekt's parser splits or quotes on
// written as \x escapes.
func TestLiteral(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"a plain path is unchanged", "docs/adr", "docs/adr"},
		{"regexp metacharacters are escaped", "a.b(c)", `a\.b\(c\)`},
		{"a space becomes an escape", "team notes", `team\x20notes`},
		{"a double quote becomes an escape", `say "hi"`, `say\x20\x22hi\x22`},
		{"a tab becomes an escape", "tab\there", `tab\x09here`},
		{"a delete byte becomes an escape", "a\x7fb", `a\x7fb`},
		{"an empty string stays empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := zoektquery.Literal(tt.in); got != tt.want {
				t.Errorf("Literal(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestLiteralMatchesOnlyItself: the quoted form, read as a regexp, matches
// the string it was made from and not a near miss.
func TestLiteralMatchesOnlyItself(t *testing.T) {
	tests := []struct{ name, in, other string }{
		{"a dot is not a wildcard", "acme/a.b", "acme/axb"},
		{"a space is kept", "team notes", "teamnotes"},
		{"a plus is not a repeat", "c++", "ccc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			re := regexp.MustCompile("^" + zoektquery.Literal(tt.in) + "$")
			if !re.MatchString(tt.in) {
				t.Errorf("Literal(%q) does not match its own string", tt.in)
			}
			if re.MatchString(tt.other) {
				t.Errorf("Literal(%q) matches %q, want no match", tt.in, tt.other)
			}
		})
	}
}
