// Package configtest points csl's config file inside a test's own home, for
// the cli, mcpserver and selfcheck tests that read the default config file.
package configtest

import (
	"testing"

	"github.com/mad01/thismoon/kit/confdir/confdirtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
)

// Isolate moves HOME and the XDG roots under home for the rest of the test
// and clears both config overrides, so config.Load reads
// home/.config/csl/config.yaml. Moving the roots alone is not enough:
// config.Path takes a path pinned with config.SetPath first, then
// CSL_CONFIG, and the config dir only after both. A CSL_CONFIG exported in
// the shell, or a path an earlier test pinned, would point the test at
// another file. confdirtest cannot clear them, since kit does not know csl's
// config package.
func Isolate(t testing.TB, home string) {
	t.Helper()
	confdirtest.Isolate(t, home)
	t.Setenv(config.PathEnv, "")
	config.SetPath("")
}
