// Package proxy is the host-based reverse proxy: one front door on
// 127.0.0.1:80 that routes each request to a backend port by its Host header.
package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mad01/thismoon/services/d-man/internal/blockpage"
	"github.com/mad01/thismoon/services/d-man/internal/config"
)

type ctxKey int

const origHostKey ctxKey = 0

// SitesPath is a reserved path d-man answers itself (instead of proxying) on
// every configured route host: it returns the navigable site list as JSON for
// the ⌘K picker. Because it resolves on whatever ".this" host the page is on,
// the picker's fetch is same-origin. It is answered after the block check and
// the route lookup, so an unknown host gets the 502 and a blocked host the
// block page: a page that rebinds its own name to 127.0.0.1 arrives with its
// own Host and never reads the list (docs/adr/0011).
const SitesPath = "/__this/sites.json"

// SettingsPath is the reserved path for the UI settings that follow the user
// between .this hosts. Like SitesPath it is answered only on a configured
// route host, after the block check.
const SettingsPath = "/__this/settings.json"

// probeTimeout caps a single backend liveness probe. Backends are on loopback,
// so a live one answers in microseconds; this only bounds the wait on a dead
// port whose connection never completes.
const probeTimeout = 800 * time.Millisecond

// sitesTTL is how long a probed site list is cached before the next fetch
// re-probes. routes.toml lists every *possible* site; the picker should show
// only the ones actually running on this host, and this bounds how stale that
// liveness view can be while keeping probe traffic off the hot path.
const sitesTTL = 30 * time.Second

// Prober reports whether a backend at "host:port" is currently serving.
type Prober func(backend string) bool

// Handler routes by Host header using a host -> backend map. It is safe to
// build a fresh Handler and swap it in on config reload.
type Handler struct {
	routes   map[string]*url.URL
	rp       *httputil.ReverseProxy
	blocked  map[string]bool // hosts served the block page instead of proxied
	block    http.Handler    // renders the block-page minigame
	settings http.Handler    // answers SettingsPath; nil proxies it like any path

	sites []config.Site // all port-backed sites; filtered by liveness on serve
	probe Prober        // injectable for tests; defaults to an HTTP loopback probe
	ttl   time.Duration

	cacheMu   sync.Mutex
	cacheJSON []byte    // last probed+marshaled body served at SitesPath
	cacheAt   time.Time // when cacheJSON was built
}

// New builds a Handler from a host -> "backendHost:port" map (config.RouteMap).
// sites is the full set of navigable sites; the SitesPath body is filtered to
// the ones whose backend currently responds, re-probed at most every sitesTTL.
// blocked hosts are served the local block page instead of being proxied;
// gamesDir optionally names a directory of plugin block-page games.
// settings answers SettingsPath on configured hosts; nil turns that off.
func New(
	routeMap map[string]string,
	sites []config.Site,
	blocked []string,
	gamesDir string,
	settings http.Handler,
) (*Handler, error) {
	routes := make(map[string]*url.URL, len(routeMap))
	for host, backend := range routeMap {
		target, err := url.Parse("http://" + backend)
		if err != nil {
			return nil, fmt.Errorf("route %s: bad backend %q: %w", host, backend, err)
		}
		routes[normalizeHost(host)] = target
	}
	blockSet := make(map[string]bool, len(blocked))
	for _, host := range blocked {
		blockSet[normalizeHost(host)] = true
	}
	h := &Handler{
		routes:   routes,
		blocked:  blockSet,
		block:    blockpage.Handler(gamesDir),
		settings: settings,
		sites:    sites,
		probe:    httpProbe(probeTimeout),
		ttl:      sitesTTL,
	}
	h.rp = &httputil.ReverseProxy{
		// Rewrite picks the backend by the inbound Host and stashes the original
		// host so ModifyResponse can undo backend self-redirects.
		Rewrite: func(pr *httputil.ProxyRequest) {
			target := h.routes[normalizeHost(pr.In.Host)]
			pr.SetURL(target)
			pr.SetXForwarded()
			pr.Out = pr.Out.WithContext(
				context.WithValue(pr.Out.Context(), origHostKey, pr.In.Host),
			)
		},
		// ModifyResponse rewrites a Location that points at the backend host
		// back to the hostname the client used, so a redirect (e.g. a backend
		// adding a trailing slash) keeps the user on http://<name>.this/ instead
		// of bouncing them to http://127.0.0.1:<port>/.
		ModifyResponse: func(resp *http.Response) error {
			loc := resp.Header.Get("Location")
			if loc == "" {
				return nil
			}
			u, err := url.Parse(loc)
			if err != nil || u.Host == "" {
				return nil // relative redirect: nothing to rewrite
			}
			if u.Host == resp.Request.URL.Host {
				if orig, ok := resp.Request.Context().Value(origHostKey).(string); ok &&
					orig != "" {
					u.Host = orig
					u.Scheme = "http"
					resp.Header.Set("Location", u.String())
				}
			}
			return nil
		},
	}
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := normalizeHost(r.Host)
	// Blocked hosts never reach a backend — d-man owns them and serves the
	// block-page minigame on every path.
	if h.blocked[host] {
		h.block.ServeHTTP(w, r)
		return
	}
	// Every path d-man answers itself sits below this check, so a Host that is
	// not a configured route (a rebound name, a bare 127.0.0.1) gets only this
	// (docs/adr/0011).
	if _, ok := h.routes[host]; !ok {
		http.Error(w,
			fmt.Sprintf("d-man: no route for %q (add it to routes.toml)", host),
			http.StatusBadGateway)
		return
	}
	switch {
	case r.URL.Path == SitesPath:
		h.serveSites(w, r)
	case r.URL.Path == SettingsPath && h.settings != nil:
		// The settings document is d-man's own, so it never reaches a backend.
		h.settings.ServeHTTP(w, r)
	default:
		h.rp.ServeHTTP(w, r)
	}
}

// serveSites writes the site list instead of proxying. Pages behind d-man
// fetch it same-origin; the CORS allowlist in cors.go lets a page not behind
// d-man (localhost dev) read it cross-origin from a configured host, and no
// one else.
func (h *Handler) serveSites(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	setSitesCORS(w, r)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(h.sitesBody())
}

// sitesBody returns the JSON body for SitesPath: the configured sites filtered
// to those whose backend currently responds. The result is cached for ttl, and
// the lock makes a single goroutine re-probe while others wait for and share
// its result — so a burst of picker fetches triggers one probe round, not one
// per request.
func (h *Handler) sitesBody() []byte {
	h.cacheMu.Lock()
	defer h.cacheMu.Unlock()
	if h.cacheJSON != nil && time.Since(h.cacheAt) < h.ttl {
		return h.cacheJSON
	}
	body, err := json.Marshal(h.liveSites())
	if err != nil || len(body) == 0 {
		body = []byte("[]")
	}
	h.cacheJSON = body
	h.cacheAt = time.Now()
	return h.cacheJSON
}

// liveSites probes every site's backend concurrently and returns the ones that
// respond, preserving config order. A site with no backend or a dead one is
// dropped, so the picker only ever lists sites actually running on this host.
func (h *Handler) liveSites() []config.Site {
	up := make([]bool, len(h.sites))
	var wg sync.WaitGroup
	for i, s := range h.sites {
		if s.Backend == "" {
			continue
		}
		wg.Add(1)
		go func(i int, backend string) {
			defer wg.Done()
			up[i] = h.probe(backend)
		}(i, s.Backend)
	}
	wg.Wait()

	live := make([]config.Site, 0, len(h.sites))
	for i, s := range h.sites {
		if up[i] {
			live = append(live, s)
		}
	}
	return live
}

// httpProbe returns a Prober that counts a backend as up when GET / yields any
// response below 500 — a 404 from a service with no root route still proves the
// process is listening (same liveness rule the status page uses).
func httpProbe(timeout time.Duration) Prober {
	client := &http.Client{Timeout: timeout}
	return func(backend string) bool {
		resp, err := client.Get("http://" + backend + "/")
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode < 500
	}
}

// Hosts returns the configured front-door hostnames (for logging / debug).
func (h *Handler) Hosts() []string {
	hosts := make([]string, 0, len(h.routes))
	for host := range h.routes {
		hosts = append(hosts, host)
	}
	return hosts
}

// normalizeHost canonicalizes a Host header for lookup: strip an optional
// :port, a trailing FQDN dot ("present.this." -> "present.this"), and case.
// DNS names are case-insensitive and browsers occasionally send the
// fully-qualified trailing-dot form, so both must match the same route.
func normalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	return strings.ToLower(host)
}
