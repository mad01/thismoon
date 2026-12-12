package event

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		ev      Event
		wantErr bool
	}{
		{"ok", Event{Source: "deps", Title: "x", Level: "warn"}, false},
		{"empty level ok", Event{Source: "deps", Title: "x"}, false},
		{"missing source", Event{Title: "x"}, true},
		{"blank source", Event{Source: "   ", Title: "x"}, true},
		{"missing title", Event{Source: "deps"}, true},
		{"blank title", Event{Source: "deps", Title: "  "}, true},
		{"bad level", Event{Source: "deps", Title: "x", Level: "fatal"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.ev.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestValidateKindAndKey holds kind and key to their patterns: an event with
// neither is valid, and a value outside the pattern is refused.
func TestValidateKindAndKey(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	tests := []struct {
		name      string
		kind, key string
		wantErr   string // substring of the error; empty means valid
	}{
		{name: "neither"},
		{name: "kind", kind: "demo.hello"},
		{name: "kind with all marks", kind: "0demo_x-y.z"},
		{name: "kind at 64", kind: long(64)},
		{name: "key", key: "k1"},
		{name: "key like a run id", key: "owner.repo.12.pr-merged.abc123"},
		{name: "key at 128", key: long(128)},
		{name: "both", kind: "demo.hello", key: "k1"},
		{name: "kind over 64", kind: long(65), wantErr: "invalid kind"},
		{name: "kind upper case", kind: "Demo.hello", wantErr: "invalid kind"},
		{name: "kind leading dot", kind: ".demo", wantErr: "invalid kind"},
		{name: "kind leading dash", kind: "-demo", wantErr: "invalid kind"},
		{name: "kind space", kind: "demo hello", wantErr: "invalid kind"},
		{name: "kind blank", kind: " ", wantErr: "invalid kind"},
		{name: "key over 128", key: long(129), wantErr: "invalid key"},
		{name: "key slash", key: "a/b", wantErr: "invalid key"},
		{name: "key upper case", key: "K1", wantErr: "invalid key"},
		{name: "key leading underscore", key: "_k", wantErr: "invalid key"},
		{name: "key newline", key: "k1\n", wantErr: "invalid key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := Event{Source: "demo", Title: "x", Kind: tt.kind, Key: tt.key}
			err := ev.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want an error with %q", err, tt.wantErr)
			}
		})
	}
}

func TestNormalizeLevel(t *testing.T) {
	if got := NormalizeLevel(""); got != LevelInfo {
		t.Errorf("NormalizeLevel(\"\") = %q, want %q", got, LevelInfo)
	}
	if got := NormalizeLevel("error"); got != "error" {
		t.Errorf("NormalizeLevel(error) = %q, want error", got)
	}
}

func TestSanitizeSource(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"deps", "deps", false},
		{"MyApp", "myapp", false},
		{"  sandbox watch  ", "sandbox-watch", false},
		{"a//b", "a-b", false},
		{"a---b", "a-b", false},
		{"--lead-trail--", "lead-trail", false},
		{"keep_under-score", "keep_under-score", false},
		{"日本語", "", true},
		{"###", "", true},
		{"", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := SanitizeSource(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("SanitizeSource(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("SanitizeSource(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSanitizeSourceCapsLength(t *testing.T) {
	long := bytes.Repeat([]byte("a"), 200)
	got, err := SanitizeSource(string(long))
	if err != nil {
		t.Fatalf("SanitizeSource long: %v", err)
	}
	if len(got) > maxSourceLen {
		t.Errorf("sanitized length = %d, want <= %d", len(got), maxSourceLen)
	}
}

// zeroReader yields deterministic bytes so IDs differ only by their timestamp.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func TestNewIDOrdering(t *testing.T) {
	r := zeroReader{}
	t1 := time.Date(2026, 6, 29, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Nanosecond)
	id1 := NewID(t1, r)
	id2 := NewID(t2, r)
	if id1 >= id2 {
		t.Errorf("later time should yield lexically greater id: %q >= %q", id1, id2)
	}
	if len(id1) != len(id2) {
		t.Errorf("ids should be fixed width: %d vs %d", len(id1), len(id2))
	}
}

func TestTimeFromID(t *testing.T) {
	stamp := time.Date(2026, 8, 22, 10, 30, 0, 123, time.UTC)
	id := NewID(stamp, strings.NewReader("ab"))

	got, ok := TimeFromID(id)
	if !ok {
		t.Fatalf("TimeFromID(%q) not ok", id)
	}
	if !got.Equal(stamp) {
		t.Errorf("TimeFromID = %v, want %v", got, stamp)
	}

	for _, bad := range []string{"", "short", "not-a-number-prefix-x"} {
		if _, ok := TimeFromID(bad); ok {
			t.Errorf("TimeFromID(%q) ok = true, want false", bad)
		}
	}
}

func TestIsID(t *testing.T) {
	minted := NewID(time.Date(2026, 8, 22, 10, 30, 0, 0, time.UTC), strings.NewReader("\xab\x12"))
	if !IsID(minted) {
		t.Errorf("IsID(%q) = false for a minted id", minted)
	}
	for _, bad := range []string{
		"", "24h", "7d", "2026-08-22T10:30:00Z",
		"0000000000000000000a-ab12", // letter in the digits
		"00000000000000000000_ab12", // wrong separator
		"00000000000000000000-AB12", // NewID mints lowercase hex
		"00000000000000000000-ab1",  // short suffix
	} {
		if IsID(bad) {
			t.Errorf("IsID(%q) = true, want false", bad)
		}
	}
}
