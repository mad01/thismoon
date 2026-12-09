package cobratest

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// values holds what the flags of newTree bind to.
type values struct {
	verbose bool
	name    string
	count   int
	kinds   []string
	tags    []string
}

// newTree builds a root with a persistent flag and a run command with one
// flag of each kind ResetFlags handles, all bound to v.
func newTree(v *values) *cobra.Command {
	root := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(io.Discard)
	root.PersistentFlags().BoolVar(&v.verbose, "verbose", false, "")
	run := &cobra.Command{Use: "run", RunE: func(*cobra.Command, []string) error { return nil }}
	run.Flags().StringVar(&v.name, "name", "fresh", "")
	run.Flags().IntVar(&v.count, "count", 3, "")
	run.Flags().StringSliceVar(&v.kinds, "kind", nil, "")
	run.Flags().StringArrayVar(&v.tags, "tag", nil, "")
	root.AddCommand(run)
	return root
}

func execute(t *testing.T, root *cobra.Command, args ...string) {
	t.Helper()
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		t.Fatalf("execute %v: %v", args, err)
	}
}

// TestResetFlagsRestoresDefaults runs the tree with every flag set, resets
// it, and runs it again. The second run must see what a fresh process sees:
// defaults, no Changed marks, and lists that hold only the new items.
func TestResetFlagsRestoresDefaults(t *testing.T) {
	var v values
	root := newTree(&v)
	execute(t, root, "run", "--verbose", "--name", "used", "--count", "9",
		"--kind", "a", "--tag", "x")

	ResetFlags(t, root)

	if v.verbose || v.name != "fresh" || v.count != 3 || len(v.kinds) != 0 || len(v.tags) != 0 {
		t.Errorf("after the reset: %+v, want the defaults", v)
	}
	run, _, err := root.Find([]string{"run"})
	if err != nil {
		t.Fatalf("find run: %v", err)
	}
	for _, name := range []string{"verbose", "name", "count", "kind", "tag"} {
		if run.Flags().Changed(name) || root.PersistentFlags().Changed(name) {
			t.Errorf("--%s still marked Changed after the reset", name)
		}
	}

	execute(t, root, "run", "--kind", "b", "--tag", "y")
	if !slices.Equal(v.kinds, []string{"b"}) || !slices.Equal(v.tags, []string{"y"}) {
		t.Errorf("second run: kinds %q, tags %q; want only the new items", v.kinds, v.tags)
	}
}

// TestResetFlagsAtCleanup: a subtest that dirties the flags after the reset
// leaves the defaults behind once it ends.
func TestResetFlagsAtCleanup(t *testing.T) {
	var v values
	root := newTree(&v)
	t.Run("dirty", func(t *testing.T) {
		ResetFlags(t, root)
		execute(t, root, "run", "--name", "used", "--kind", "a")
	})
	if v.name != "fresh" || len(v.kinds) != 0 {
		t.Errorf("after the subtest: name %q, kinds %q; want the defaults", v.name, v.kinds)
	}
}

// recordingTB stands in for the test ResetFlags fails, so the failure can
// be checked instead of ending this test.
type recordingTB struct {
	testing.TB
	fatal string
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	if r.fatal == "" {
		r.fatal = fmt.Sprintf(format, args...)
	}
}

// TestResetFlagsFailsOnListDefault: a list flag with items in its default
// cannot be restored, so ResetFlags fails the test and names the flag.
func TestResetFlagsFailsOnListDefault(t *testing.T) {
	var kinds []string
	root := &cobra.Command{Use: "root"}
	root.Flags().StringSliceVar(&kinds, "kind", []string{"a"}, "")
	tb := &recordingTB{TB: t}

	ResetFlags(tb, root)

	if !strings.Contains(tb.fatal, "--kind") {
		t.Errorf("ResetFlags on a list default: fatal = %q, want it to name --kind", tb.fatal)
	}
}
