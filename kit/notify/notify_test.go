package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBaseURL(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want string
	}{
		{name: "unset falls back", want: DefaultBaseURL},
		{name: "env wins", env: "http://events.this", want: "http://events.this"},
		{name: "empty falls back", env: "", want: DefaultBaseURL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EVENTS_BASE_URL", tc.env)
			if got := BaseURL(); got != tc.want {
				t.Errorf("BaseURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPost(t *testing.T) {
	type received struct {
		path        string
		contentType string
		body        []byte
	}
	got := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- received{path: r.URL.Path, contentType: r.Header.Get("Content-Type"), body: body}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	ev := Event{
		Source:  "belt",
		Level:   "warn",
		Title:   "guard denied a command",
		Message: "git push origin main",
		Tags:    map[string]string{"guard": "git-push-main"},
	}
	if err := post(context.Background(), srv.URL, ev, syncTimeout); err != nil {
		t.Fatalf("post() error: %v", err)
	}

	r := <-got
	if r.path != "/api/events" {
		t.Errorf("POST path = %q, want %q", r.path, "/api/events")
	}
	if r.contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", r.contentType)
	}
	var decoded map[string]any
	if err := json.Unmarshal(r.body, &decoded); err != nil {
		t.Fatalf("decode body %q: %v", r.body, err)
	}
	want := map[string]any{
		"source":  "belt",
		"level":   "warn",
		"title":   "guard denied a command",
		"message": "git push origin main",
		"tags":    map[string]any{"guard": "git-push-main"},
	}
	for k, v := range want {
		if !equal(decoded[k], v) {
			t.Errorf("payload[%q] = %#v, want %#v", k, decoded[k], v)
		}
	}
	if len(decoded) != len(want) {
		t.Errorf("payload has keys %v, want exactly %v", keys(decoded), keys(want))
	}
}

func TestPostNilTagsSerialize(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()

	if err := post(context.Background(), srv.URL, Event{Source: "csl"}, syncTimeout); err != nil {
		t.Fatalf("post() error: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	if _, ok := decoded["tags"]; !ok {
		t.Errorf("payload %q drops the tags key, want it present", body)
	}
	if decoded["tags"] != nil {
		t.Errorf("payload tags = %#v, want null", decoded["tags"])
	}
}

// TestPostKindAndKey pins what the Emit functions put on the wire for the
// two optional names: a kind and a key that are set travel as given, and
// empty ones are left out of the body, so a producer that sets neither
// posts what it posted before kinds existed.
func TestPostKindAndKey(t *testing.T) {
	tests := []struct {
		name      string
		kind, key string
	}{
		{name: "set reach the wire", kind: "status.service.down", key: "build.42"},
		{name: "empty are left out"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := make(chan []byte, 1)
			srv := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					got <- body
					w.WriteHeader(http.StatusCreated)
				}),
			)
			defer srv.Close()

			ev := Event{
				Source: "status",
				Level:  "warn",
				Title:  "x down",
				Kind:   tc.kind,
				Key:    tc.key,
			}
			if err := post(context.Background(), srv.URL, ev, syncTimeout); err != nil {
				t.Fatalf("post() error: %v", err)
			}
			var decoded map[string]any
			body := <-got
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("decode body %q: %v", body, err)
			}
			for field, want := range map[string]string{"kind": tc.kind, "key": tc.key} {
				v, present := decoded[field]
				switch {
				case want == "" && present:
					t.Errorf("payload carries %q = %#v, want it left out", field, v)
				case want != "" && v != want:
					t.Errorf("payload[%q] = %#v, want %q", field, v, want)
				}
			}
		})
	}
}

func TestPostErrors(t *testing.T) {
	t.Run("service error status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		if err := post(context.Background(), srv.URL, Event{}, syncTimeout); err == nil {
			t.Error("post() to a failing service = nil error, want one")
		}
	})

	t.Run("service down", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		url := srv.URL
		srv.Close()
		if err := post(context.Background(), url, Event{}, syncTimeout); err == nil {
			t.Error("post() to a closed service = nil error, want one")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			time.Sleep(100 * time.Millisecond)
		}))
		defer srv.Close()
		if err := post(context.Background(), srv.URL, Event{}, time.Millisecond); err == nil {
			t.Error("post() past its budget = nil error, want one")
		}
	})
}

// TestPostReturnsWithinBudgetAgainstAHangingService pins the bound
// EmitEventSyncWithin relies on: a service that accepts the connection and
// never answers costs the caller its budget and no more. The handler holds
// every request until the test ends, so the timeout is the only way out.
// It waits on a channel rather than the request context: the server never
// cancels that context for a request whose body the handler left unread.
func TestPostReturnsWithinBudgetAgainstAHangingService(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	defer srv.Close()    // runs second: Close waits for the held handler
	defer close(release) // runs first: lets the held handler return

	const budget = 50 * time.Millisecond
	// ceiling leaves room for scheduler noise under a loaded `go test ./...`
	// and still fails if the call fell back to the one-second default.
	const ceiling = 500 * time.Millisecond
	start := time.Now()
	err := post(context.Background(), srv.URL, Event{}, budget)
	elapsed := time.Since(start)

	if err == nil {
		t.Error("post() to a hanging service = nil error, want a timeout")
	}
	if elapsed > ceiling {
		t.Errorf("post() took %s against a %s budget, want under %s", elapsed, budget, ceiling)
	}
}

// TestEmitFromTestsIsSilent pins the contract that keeps `go test` off the
// live timeline: the exported emitters no-op while testing.Testing() is
// true, which is why the tests above exercise post directly.
func TestEmitFromTestsIsSilent(t *testing.T) {
	hits := make(chan struct{}, 6)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits <- struct{}{}
	}))
	defer srv.Close()
	t.Setenv("EVENTS_BASE_URL", srv.URL)

	ev := Event{Source: "kit", Level: "info", Title: "t", Kind: "kit.t", Key: "k1"}
	Emit(ev)
	EmitSync(ev)
	EmitSyncWithin(time.Second, ev)
	EmitEvent("kit", "info", "t", "m", nil)
	EmitEventSync("kit", "info", "t", "m", nil)
	EmitEventSyncWithin(time.Second, "kit", "info", "t", "m", nil)

	select {
	case <-hits:
		t.Error("an emitter posted from a test, want silence")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestSendCarriesKindKeyAndData pins the Send contract for both success
// answers: 201 for a new event and 200 for a repeat of its source and key
// are each a nil error, and the body carries kind, key and data as given.
func TestSendCarriesKindKeyAndData(t *testing.T) {
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			got := make(chan []byte, 1)
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					got <- body
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"id":"x"}`)
				},
			))
			defer srv.Close()

			ev := Event{
				Source: "flows",
				Level:  "info",
				Title:  "run completed",
				Kind:   "demo.done",
				Key:    "demo.k1",
				Data:   json.RawMessage(`{"ok":true}`),
			}
			if err := Send(context.Background(), srv.URL, ev); err != nil {
				t.Fatalf("Send() answered %d: error %v, want nil", status, err)
			}

			var decoded map[string]any
			body := <-got
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("decode body %q: %v", body, err)
			}
			want := map[string]any{
				"kind": "demo.done",
				"key":  "demo.k1",
				"data": map[string]any{"ok": true},
			}
			for k, v := range want {
				if !equal(decoded[k], v) {
					t.Errorf("payload[%q] = %#v, want %#v", k, decoded[k], v)
				}
			}
		})
	}
}

// TestSendRefusedCarriesStatusAndMessage: a non-2xx answer is an error that
// names the status and the service's message, from its JSON error field or,
// lacking one, its body text.
func TestSendRefusedCarriesStatusAndMessage(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   []string
	}{
		{
			name:   "json error",
			status: http.StatusBadRequest,
			body:   `{"error":"event: invalid kind \"Demo\""}`,
			want:   []string{"400", `event: invalid kind "Demo"`},
		},
		{
			name:   "plain text",
			status: http.StatusBadGateway,
			body:   "upstream down\n",
			want:   []string{"502", "upstream down"},
		},
		{
			name:   "empty body",
			status: http.StatusInternalServerError,
			want:   []string{"500"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				},
			))
			defer srv.Close()

			err := Send(context.Background(), srv.URL, Event{Source: "flows", Title: "t"})
			if err == nil {
				t.Fatalf("Send() answered %d: nil error, want one", tc.status)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not carry %q", err, w)
				}
			}
		})
	}
}

// TestSendReturnsWhenContextIsCancelled: Send has no budget of its own, so
// the caller's context is its only bound. Cancelling it mid-request returns
// at once, against a service that never answers.
func TestSendReturnsWhenContextIsCancelled(t *testing.T) {
	arrived := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(arrived)
		<-release
	}))
	defer srv.Close()    // runs second: Close waits for the held handler
	defer close(release) // runs first: lets the held handler return

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Send(ctx, srv.URL, Event{Source: "flows", Title: "t"}) }()

	<-arrived
	cancel()
	// ceiling leaves room for scheduler noise and still fails a Send that
	// waits for the service instead of the context.
	const ceiling = 500 * time.Millisecond
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Send() after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(ceiling):
		t.Fatalf("Send() still running %s after its context was cancelled", ceiling)
	}
}

func equal(got, want any) bool {
	gotJSON, err := json.Marshal(got)
	if err != nil {
		return false
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		return false
	}
	return string(gotJSON) == string(wantJSON)
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
