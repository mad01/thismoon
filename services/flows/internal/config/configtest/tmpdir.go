// Package configtest holds test helpers for packages whose tests load a
// config with config.Load.
package configtest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// standIn is the directory Main makes the test temp dir in. A sandboxed
// step may not write it, unlike the temp dirs.
const standIn = "/var/tmp"

// stepTemp is the temp dir the process had before Main moved it.
var stepTemp = os.TempDir()

// Main runs m with TMPDIR in a new directory under /var/tmp, which it
// removes after, and returns m's exit code. config.Load refuses a config
// with a sandboxed workflow when its config dir or state dir lies inside a
// directory every sandboxed step may write, the temp dirs among them; so
// the dirs a test makes with t.TempDir must lie elsewhere. The refusal
// itself is not changed: a test that wants it uses StepTemp.
func Main(m *testing.M) int {
	dir, err := os.MkdirTemp(standIn, "flows-test-")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "configtest: make the test temp dir in %s: %v\n", standIn, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Setenv("TMPDIR", dir); err != nil {
		fmt.Fprintf(os.Stderr, "configtest: set TMPDIR: %v\n", err)
		return 1
	}
	return m.Run()
}

// StepTemp returns a new directory, removed when the test ends, in the
// temp dir the process had before Main: on a Mac, one inside a directory
// every sandboxed step may write.
func StepTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(stepTemp, "flows-step-temp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
