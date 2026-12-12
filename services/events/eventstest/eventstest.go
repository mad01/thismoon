// Package eventstest starts a real events server for the tests of another
// component: the serve handler over a store in a temp directory, on a
// loopback httptest server. Go's internal rule keeps other services out of
// services/events/internal; this package sits outside it, so a test posts
// and reads events over HTTP the way a producer or a feed reader does.
package eventstest

import (
	"context"
	"net"
	"net/http/httptest"
	"testing"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/services/events/internal/server"
	"github.com/mad01/thismoon/services/events/internal/store"
)

// Start serves the events API over a fresh store in t.TempDir() and returns
// its base URL, such as http://127.0.0.1:52100, with no trailing slash. The
// store has the default caps and the wall clock. At cleanup the server's
// base context ends first, so a held GET /api/feed read returns at once,
// then the server closes.
func Start(t testing.TB) (baseURL string) {
	t.Helper()
	st, err := store.New(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatalf("eventstest: open store: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewUnstartedServer(server.New(st, buildinfo.Get()).Handler())
	srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	srv.Start()
	t.Cleanup(func() {
		cancel()
		srv.Close()
	})
	return srv.URL
}
