package cli

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/envdefault"
	"github.com/mad01/thismoon/kit/httpserve"
	"github.com/mad01/thismoon/services/moondb"
	"github.com/mad01/thismoon/services/moondb/internal/ingest"
	"github.com/mad01/thismoon/services/moondb/internal/query"
	"github.com/mad01/thismoon/services/moondb/internal/scorecard"
	"github.com/mad01/thismoon/services/moondb/internal/server"
	"github.com/mad01/thismoon/services/moondb/internal/spool"
	"github.com/mad01/thismoon/services/moondb/internal/store/local"
	"github.com/mad01/thismoon/services/moondb/internal/trace"
)

// Server timeouts. Shutdown is how long in-flight requests get once the
// process is told to stop; the ingest loop stops with the same context and
// the store closes once it has returned.
const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the moondb HTTP server that owns the store",
	Long: `Serve the edit history over HTTP on localhost: the web page at /, the JSON
API the MCP and CLI call, and the spool drain that turns what the hooks
recorded into store records. serve is the only process that writes the store.

Typically run as a background service:
  t-man add --name moondb -- moondb serve --port ` + fmt.Sprint(moondb.DefaultPort),
	RunE: runServe,
}

func init() {
	rootCmd.AddCommand(serveCmd)
}

func runServe(_ *cobra.Command, _ []string) error {
	if err := requireConfig(); err != nil {
		return err
	}
	prices, err := priceOverrides(cfg.Prices)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	st, err := local.Open(flagWorkdir)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Printf("moondb: close store: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	table := trace.NewPrices(prices)
	ing := &ingest.Ingester{
		Store:  st,
		Spool:  &spool.Reader{Dir: filepath.Join(flagWorkdir, moondb.SpoolDirName)},
		Now:    time.Now,
		Logf:   log.Printf,
		Prices: table,
	}
	drain := func(ctx context.Context) {
		if err := ing.Run(ctx); err != nil && ctx.Err() == nil {
			log.Printf("moondb: ingest stopped: %v", err)
		}
	}

	q := &query.Service{Store: st, Prices: table, Peers: scorecardPeers()}
	return whileServing(ctx, drain, func(ctx context.Context) error {
		return listen(ctx, server.New(st, q, buildinfo.Get()))
	})
}

// whileServing runs work on its own goroutine for as long as serve runs.
// Once serve returns, on a stop or a bind error, it ends work's context and
// waits for work to return, so the store the caller closes next is no
// longer being written. The wait has no bound: cutting it short would close
// the store under a write, and the service manager kills a stuck process.
func whileServing(
	ctx context.Context, work func(context.Context), serve func(context.Context) error,
) error {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		work(ctx)
	}()
	err := serve(ctx)
	cancel()
	<-done
	return err
}

// scorecardPeers points a scorecard at the events service on loopback,
// where EVENTS_BASE_URL says, as it does for belt.
func scorecardPeers() *scorecard.HTTPPeers {
	return scorecard.NewHTTPPeers(envdefault.String("EVENTS_BASE_URL", moondb.DefaultEventsURL))
}

// listen serves s on the loopback port until ctx ends, then gives
// in-flight requests shutdownTimeout to finish.
func listen(ctx context.Context, s *server.Server) error {
	srv := &http.Server{
		Addr:              listenAddr(flagPort),
		Handler:           s.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}
	log.Printf("moondb: serving %s on http://localhost:%d", flagWorkdir, flagPort)
	log.Printf(
		"moondb: register as a background service with: t-man add --name moondb -- moondb serve --port %d",
		flagPort,
	)
	return httpserve.UntilDone(ctx, srv, shutdownTimeout, srv.ListenAndServe)
}

// listenAddr pins the loopback interface: the store holds prompts and
// source and nothing authenticates requests, so the server must stay
// reachable only from localhost (docs/adr/0011).
func listenAddr(port int) string {
	return fmt.Sprintf("127.0.0.1:%d", port)
}
