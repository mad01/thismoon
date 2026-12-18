package engine_test

import (
	"os/exec"
	"strings"
	"testing"
)

// shellPackages are what an importer of the engine must not pull in: csl's
// search server, semantic search and the shells around them, and the CLI
// library (docs/adr/0064). Each also covers the packages under it.
var shellPackages = []string{
	"github.com/mad01/thismoon/services/csl/internal/daemon",
	"github.com/mad01/thismoon/services/csl/internal/semantic",
	"github.com/mad01/thismoon/services/csl/internal/lexical",
	"github.com/mad01/thismoon/services/csl/internal/cli",
	"github.com/mad01/thismoon/services/csl/internal/mcpserver",
	"github.com/mad01/thismoon/services/csl/internal/web",
	"github.com/spf13/cobra",
}

func TestImportsNoShellPackage(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		for _, banned := range shellPackages {
			if dep == banned || strings.HasPrefix(dep, banned+"/") {
				t.Errorf(
					"the engine depends on %s; run go list -deps to find the import chain",
					dep,
				)
			}
		}
	}
}
