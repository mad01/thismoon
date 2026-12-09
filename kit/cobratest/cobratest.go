// Package cobratest puts a cobra command tree back to its flag defaults
// between Execute calls in one test binary.
//
// cobra parses every run's flags into the same pflag values, bound to the
// same package variables, and never resets them. Without a reset, a value one
// test passes, and the flag's Changed mark, carries into the next test that
// runs the tree. A real invocation never sees this, since each one is a
// fresh process.
package cobratest

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// emptyList is the default pflag prints for a list flag with no items.
const emptyList = "[]"

// ResetFlags sets every flag in root's tree back to its default and clears
// its Changed mark, now and again when t ends. The test starts from what a
// fresh process sees and leaves the same behind. The tree is shared state,
// so tests that run it must not run in parallel.
//
// A list flag with a non-empty default fails t: after its first Set, pflag
// appends to the list instead of replacing it, and nothing outside the flag
// can undo that.
func ResetFlags(t testing.TB, root *cobra.Command) {
	t.Helper()
	resetTree(t, root)
	t.Cleanup(func() { resetTree(t, root) })
}

// resetTree resets the flags cmd defines, local and persistent, then those
// of every command below it.
func resetTree(t testing.TB, cmd *cobra.Command) {
	t.Helper()
	cmd.Flags().VisitAll(func(f *pflag.Flag) { resetFlag(t, f) })
	cmd.PersistentFlags().VisitAll(func(f *pflag.Flag) { resetFlag(t, f) })
	for _, sub := range cmd.Commands() {
		resetTree(t, sub)
	}
}

// resetFlag puts f's value back to its default and clears its Changed mark.
func resetFlag(t testing.TB, f *pflag.Flag) {
	t.Helper()
	f.Changed = false
	list, isList := f.Value.(pflag.SliceValue)
	if !isList {
		if err := f.Value.Set(f.DefValue); err != nil {
			t.Fatalf("cobratest: reset --%s to %q: %v", f.Name, f.DefValue, err)
		}
		return
	}
	if f.DefValue != emptyList {
		t.Fatalf("cobratest: --%s defaults to the list %s, which a reset cannot restore",
			f.Name, f.DefValue)
		return
	}
	if err := list.Replace(nil); err != nil {
		t.Fatalf("cobratest: reset --%s to an empty list: %v", f.Name, err)
	}
}
