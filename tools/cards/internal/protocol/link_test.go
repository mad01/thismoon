package protocol

import (
	"errors"
	"strings"
	"testing"
)

// spanLink decodes a card whose one line is one span with link as sent, and
// returns the link Decode kept.
func spanLink(t *testing.T, link string) (string, error) {
	t.Helper()
	line := `{"type":"card","id":"a","lines":[[{"text":"x","link":` + link + `}]]}`
	m, err := Decode([]byte(line))
	if err != nil {
		return "", err
	}
	return m.(Card).Lines[0][0].Link, nil
}

func TestDecodeSpanLink(t *testing.T) {
	cases := []struct {
		name string
		link string // as JSON
		want string
	}{
		{"https", `"https://example.com/pull/1?a=b#c"`, "https://example.com/pull/1?a=b#c"},
		{"http", `"http://example.com"`, "http://example.com"},
		{"a semicolon stays", `"https://example.com/a;b"`, "https://example.com/a;b"},
		{"empty is no link", `""`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := spanLink(t, tc.link)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if got != tc.want {
				t.Errorf("link = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDecodeSpanWithoutALinkHasNone(t *testing.T) {
	m, err := Decode([]byte(`{"type":"header","text":[{"text":"x"}]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if link := m.(Header).Text[0].Link; link != "" {
		t.Errorf("link = %q, want none", link)
	}
}

func TestDecodeRejectsALinkThatIsNotHTTP(t *testing.T) {
	cases := []struct {
		name string
		link string // as JSON
	}{
		{"file", `"file:///etc/passwd"`},
		{"javascript", `"javascript:alert(1)"`},
		{"mailto", `"mailto:a@example.com"`},
		{"no scheme", `"example.com/a"`},
		{"no host", `"https:///a"`},
		{"scheme only", `"https://"`},
		{"not a URL", `"https://exa mple.com/%zz"`},
		{"a control character before the scheme", `"\u001bhttps://example.com"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := spanLink(t, tc.link)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			if want := "line 1: span 1: link:"; !strings.Contains(err.Error(), want) {
				t.Errorf("err = %q, want it to name %q", err, want)
			}
		})
	}
}

// A link goes to the terminal inside an escape sequence, so no control
// character may come through in it: one would end the sequence and start
// another (docs/adr/0059).
func TestDecodeLinkHoldsNoControlCharacters(t *testing.T) {
	for _, ctl := range []string{`\u001b`, `\u0007`, `\u009c`, `\u009d`, `\n`, `\u0000`, `\u007f`} {
		got, err := spanLink(t, `"https://example.com/a`+ctl+`]8;;https://evil.example"`)
		if err != nil {
			continue // a rejected link is not drawn at all
		}
		if strings.ContainsFunc(
			got,
			func(r rune) bool { return r < 0x20 || r >= 0x7f && r < 0xa0 },
		) {
			t.Errorf("link with %s kept a control character: %q", ctl, got)
		}
	}
}
