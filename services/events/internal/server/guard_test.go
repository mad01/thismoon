package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mad01/moon-kit/notify"
	"github.com/mad01/thismoon/services/events/internal/client"
	"github.com/mad01/thismoon/services/events/internal/event"
	"github.com/mad01/thismoon/services/events/internal/store"
)

// guardedServer starts Handler over a temp store holding one event from
// source probe, on a loopback listener: the only way a request carries the
// local address the Host check compares its port to.
func guardedServer(t *testing.T) (base, port string, st *store.Store) {
	t.Helper()
	st, err := store.New(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Append(event.Event{Source: "probe", Title: "secret"}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, testInfo).Handler())
	t.Cleanup(srv.Close)
	return srv.URL, srv.URL[strings.LastIndex(srv.URL, ":")+1:], st
}

// sendTo sends method to target with host as Host and the given headers,
// and returns the status and the body.
func sendTo(
	t *testing.T,
	method, target, host, body string,
	headers map[string]string,
) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

// probeEvents is how many events source probe holds.
func probeEvents(st *store.Store) int {
	return len(st.Query(store.Filter{Source: "probe"}))
}

// TestGuardRefusesARebindingPage: a page on a name rebound to 127.0.0.1
// sends its own name as Host and reaches no route: it can neither read the
// log nor purge a source. Loopback names with serve's port pass.
func TestGuardRefusesARebindingPage(t *testing.T) {
	base, port, st := guardedServer(t)
	rebound := "rebind.example.invalid:" + port
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/events"},
		{http.MethodGet, "/api/feed"},
		{http.MethodGet, "/api/sources"},
		{http.MethodGet, "/"},
		{http.MethodDelete, "/api/events?source=probe"},
	} {
		code, body := sendTo(t, tc.method, base+tc.path, rebound, "", nil)
		if code != http.StatusForbidden ||
			!strings.Contains(body, `Host \"rebind.example.invalid:`) {
			t.Errorf("%s %s with a rebound Host = %d %s, want 403 naming the Host",
				tc.method, tc.path, code, body)
		}
		if strings.Contains(body, "secret") {
			t.Errorf("%s %s with a rebound Host leaked the log: %s", tc.method, tc.path, body)
		}
	}
	if n := probeEvents(st); n != 1 {
		t.Fatalf("probe holds %d events after the refusals, want 1", n)
	}
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port} {
		if code, body := sendTo(t, http.MethodGet, base+"/api/events", host, "", nil); code != http.StatusOK ||
			!strings.Contains(body, "secret") {
			t.Errorf(
				"GET /api/events with Host %s = %d %s, want 200 with the event",
				host,
				code,
				body,
			)
		}
	}
}

// TestGuardRefusesACrossSiteWrite: a page on another site may post to
// loopback without a preflight. Neither its text/plain POST nor its DELETE
// changes the store, and a body not declared JSON is refused from any
// caller. The producers on this machine still emit and purge.
func TestGuardRefusesACrossSiteWrite(t *testing.T) {
	base, port, st := guardedServer(t)
	local := "127.0.0.1:" + port
	forged := `{"source":"probe","title":"forged","kind":"build.done","key":"k1"}`
	page := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}
	refused := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
		want    int
	}{
		{
			"a cross-site text/plain POST", http.MethodPost, "/api/events",
			map[string]string{
				"Content-Type":   "text/plain",
				"Origin":         page["Origin"],
				"Sec-Fetch-Site": "cross-site",
			},
			http.StatusForbidden,
		},
		{
			"a cross-site JSON POST", http.MethodPost, "/api/events",
			map[string]string{"Content-Type": "application/json", "Origin": page["Origin"]},
			http.StatusForbidden,
		},
		{
			"a cross-site DELETE",
			http.MethodDelete,
			"/api/events?source=probe",
			page,
			http.StatusForbidden,
		},
		{
			"a text/plain POST", http.MethodPost, "/api/events",
			map[string]string{"Content-Type": "text/plain"},
			http.StatusUnsupportedMediaType,
		},
		{
			"a form POST", http.MethodPost, "/api/events",
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			http.StatusUnsupportedMediaType,
		},
		{
			"a POST with no content type",
			http.MethodPost,
			"/api/events",
			nil,
			http.StatusUnsupportedMediaType,
		},
	}
	for _, tc := range refused {
		if code, body := sendTo(t, tc.method, base+tc.path, local, forged, tc.headers); code != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.name, code, body, tc.want)
		}
	}
	if n := probeEvents(st); n != 1 {
		t.Fatalf("probe holds %d events after the refusals, want the 1 seeded", n)
	}

	// curl as a launchd script sends it, then moon-kit/notify and the CLI's client.
	code, body := sendTo(
		t,
		http.MethodPost,
		base+"/api/events",
		local,
		`{"source":"probe","title":"from curl"}`,
		map[string]string{"Content-Type": "application/json"},
	)
	if code != http.StatusCreated {
		t.Errorf("a curl POST = %d %s, want 201", code, body)
	}
	if err := notify.Send(context.Background(), base, notify.Event{Source: "probe", Title: "from notify"}); err != nil {
		t.Errorf("notify.Send: %v", err)
	}
	c := client.New(base)
	if _, _, err := c.Emit(client.EmitBody{Source: "probe", Title: "from the CLI"}); err != nil {
		t.Errorf("client Emit: %v", err)
	}
	if n := probeEvents(st); n != 4 {
		t.Errorf("probe holds %d events after the producers, want 4", n)
	}
	if n, err := c.Purge("probe", ""); err != nil || n != 4 {
		t.Errorf("client Purge = %d, %v; want 4 purged", n, err)
	}
}
