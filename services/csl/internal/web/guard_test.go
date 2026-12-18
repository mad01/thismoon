package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/refresh"
)

// countingRefresher counts Kick calls; a guard test reads the count from
// another goroutine than the handler's, so it is atomic.
type countingRefresher struct{ kicks atomic.Int32 }

func (c *countingRefresher) Status() refresh.Status { return refresh.Status{} }

func (c *countingRefresher) Kick(string) error {
	c.kicks.Add(1)
	return nil
}

// guardedServer starts Handler on a loopback listener, the only way a
// request carries the local address the Host check compares its port to.
func guardedServer(t *testing.T) (base, port string, ref *countingRefresher) {
	t.Helper()
	ref = &countingRefresher{}
	fake := &fakeSearcher{read: &ReadResult{
		Repo:  "org/a",
		Path:  ".git/config",
		Lines: []FileLine{{Number: 1, Text: "url = https://token@example.invalid/a.git"}},
	}}
	srv := httptest.NewServer((&Server{svc: fake, ref: ref}).Handler())
	t.Cleanup(srv.Close)
	return srv.URL, srv.URL[strings.LastIndex(srv.URL, ":")+1:], ref
}

func sendTo(t *testing.T, method, target, host string, headers map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// TestGuardRefusesARebindingPage: a page on a name rebound to 127.0.0.1
// sends its own name as Host, and gets no route: not a file read, not the
// repo list, not a page. Loopback names with csl web's port pass, and so
// does a request through d-man, which sends the backend address as Host.
func TestGuardRefusesARebindingPage(t *testing.T) {
	base, port, _ := guardedServer(t)
	read := base + "/api/read?repo=org/a&file=.git/config"
	for _, path := range []string{"/api/read?repo=org/a&file=.git/config", "/api/repos", "/", "/healthz"} {
		code, body := sendTo(t, http.MethodGet, base+path, "rebind.example:"+port, nil)
		if code != http.StatusForbidden || !strings.Contains(body, `Host \"rebind.example:`) {
			t.Errorf(
				"GET %s with a rebound Host = %d %s, want 403 naming the Host",
				path,
				code,
				body,
			)
		}
		if strings.Contains(body, "token@") {
			t.Errorf("GET %s with a rebound Host leaked the file: %s", path, body)
		}
	}
	if code, body := sendTo(t, http.MethodGet, read, "127.0.0.1:1", nil); code != http.StatusForbidden {
		t.Errorf("GET with loopback on another port = %d %s, want 403", code, body)
	}

	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port} {
		if code, body := sendTo(t, http.MethodGet, read, host, nil); code != http.StatusOK ||
			!strings.Contains(body, "token@") {
			t.Errorf("GET /api/read with Host %s = %d %s, want 200 with the file", host, code, body)
		}
	}
	// The file page's own fetch on http://csl.this/, as d-man forwards it.
	code, body := sendTo(t, http.MethodGet, read, "127.0.0.1:"+port, map[string]string{
		"Origin": "http://csl.this", "Sec-Fetch-Site": "same-origin",
	})
	if code != http.StatusOK {
		t.Errorf("a fetch through d-man = %d %s, want 200", code, body)
	}
}

// TestGuardRefusesACrossSiteRefresh: a page on another site can post to
// loopback without a preflight; POST /api/refresh refuses it before it
// queues anything. The refresh page's own POST, through d-man or not, and
// curl's queue one each.
func TestGuardRefusesACrossSiteRefresh(t *testing.T) {
	base, port, ref := guardedServer(t)
	kick := base + "/api/refresh"
	local := "127.0.0.1:" + port
	refused := []struct {
		name    string
		host    string
		headers map[string]string
	}{
		{"a cross-site text/plain post", local, map[string]string{
			"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site", "Content-Type": "text/plain",
		}},
		{
			"a foreign Origin, no Sec-Fetch-Site",
			local,
			map[string]string{"Origin": "https://evil.example"},
		},
		{"a rebound name, same origin", "rebind.example:" + port, map[string]string{
			"Origin": "http://rebind.example:" + port, "Sec-Fetch-Site": "same-origin",
		}},
	}
	for _, tc := range refused {
		if code, body := sendTo(t, http.MethodPost, kick, tc.host, tc.headers); code != http.StatusForbidden {
			t.Errorf("%s = %d %s, want 403", tc.name, code, body)
		}
	}
	if n := ref.kicks.Load(); n != 0 {
		t.Fatalf("refused requests queued %d refreshes, want 0", n)
	}

	passed := []struct {
		name    string
		headers map[string]string
	}{
		{"curl", nil},
		{
			"the refresh page",
			map[string]string{"Origin": "http://" + local, "Sec-Fetch-Site": "same-origin"},
		},
		{"the refresh page through d-man", map[string]string{
			"Origin": "http://csl.this", "Sec-Fetch-Site": "same-origin",
		}},
	}
	for _, tc := range passed {
		if code, body := sendTo(t, http.MethodPost, kick, local, tc.headers); code != http.StatusAccepted {
			t.Errorf("%s = %d %s, want 202", tc.name, code, body)
		}
	}
	if n := ref.kicks.Load(); n != int32(len(passed)) {
		t.Errorf("queued %d refreshes, want %d", n, len(passed))
	}
}
