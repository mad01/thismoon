package cli

import (
	"os"
	"testing"

	"github.com/mad01/thismoon/services/flows/internal/config/configtest"
)

// TestMain moves the temp dir out of the temp dirs a sandboxed step may
// write, where config.Load refuses the config and state dirs of a config
// with a sandboxed workflow, which serve and doctor load.
func TestMain(m *testing.M) {
	os.Exit(configtest.Main(m))
}
