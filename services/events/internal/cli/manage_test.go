package cli

import (
	"bytes"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/cobratest"
	"github.com/mad01/thismoon/services/events/internal/event"
	"github.com/mad01/thismoon/services/events/internal/server"
	"github.com/mad01/thismoon/services/events/internal/store"
)

// TestEmitKindKeyAndListKind runs `events emit` and `events list` against a
// real serve handler: an emit with a kind and a key, a repeat of that source
// and key, an emit with no kind, and a list filtered by kind. A repeat exits
// 0, prints the held event's id and says on stderr that it was held.
func TestEmitKindKeyAndListKind(t *testing.T) {
	st, err := store.New(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(st, buildinfo.Info{}).Handler())
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port := u.Port()

	emit := []string{"emit", "--port", port, "--source", "demo", "--kind", "demo.hello"}
	firstID, firstNote, err := runEvents(t, append(emit, "--key", "k1", "--title", "hello")...)
	if err != nil {
		t.Fatalf("emit: %v", err)
	}
	if firstID == "" || firstNote != "" {
		t.Fatalf("emit printed id %q, stderr %q; want an id and no note", firstID, firstNote)
	}

	againID, againNote, err := runEvents(t, append(emit, "--key", "k1", "--title", "again")...)
	if err != nil {
		t.Fatalf("repeat emit: %v, want exit 0", err)
	}
	if againID != firstID {
		t.Errorf("repeat emit printed id %q, want the held %q", againID, firstID)
	}
	if !strings.Contains(againNote, "already held") {
		t.Errorf("repeat emit stderr %q, want it to say the event was already held", againNote)
	}

	_, _, err = runEvents(t, "emit", "--port", port, "--source", "demo", "--title", "no kind")
	if err != nil {
		t.Fatalf("emit without kind: %v", err)
	}
	_, _, err = runEvents(t,
		"emit", "--port", port, "--source", "demo", "--kind", "Demo", "--title", "bad")
	if err == nil || !strings.Contains(err.Error(), "kind") {
		t.Errorf("emit --kind Demo: error %v, want serve's message naming the kind", err)
	}

	list, _, err := runEvents(t, "list", "--port", port, "--kind", "demo.hello")
	if err != nil {
		t.Fatalf("list --kind: %v", err)
	}
	if !strings.Contains(list, "hello") {
		t.Errorf("list --kind output %q lacks the kind's event", list)
	}
	for _, w := range []string{"again", "no kind", "bad"} {
		if strings.Contains(list, w) {
			t.Errorf("list --kind output %q carries %q", list, w)
		}
	}
}

// runEvents runs one events command with fresh flags and returns its
// trimmed stdout and stderr.
func runEvents(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cobratest.ResetFlags(t, rootCmd)
	var out, errOut bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})
	rootCmd.SetArgs(args)
	err = rootCmd.Execute()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errOut.String()), err
}

// TestListWindowFlags runs `events list` against a real serve handler: one
// event two days old and one an hour old, so --since and --after-id each
// have something to drop, and a bad value surfaces serve's 400 message.
func TestListWindowFlags(t *testing.T) {
	clock := time.Now().UTC().Add(-48 * time.Hour)
	st, err := store.New(t.TempDir(), store.Options{Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := st.Append(event.Event{Source: "deps", Title: "old scan"})
	if err != nil {
		t.Fatal(err)
	}
	clock = time.Now().UTC().Add(-time.Hour)
	recent, _, err := st.Append(event.Event{Source: "deps", Title: "recent scan"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(st, buildinfo.Info{}).Handler())
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		args    []string
		want    []string // substrings the output must carry
		notWant []string
		wantErr []string // substrings the error must carry
	}{
		{
			name:    "since span",
			args:    []string{"--since", "24h"},
			want:    []string{"recent scan"},
			notWant: []string{"old scan"},
		},
		{
			name:    "after id",
			args:    []string{"--after-id", old.ID},
			want:    []string{"recent scan"},
			notWant: []string{"old scan"},
		},
		{
			name: "after newest id",
			args: []string{"--after-id", recent.ID},
			want: []string{"no events"},
		},
		{
			name:    "bad since",
			args:    []string{"--since", "yesterday"},
			wantErr: []string{"since must be", "after_id"},
		},
		{
			name:    "bad after id",
			args:    []string{"--after-id", "24h"},
			wantErr: []string{"after_id must be", "since=24h"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cobratest.ResetFlags(t, rootCmd)
			var out bytes.Buffer
			rootCmd.SetOut(&out)
			rootCmd.SetArgs(append([]string{"list", "--port", u.Port()}, tc.args...))
			err := rootCmd.Execute()
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("list %v succeeded with %q; want an error", tc.args, out.String())
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not mention %q", err, w)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("list %v: %v", tc.args, err)
			}
			for _, w := range tc.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("list %v output %q lacks %q", tc.args, out.String(), w)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(out.String(), w) {
					t.Errorf("list %v output %q carries %q", tc.args, out.String(), w)
				}
			}
		})
	}
}
