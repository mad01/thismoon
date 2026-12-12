package cli

import (
	"cmp"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/flows/internal/client"
)

var statusOutput string

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Print the state of the running serve",
	Long: `Print how the running serve stands: where it is in the events feed, the
global limit, and per workflow the runs pending, running, waiting on a step
and held by a limit, with the limit used. -o json prints the GET /api/state
object as serve wrote it.`,
	Args: argsBetween(0, 0),
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := checkOutput(statusOutput); err != nil {
			return err
		}
		c := apiClient()
		if statusOutput == outputJSON {
			raw, err := c.StateJSON(cmd.Context())
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), raw)
		}
		st, err := c.State(cmd.Context())
		if err != nil {
			return err
		}
		return writeState(cmd.OutOrStdout(), st)
	},
}

// writeState writes st as a feed line, a global limit line and a table of
// one row per workflow.
func writeState(w io.Writer, st client.State) error {
	fmt.Fprintf(w, "feed:   %s\n", feedText(st.Feed))
	fmt.Fprintf(w, "limit:  %s\n", usageText(st.Global))
	if len(st.Workflows) == 0 {
		_, err := fmt.Fprintln(w, "no workflows declared")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKFLOW\tWORKERS\tPENDING\tRUNNING\tWAITING\tHELD\tLIMIT")
	for _, r := range st.Workflows {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%s\n",
			r.Name, r.Workers, r.Pending, r.Running, r.Waiting, r.Held, usageText(r.Limit))
	}
	// Writes to the tabwriter are buffered; the real error surfaces at Flush.
	return tw.Flush()
}

// feedText says when the feed was last read, up to which event, and what
// went wrong with it.
func feedText(f client.FeedState) string {
	text := "not read yet"
	if !f.ReadAt.IsZero() {
		text = fmt.Sprintf("read %s, after event %s", stamp(f.ReadAt), cmp.Or(f.After, "none"))
	}
	if f.Gap {
		text += ", gap: events were lost before the last read"
	}
	if f.Error != "" {
		text += ", last read failed: " + f.Error
	}
	return text
}

// usageText says how much of a limit its window has used, or "none" when
// there is no limit.
func usageText(u *client.Usage) string {
	if u == nil {
		return "none"
	}
	text := fmt.Sprintf("%d/%d tries per %s", u.Used, u.Tries, u.Per)
	if !u.ResetsAt.IsZero() {
		text += ", resets " + stamp(u.ResetsAt)
	}
	return text
}

func init() {
	statusCmd.Flags().
		StringVarP(&statusOutput, "output", "o", outputText, "output format: text or json")
	rootCmd.AddCommand(statusCmd)
}
