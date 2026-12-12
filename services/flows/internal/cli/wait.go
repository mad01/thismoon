package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/flows/internal/client"
	"github.com/mad01/thismoon/services/flows/internal/server"
)

// exitWaitAgain is the exit code of a wait that serve ended because it was
// shutting down, or that did not reach serve: EX_TEMPFAIL in sysexits.h.
// A script that sees it runs the same wait again, once serve is back.
const exitWaitAgain = 75

var (
	waitPrefixes []string
	waitFor      string
	waitTimeout  time.Duration
)

var waitCmd = &cobra.Command{
	Use:   "wait [<id>...]",
	Short: "Wait until a run reaches a wait step or finishes, and print why",
	Long: fmt.Sprintf(`Wait until a selected run waits on a wait step, or a run selected by id
has finished, or the timeout passes, and print serve's answer as JSON:
{"reason": "waiting" | "finished" | "timeout", "run": {...}}. A timeout has
no run. When several runs answer, the oldest comes back.

Select runs by id, by --prefix (repeat both as needed), or both. An id must
name a run that exists, finished or not; a prefix also selects runs that
start during the wait. --for names the wait step to wait on; without it any
wait step answers. --timeout is at most %s, which is also the default, and
0s looks once without waiting.

Exit codes:
  0   serve answered: waiting, finished or timeout. Read .reason.
  1   an error: a bad selection, a run or workflow that does not exist.
      The message is on stderr.
  %d  serve shut down during the wait, or was not reachable (stopped,
      starting again, or crashed). Run the same wait again.

A script loops while the exit code is 0 or %d. It may see the same run
twice: a serve that crashes after the answer and before the script's send
answers the same again.`, server.MaxWait, exitWaitAgain, exitWaitAgain),
	Example: `  id=$(flows start demo k1)
  flows wait "$id" --for ack --timeout 25m | jq -r .reason
  flows wait --prefix demo. --for ack`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 && len(waitPrefixes) == 0 {
			return fmt.Errorf("wait needs a run id or --prefix; usage: %s", cmd.UseLine())
		}
		res, err := apiClient().Wait(cmd.Context(), client.WaitRequest{
			IDs:      args,
			Prefixes: waitPrefixes,
			For:      waitFor,
			Timeout:  waitTimeout,
		})
		if errors.Is(err, client.ErrShutdown) || errors.Is(err, client.ErrUnreachable) {
			return waitAgain{err}
		}
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), res)
	},
}

// waitAgain is an error of wait that the same wait, asked again, may not
// have: serve shut down during it, or was not reachable.
type waitAgain struct{ err error }

func (w waitAgain) Error() string { return w.err.Error() }
func (w waitAgain) Unwrap() error { return w.err }

// ExitCode returns the process exit code for an error Execute returned:
// exitWaitAgain for a wait to ask again, 1 otherwise.
func ExitCode(err error) int {
	if errors.As(err, new(waitAgain)) {
		return exitWaitAgain
	}
	return 1
}

func init() {
	waitCmd.Flags().StringArrayVar(&waitPrefixes, "prefix", nil,
		"select the runs whose id starts with this, such as demo.; repeatable")
	waitCmd.Flags().StringVar(&waitFor, "for", "",
		"the wait step a run must wait on (default: any wait step)")
	waitCmd.Flags().DurationVar(&waitTimeout, "timeout", server.MaxWait,
		"how long serve holds the wait, at most "+server.MaxWait.String()+"; 0s looks once")
	rootCmd.AddCommand(waitCmd)
}
