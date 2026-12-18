package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/services/d-man/internal/tlsca"
)

// fakeTrust replaces trustCert for the test, recording the path it was handed
// and what that file held at the time.
func fakeTrust(t *testing.T) (path *string, content *[]byte) {
	t.Helper()
	var gotPath string
	var gotContent []byte
	old := trustCert
	trustCert = func(_ *cobra.Command, certPath string) error {
		gotPath = certPath
		data, err := os.ReadFile(certPath)
		gotContent = data
		return err
	}
	t.Cleanup(func() { trustCert = old })
	return &gotPath, &gotContent
}

// ca install hands the trust tool a copy of the cert EnsureCA returned, in a
// directory of its own, not the cert's path in the user's config directory:
// that name can be swapped before the tool reads it.
func TestCAInstallTrustsACopyOutsideTheConfigDir(t *testing.T) {
	configDir := t.TempDir()
	setFlag(t, &flagConfig, filepath.Join(configDir, "routes.toml"))
	setFlag(t, &flagCADir, "")
	t.Setenv("TMPDIR", t.TempDir())
	handed, content := fakeTrust(t)

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := runCAInstall(cmd, nil); err != nil {
		t.Fatalf("runCAInstall: %v", err)
	}

	ca, err := tlsca.EnsureCA(filepath.Join(configDir, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(*content, ca.CertPEM()) {
		t.Errorf("trust tool got %q, want the CA cert EnsureCA returned", *content)
	}
	if rel, err := filepath.Rel(configDir, *handed); err == nil && !strings.HasPrefix(rel, "..") {
		t.Errorf("trust tool got %s, inside the config directory %s", *handed, configDir)
	}
	if _, err := os.Stat(filepath.Dir(*handed)); !os.IsNotExist(err) {
		t.Errorf("the copy's directory %s is still there (err %v)", filepath.Dir(*handed), err)
	}
}

// As root, ca install makes the copy's directory under the fixed parent, not
// under $TMPDIR: sudo -E keeps the user's TMPDIR, a folder they can rename
// root's directory out of before the trust tool reads the copy.
func TestCAInstallAsRootCopiesUnderTheFixedParent(t *testing.T) {
	configDir := t.TempDir()
	setFlag(t, &flagConfig, filepath.Join(configDir, "routes.toml"))
	setFlag(t, &flagCADir, "")
	userTmp := t.TempDir()
	t.Setenv("TMPDIR", userTmp)
	parent := t.TempDir()
	setFlag(t, &rootTempParent, parent)
	oldEUID := geteuid
	geteuid = func() int { return 0 }
	t.Cleanup(func() { geteuid = oldEUID })
	handed, _ := fakeTrust(t)

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := runCAInstall(cmd, nil); err != nil {
		t.Fatalf("runCAInstall: %v", err)
	}
	if got := filepath.Dir(filepath.Dir(*handed)); got != parent {
		t.Errorf("trust tool got %s, want a directory directly under %s (TMPDIR is %s)",
			*handed, parent, userTmp)
	}
}
