package mcpserver

import (
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/sealtest"
)

// TestMain runs the package's tests with HOME and the XDG roots in a temp
// folder, so no test reaches the real csl config or state.
func TestMain(m *testing.M) { sealtest.Main(m) }
