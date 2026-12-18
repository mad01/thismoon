package httpserve

import (
	"net"
	"net/http"
	"slices"
	"strings"
)

// A Refusal says why LocalOnly turned a request away.
type Refusal int

const (
	// ForeignHost is a Host that is not a loopback name with the port the
	// request came in on.
	ForeignHost Refusal = iota + 1
	// CrossOrigin is a request from another origin that changes state.
	CrossOrigin
)

// loopbackNames are the names of this machine's loopback interface that a
// request's Host may carry, before the port.
var loopbackNames = []string{"localhost", "127.0.0.1", "[::1]"}

// LocalOnly wraps next so that a request a web page could have sent never
// reaches it, for a service on loopback that authenticates nothing
// (docs/adr/0011). It refuses a request whose Host is not a loopback name
// with the port the request came in on: a page on a name rebound to
// 127.0.0.1 sends its own name, and d-man's proxy sends the backend's
// address. Then it refuses a cross-origin request that changes state, by
// http.CrossOriginProtection (Sec-Fetch-Site, else Origin against Host). A
// CLI, curl and the service's own pages pass. refuse writes the answer to
// a refused request.
func LocalOnly(
	next http.Handler, refuse func(w http.ResponseWriter, r *http.Request, why Refusal),
) http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refuse(w, r, CrossOrigin)
	}))
	checked := cop.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r) {
			refuse(w, r, ForeignHost)
			return
		}
		checked.ServeHTTP(w, r)
	})
}

// loopbackHost reports whether r's Host is a loopback name with the port
// of the address r came in on.
func loopbackHost(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	_, port, err := net.SplitHostPort(local.String())
	if err != nil {
		return false
	}
	return slices.ContainsFunc(loopbackNames, func(name string) bool {
		return strings.EqualFold(r.Host, name+":"+port)
	})
}
