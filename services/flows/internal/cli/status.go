package cli

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/flows/internal/app"
	"github.com/mad01/thismoon/services/flows/internal/client"
	"github.com/mad01/thismoon/services/flows/internal/config"
)

var statusOutput string

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Print the state of the running serve",
	Long: `Print how the running serve stands: where it is in the events feed, the
global limit, and per workflow the runs pending, running, waiting on a step
and held by a limit, the next firing of its schedule, the limit used, and
the sandbox its steps run in. A line under the table names each schedule
whose newest firing has no run, and why.

SANDBOX is "default", "granted" or "OFF". A sandboxed step reads ~/code/bin
and the config dir, writes the temp dirs, and reaches loopback; a workflow
marked "granted" has a line under the table with the hosts, reads and
writes its grant adds. "OFF" is sandbox = "off": its steps run with all the
access of the user serve runs as, and a WARNING line under the table says
so.

When a workflow starts on an event kind or a schedule, wakes on a kind, or
emits one, a second table shows the pipeline: per workflow, what starts it,
the kinds it emits, and the workflows each of those kinds starts next. A
cell holds one item, so a workflow takes a line per item. "(failed)" marks
the kind a run emits when a step fails for good, "(wake)" a workflow that
kind wakes a waiting run of rather than starting one, and "by hand" a
workflow that only flows start starts. -o json prints the GET /api/state
object as serve wrote it, with the kinds each workflow wakes on.`,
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

// writeState writes st as a feed line, a global limit line, a table of one
// row per workflow, a line per schedule that has something to say, and the
// pipeline table.
func writeState(w io.Writer, st client.State) error {
	fmt.Fprintf(w, "feed:   %s\n", feedText(st.Feed))
	fmt.Fprintf(w, "limit:  %s\n", usageText(st.Global))
	if len(st.Workflows) == 0 {
		_, err := fmt.Fprintln(w, "no workflows declared")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKFLOW\tWORKERS\tPENDING\tRUNNING\tWAITING\tHELD\tNEXT\tLIMIT\tSANDBOX")
	for _, r := range st.Workflows {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%s\n", r.Name, r.Workers,
			r.Pending, r.Running, r.Waiting, r.Held, nextText(r.Schedule), usageText(r.Limit),
			sandboxCell(r.Sandbox))
	}
	// Writes to the tabwriter are buffered; the real error surfaces at Flush.
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, r := range st.Workflows {
		if notes := scheduleNotes(r.Schedule); len(notes) > 0 {
			fmt.Fprintf(w, "%s: %s\n", r.Name, strings.Join(notes, "; "))
		}
	}
	for _, r := range st.Workflows {
		if note := sandboxNote(r.Sandbox); note != "" {
			fmt.Fprintf(w, "%s: %s\n", r.Name, note)
		}
	}
	return writePipeline(w, st.Workflows)
}

// sandboxCell is the SANDBOX cell: the mode, in capitals when it is off so
// the row stands out, or "-" from a serve that predates sandboxes.
func sandboxCell(s client.SandboxState) string {
	switch s.Mode {
	case app.SandboxOff:
		return "OFF"
	case "":
		return "-"
	}
	return s.Mode
}

// sandboxNote is the line under the table for a workflow's sandbox: a
// warning when it is off, what its grant adds when it has one, and empty
// for the default reach.
func sandboxNote(s client.SandboxState) string {
	switch s.Mode {
	case app.SandboxOff:
		return "WARNING: sandbox off, so its steps run with all the access of the user serve runs as"
	case app.SandboxGranted:
		var parts []string
		for _, l := range []struct {
			key  string
			list []string
		}{{"hosts", s.Hosts}, {"reads", s.Reads}, {"writes", s.Writes}} {
			if len(l.list) > 0 {
				parts = append(parts, l.key+" "+strings.Join(l.list, ", "))
			}
		}
		return "grant adds " + strings.Join(parts, "; ")
	}
	return ""
}

// writePipeline writes, after a blank line, a table of one block per
// workflow: what starts it, the kinds it emits, and the workflows each of
// those kinds starts or wakes. A cell holds one item, so a block takes a
// line per item and the table stays narrow. It writes nothing when no
// workflow is in a pipeline.
func writePipeline(w io.Writer, rows []client.WorkflowState) error {
	if !slices.ContainsFunc(rows, inPipeline) {
		return nil
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKFLOW\tSTARTS ON\tEMITS\tSTARTS NEXT")
	for _, r := range rows {
		starts, emits := startsCells(r), emitCells(r)
		for i := range max(len(starts), len(emits)) {
			name := ""
			if i == 0 {
				name = r.Name
			}
			var emit emitLine
			if i < len(emits) {
				emit = emits[i]
			}
			// A trailing cell left empty is left out, so tabwriter pads no
			// blanks onto the end of the line.
			cells := []string{name, cellAt(starts, i), emit.kind, emit.next}
			for cells[len(cells)-1] == "" {
				cells = cells[:len(cells)-1]
			}
			fmt.Fprintln(tw, strings.Join(cells, "\t"))
		}
	}
	return tw.Flush()
}

// inPipeline says whether r starts on a kind or a schedule, wakes on a
// kind, or emits one.
func inPipeline(r client.WorkflowState) bool {
	return len(r.StartsOn.Kinds) > 0 || r.StartsOn.Schedule != "" || len(r.WakesOn) > 0 ||
		r.Emits.Completed != "" || r.Emits.Failed != ""
}

// startsCells is the STARTS ON column of r: its on entries and its
// schedule, or "by hand" when only flows start starts it. The kinds it
// wakes on start no run; they show on the row of the workflow that emits
// them, as "<name> (wake)", which keeps this column narrow.
func startsCells(r client.WorkflowState) []string {
	cells := slices.Clone(r.StartsOn.Kinds)
	if r.StartsOn.Schedule != "" {
		cells = append(cells, r.StartsOn.Schedule)
	}
	if len(cells) == 0 {
		return []string{"by hand"}
	}
	return cells
}

// emitLine is one line of the EMITS and STARTS NEXT columns.
type emitLine struct {
	kind string // the emitted kind on its first line, else empty
	next string // one workflow it reaches, or "-"
}

// emitCells is the EMITS and STARTS NEXT columns of r: each kind it emits,
// the failed one marked "(failed)", beside the first workflow that kind
// reaches, then a line for each other one; "-" where there is none.
func emitCells(r client.WorkflowState) []emitLine {
	var lines []emitLine
	for _, e := range []struct{ kind, mark string }{
		{r.Emits.Completed, ""}, {r.Emits.Failed, " (failed)"},
	} {
		if e.kind == "" {
			continue
		}
		for i, next := range nextOf(r.Consumers, e.kind) {
			l := emitLine{next: next}
			if i == 0 {
				l.kind = e.kind + e.mark
			}
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return []emitLine{{"-", "-"}}
	}
	return lines
}

// nextOf names the workflows that kind reaches, a wake marked "(wake)";
// "-" when it reaches none.
func nextOf(consumers []client.Consumer, kind string) []string {
	var next []string
	for _, c := range consumers {
		switch {
		case c.Kind != kind:
		case c.Via == string(config.ViaWake):
			next = append(next, c.Workflow+" (wake)")
		default:
			next = append(next, c.Workflow)
		}
	}
	if len(next) == 0 {
		return []string{"-"}
	}
	return next
}

// cellAt returns cells[i], or "" past its end.
func cellAt(cells []string, i int) string {
	if i < len(cells) {
		return cells[i]
	}
	return ""
}

// nextText is the NEXT cell: the next firing of a schedule, "-" for a
// workflow with no schedule, or "starting" before the scheduler's first
// look, which comes once serve has read the event feed to its head.
func nextText(s *client.ScheduleState) string {
	switch {
	case s == nil:
		return "-"
	case s.Next.IsZero():
		return "starting"
	}
	return stamp(s.Next)
}

// scheduleNotes says why the newest firing of a schedule has no run, and
// how many firings waited and never started. It is empty for a schedule
// whose newest firing has its run.
func scheduleNotes(s *client.ScheduleState) []string {
	if s == nil || s.Last.IsZero() {
		return nil
	}
	var notes []string
	firing := "the firing at " + stamp(s.Last)
	switch {
	case s.Error != "":
		notes = append(notes, firing+" did not start: "+s.Error)
	case s.Skipped == app.SkipWaiting:
		notes = append(notes, firing+" waits for "+s.BlockedBy)
	case s.Skipped == app.SkipTooOld:
		notes = append(notes, firing+" is older than prune_after, so it does not start")
	case s.Skipped != "":
		notes = append(notes, firing+" did not start: "+s.Skipped)
	}
	if s.Dropped > 0 {
		notes = append(notes, firings(s.Dropped)+" waited and never started since serve started")
	}
	return notes
}

// firings is "1 firing" or "<n> firings".
func firings(n int) string {
	if n == 1 {
		return "1 firing"
	}
	return fmt.Sprintf("%d firings", n)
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
