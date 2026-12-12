package cli

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/buildinfo"
	"github.com/mad01/thismoon/kit/httpserve"
	"github.com/mad01/thismoon/services/events/internal/server"
	"github.com/mad01/thismoon/services/events/internal/store"
)

var (
	flagPerSourceCap int
	flagGlobalCap    int
	flagKindKeep     time.Duration
	flagKindCap      int
)

// shutdownTimeout is how long in-flight requests, such as an event being
// appended, get to finish once serve is told to stop.
const shutdownTimeout = 5 * time.Second

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the events HTTP server (web timeline + JSON API)",
	Long: `Serve the event log over HTTP on localhost: the web timeline at /, and the
JSON API the MCP and CLI call. serve is the single writer of the JSONL store.
events is a log: it pushes nothing, tracks no reader and takes no
acknowledgement; readers follow it with their own cursor (GET /api/feed).

A source keeps its newest --per-source-cap events. An older event with a kind
also stays for --kind-keep, up to --kind-cap events with a kind per source.

Typically run as a background service:
  t-man add --name events -- events serve --port 7430`,
	RunE: runServe,
}

func init() {
	serveCmd.Flags().IntVar(&flagPerSourceCap, "per-source-cap", store.DefaultPerSourceCap,
		"max events kept in memory per source")
	serveCmd.Flags().IntVar(&flagGlobalCap, "global-cap", store.DefaultGlobalCap,
		"max events returned across all sources in one query or feed page")
	serveCmd.Flags().DurationVar(&flagKindKeep, "kind-keep", store.DefaultKindKeep,
		"how long an event with a kind is kept past the per-source cap")
	serveCmd.Flags().IntVar(&flagKindCap, "kind-cap", store.DefaultKindCap,
		"max events with a kind kept per source")
	rootCmd.AddCommand(serveCmd)
}

func runServe(_ *cobra.Command, _ []string) error {
	st, err := store.New(flagWorkdir, store.Options{
		PerSourceCap: flagPerSourceCap,
		GlobalCap:    flagGlobalCap,
		KindKeep:     flagKindKeep,
		KindCap:      flagKindCap,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Addr:    listenAddr(flagPort),
		Handler: server.New(st, buildinfo.Get()).Handler(),
		// Requests derive from the signal context, so a held feed read
		// ends at shutdown instead of holding it past shutdownTimeout.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	log.Printf(
		"events: serving %s on http://localhost:%d "+
			"(per-source cap %d, global cap %d, kind keep %s, kind cap %d)",
		flagWorkdir,
		flagPort,
		flagPerSourceCap,
		flagGlobalCap,
		flagKindKeep,
		flagKindCap,
	)
	return httpserve.UntilDone(ctx, srv, shutdownTimeout, srv.ListenAndServe)
}

// listenAddr pins the loopback interface: the event log is personal and nothing
// authenticates requests, so the server must stay reachable only from
// localhost (docs/adr/0011).
func listenAddr(port int) string {
	return fmt.Sprintf("127.0.0.1:%d", port)
}
