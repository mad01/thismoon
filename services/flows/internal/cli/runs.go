package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/kit/workflow"
	"github.com/mad01/thismoon/services/flows/internal/client"
)

// The formats -o takes.
const (
	outputText = "text"
	outputJSON = "json"
)

// sendDefault is the value send sends when the command names none.
const sendDefault = "true"

// apiClient targets the serve on --port. The commands reach the run stores
// only through serve (docs/adr/0037).
func apiClient() *client.Client {
	return client.New(fmt.Sprintf("http://localhost:%d", flagPort))
}

var (
	startInput   string
	cancelReason string
	listFilter   client.Filter
	listOutput   string
)

var startCmd = &cobra.Command{
	Use:   "start <workflow> <key>",
	Short: "Start a run of a workflow and print its id",
	Long: `Start a run of the workflow with the key, and print the run id,
<workflow>.<key>, on stdout and nothing else, so id=$(flows start demo k1)
works. When a run with that id exists already, start leaves it as it is,
prints its id, says so on stderr and still exits 0.

--input gives the run's input as JSON, or - to read it from stdin. With no
--input the input is null.`,
	Args: argsBetween(2, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		var input json.RawMessage
		if cmd.Flags().Changed("input") {
			var err error
			if input, err = jsonValue(cmd, "--input", startInput); err != nil {
				return err
			}
		}
		res, err := apiClient().Start(cmd.Context(), args[0], args[1], input)
		if err != nil {
			return err
		}
		// stdout stays the bare id either way, so a script that captures it
		// reads the run's id on a repeat; the note goes to stderr.
		fmt.Fprintln(cmd.OutOrStdout(), res.ID)
		if !res.Created {
			fmt.Fprintf(cmd.ErrOrStderr(), "run %s exists already; nothing started\n", res.ID)
		}
		return nil
	},
}

var sendCmd = &cobra.Command{
	Use:   "send <id> <name> [<json>|-]",
	Short: "Send a value to a wait step of a run",
	Long: `Send a JSON value to the wait step name of the run id; - reads the value
from stdin, and no value sends true. A value sent before the run reaches
the wait step is kept until it gets there. Prints nothing on success.`,
	Args: argsBetween(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		text := sendDefault
		if len(args) == 3 {
			text = args[2]
		}
		value, err := jsonValue(cmd, "the value", text)
		if err != nil {
			return err
		}
		return apiClient().Send(cmd.Context(), args[0], args[1], value)
	},
}

var cancelCmd = &cobra.Command{
	Use:   "cancel <id>",
	Short: "Cancel a run",
	Long: `Cancel the run id: it runs no further step, and its error is the reason.
Cancelling a cancelled run is no error; a completed or failed run cannot be
cancelled. Prints nothing on success.`,
	Args: argsBetween(1, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return apiClient().Cancel(cmd.Context(), args[0], cancelReason)
	},
}

var getCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Print a run as JSON",
	Long: `Print the run id as JSON: its status, the wait it waits on or why a limit
holds it, its error, and its output, which holds the input and the result
of each step so far.`,
	Args: argsBetween(1, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		in, err := apiClient().Get(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), in)
	},
}

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "List runs, oldest first",
	Long: `List runs, oldest first: a table of id, status, the wait a run waits on
or why a limit holds it, and when it last changed. -o json prints the runs
as a JSON array, each run as get prints it.`,
	Args: argsBetween(0, 0),
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := checkOutput(listOutput); err != nil {
			return err
		}
		runs, err := apiClient().List(cmd.Context(), listFilter)
		if err != nil {
			return err
		}
		if listOutput == outputJSON {
			return printJSON(cmd.OutOrStdout(), runs)
		}
		return writeRuns(cmd.OutOrStdout(), runs)
	},
}

// writeRuns writes runs as a table, or "no runs".
func writeRuns(w io.Writer, runs []workflow.Info) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintln(w, "no runs")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tWAIT\tUPDATED")
	for _, in := range runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", in.ID, in.Status, waitText(in), stamp(in.Updated))
	}
	// Writes to the tabwriter are buffered; the real error surfaces at Flush.
	return tw.Flush()
}

// waitText is what a run waits on: why a limit holds it, the wait step it
// waits on, or "-".
func waitText(in workflow.Info) string {
	switch {
	case in.Held != "":
		return "held: " + in.Held
	case in.Wait != "":
		return in.Wait
	}
	return "-"
}

// stamp formats t in local time to the second, or "-" for the zero time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format(time.DateTime)
}

// jsonValue reads a JSON value given on the command line, where "-" reads
// it from stdin, and refuses text that is not JSON before any request.
func jsonValue(cmd *cobra.Command, what, s string) (json.RawMessage, error) {
	raw := []byte(s)
	if s == "-" {
		var err error
		if raw, err = io.ReadAll(cmd.InOrStdin()); err != nil {
			return nil, fmt.Errorf("read %s from stdin: %w", what, err)
		}
	}
	raw = bytes.TrimSpace(raw)
	var v json.RawMessage
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON (a string keeps its quotes: '\"text\"'): %w",
			what, err)
	}
	return v, nil
}

// printJSON writes v as indented JSON, with <, > and & left as they are.
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// checkOutput refuses an -o value no command prints.
func checkOutput(o string) error {
	if o != outputText && o != outputJSON {
		return fmt.Errorf("-o takes %s or %s, got %q", outputText, outputJSON, o)
	}
	return nil
}

// argsBetween checks that a command gets minArgs to maxArgs positional
// args, so a missing one fails with the usage line before any request.
func argsBetween(minArgs, maxArgs int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < minArgs || len(args) > maxArgs {
			return fmt.Errorf("wrong number of arguments (%d); usage: %s", len(args), cmd.UseLine())
		}
		return nil
	}
}

func init() {
	startCmd.Flags().StringVar(&startInput, "input", "",
		"the run's input as JSON, or - to read it from stdin (default null)")

	cancelCmd.Flags().StringVar(&cancelReason, "reason", "",
		"why the run is cancelled, kept as its error (default: serve's own reason)")

	listCmd.Flags().StringVar(&listFilter.Workflow, "workflow", "", "only runs of this workflow")
	listCmd.Flags().StringVar(&listFilter.Status, "status", "",
		"only runs with this status: pending, running, waiting, completed, failed or cancelled")
	listCmd.Flags().
		StringVar(&listFilter.Prefix, "prefix", "", "only runs whose id starts with this")
	listCmd.Flags().
		IntVar(&listFilter.Limit, "limit", 0, "at most this many runs, the oldest; 0 is all")
	listCmd.Flags().
		StringVarP(&listOutput, "output", "o", outputText, "output format: text or json")

	rootCmd.AddCommand(startCmd, sendCmd, cancelCmd, getCmd, listCmd)
}
