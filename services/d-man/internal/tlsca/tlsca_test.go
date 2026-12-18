package tlsca

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mad01/thismoon/services/d-man/internal/atomicfile"
)

func TestEnsureCAPersistsAndReloads(t *testing.T) {
	dir := t.TempDir()

	ca1, err := EnsureCA(dir)
	if err != nil {
		t.Fatalf("EnsureCA (create): %v", err)
	}
	if _, err := os.Stat(CertPath(dir)); err != nil {
		t.Errorf("cert file not written: %v", err)
	}
	// Key file must be private (0600).
	info, err := os.Stat(KeyPath(dir))
	if err != nil {
		t.Fatalf("key file not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key perm = %o, want 600", perm)
	}

	// A second EnsureCA loads the same CA rather than regenerating.
	ca2, err := EnsureCA(dir)
	if err != nil {
		t.Fatalf("EnsureCA (reload): %v", err)
	}
	if ca1.cert.SerialNumber.Cmp(ca2.cert.SerialNumber) != 0 {
		t.Errorf("reloaded CA has different serial; expected the persisted one")
	}
	if !ca1.cert.IsCA {
		t.Errorf("CA cert IsCA = false")
	}
	if ca1.cert.Subject.CommonName != CommonName {
		t.Errorf("CA CN = %q, want %q", ca1.cert.Subject.CommonName, CommonName)
	}
}

// A CA file planted as a symlink makes EnsureCA fail, and nothing is written
// where it points: a dangling key link would otherwise get the new CA key,
// and a cert link would truncate its target, as root.
func TestEnsureCARefusesPlantedSymlinks(t *testing.T) {
	for _, file := range []string{caKeyFile, caCertFile} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			outside := t.TempDir()
			absent := filepath.Join(outside, "absent")
			if err := os.Symlink(absent, filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}
			existing := filepath.Join(outside, "existing")
			if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			other := caCertFile
			if file == caCertFile {
				other = caKeyFile
			}
			if err := os.Symlink(existing, filepath.Join(dir, other)); err != nil {
				t.Fatal(err)
			}

			if _, err := EnsureCA(dir); err == nil {
				t.Fatal("EnsureCA over planted symlinks succeeded, want an error")
			}
			if _, err := os.Lstat(absent); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("EnsureCA created the dangling link's target: %v", err)
			}
			if data, _ := os.ReadFile(existing); string(data) != "keep" {
				t.Errorf("EnsureCA wrote through a link: target holds %q", data)
			}
		})
	}
}

// A CA dir that is a symlink out of its parent is refused before anything is
// written.
func TestEnsureCARefusesDirLeavingItsParent(t *testing.T) {
	parent, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(parent, "ca")
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureCA(dir); err == nil {
		t.Fatal("EnsureCA through a symlinked ca dir succeeded, want an error")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("EnsureCA wrote %d entries through the symlinked dir", len(entries))
	}
}

// A cert left without its key, as a crash between the two writes leaves it,
// is replaced by a fresh pair.
func TestEnsureCAReplacesALoneCert(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(CertPath(dir), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureCA(dir); err != nil {
		t.Fatalf("EnsureCA: %v", err)
	}
	if data, _ := os.ReadFile(CertPath(dir)); string(data) == "stale" {
		t.Error("the stale cert was kept")
	}
	info, err := os.Stat(KeyPath(dir))
	if err != nil {
		t.Fatalf("key not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key perm = %o, want 600", perm)
	}
}

// looseConfigDir returns a config folder that sits in a folder others may
// write, so root may not create entries in it.
func looseConfigDir(t *testing.T) string {
	t.Helper()
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(open, "cfg")
	if err := os.Mkdir(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// As root, EnsureCA writes no CA file and makes no ca dir where its folder
// may not get new entries: with the ca dir there, the parent's MayCreate is
// what stops it, and with it absent, the parent's Mkdir.
func TestEnsureCAAsRootRefusesAFolderOthersMayChange(t *testing.T) {
	for name, caThere := range map[string]bool{"ca dir there": true, "ca dir absent": false} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(looseConfigDir(t), "ca")
			if caThere {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			atomicfile.FakeRootForTest(t)
			_, err := EnsureCA(dir)
			if err == nil || !strings.Contains(err.Error(), "will not create") {
				t.Fatalf("EnsureCA = %v, want a refusal to create", err)
			}
			entries, readErr := os.ReadDir(dir)
			switch {
			case caThere && len(entries) != 0:
				t.Errorf("EnsureCA wrote %d entries in the ca dir", len(entries))
			case !caThere && !errors.Is(readErr, fs.ErrNotExist):
				t.Errorf("EnsureCA made the ca dir (read: %v)", readErr)
			}
		})
	}
}

// As root, a CA that is all there loads even where no new entry may be made.
func TestEnsureCAAsRootLoadsACompleteCA(t *testing.T) {
	dir := filepath.Join(looseConfigDir(t), "ca")
	made, err := EnsureCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	atomicfile.FakeRootForTest(t)
	loaded, err := EnsureCA(dir)
	if err != nil {
		t.Fatalf("EnsureCA as root over a complete CA: %v", err)
	}
	if made.cert.SerialNumber.Cmp(loaded.cert.SerialNumber) != 0 {
		t.Error("EnsureCA as root made a new CA, want the one there loaded")
	}
}

// As root, EnsureCA makes the CA in the user's own config folder: on a first
// start with no ca dir, before the routes file and its folder exist, and in
// a config folder that is a link into a checkout of the same user's.
func TestEnsureCAAsRootInTheUsersFolder(t *testing.T) {
	tests := map[string]func(t *testing.T, home string) string{
		"first start": func(t *testing.T, home string) string {
			cfg := filepath.Join(home, ".config", "d-man")
			if err := os.MkdirAll(cfg, 0o755); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(cfg, "ca")
		},
		"no config folder yet": func(t *testing.T, home string) string {
			return filepath.Join(home, ".config", "d-man", "ca")
		},
		"config folder linked into a checkout": func(t *testing.T, home string) string {
			checkout := filepath.Join(home, "code", "dotfiles", "d-man")
			if err := os.MkdirAll(checkout, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(home, ".config"), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(home, ".config", "d-man")
			if err := os.Symlink(checkout, cfg); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(cfg, "ca")
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			dir := setup(t, t.TempDir())
			atomicfile.FakeRootForTest(t)
			if _, err := EnsureCA(dir); err != nil {
				t.Fatalf("EnsureCA as root: %v", err)
			}
			if _, err := os.Stat(KeyPath(dir)); err != nil {
				t.Errorf("key not written: %v", err)
			}
		})
	}
}

// configured stands in for one routes file: two route hosts (one written with
// capitals, as a route name may be) and two block-list hosts, one an IP
// literal, which the block list accepts.
var configured = []string{"csl.this", "Upper.this", "reddit.com", "127.0.0.1"}

func TestConfiguredNamesGetVerifiedLeaf(t *testing.T) {
	ca := newTestCA(t)
	ca.SetHosts(configured)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)

	// Over a real handshake: route hosts and block-list hosts, in any case.
	for _, name := range []string{"csl.this", "upper.this", "UPPER.this", "reddit.com", "Reddit.COM"} {
		t.Run(name, func(t *testing.T) {
			leaf, err := handshake(t, ca, name)
			if err != nil {
				t.Fatalf("handshake for %q: %v", name, err)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
				t.Errorf("leaf for %q does not verify against CA: %v", name, err)
			}
		})
	}

	// Clients never put an IP literal in SNI, so the IP leaf is checked directly.
	cert, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "127.0.0.1"})
	if err != nil || cert == nil {
		t.Fatalf("GetCertificate(127.0.0.1) = %v, %v; want a leaf", cert, err)
	}
	opts := x509.VerifyOptions{Roots: roots, DNSName: "127.0.0.1"} // matched against IPAddresses
	if _, err := cert.Leaf.Verify(opts); err != nil {
		t.Errorf("IP leaf does not verify against CA: %v", err)
	}
}

func TestGetCertificateCaches(t *testing.T) {
	ca := newTestCA(t)
	ca.SetHosts(configured)
	a, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "reddit.com"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "Reddit.com"})
	if err != nil {
		t.Fatal(err)
	}
	if a == nil || a != b {
		t.Errorf("repeated GetCertificate minted a fresh leaf; expected a cached one")
	}
}

func TestUnknownNameIsRefused(t *testing.T) {
	ca := newTestCA(t)
	ca.SetHosts(configured)
	// No suffix or wildcard matching: a subdomain of a configured host is unknown.
	for _, name := range []string{"unknown.example", "www.reddit.com", "this"} {
		t.Run(name, func(t *testing.T) {
			_, err := handshake(t, ca, name)
			if err == nil || !strings.Contains(err.Error(), "unrecognized name") {
				t.Fatalf("handshake for %q: err = %v, want an unrecognized name alert", name, err)
			}
			cert, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
			if cert != nil || err != nil {
				t.Errorf("GetCertificate(%q) = %v, %v; want nil, nil", name, cert, err)
			}
		})
	}
	if n := cacheSize(ca); n != 0 {
		t.Errorf("cache holds %d leaves after refused handshakes, want 0", n)
	}
}

func TestCacheBoundedByConfiguredNames(t *testing.T) {
	ca := newTestCA(t)
	ca.SetHosts(configured)
	for i := range 200 {
		_, _ = ca.GetCertificate(&tls.ClientHelloInfo{ServerName: fmt.Sprintf("n%d.example", i)})
	}
	for range 2 {
		for _, name := range append([]string{""}, configured...) {
			if _, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err != nil {
				t.Fatalf("GetCertificate(%q): %v", name, err)
			}
		}
	}
	// Every configured name plus the one no-server-name leaf, and nothing else.
	if n, want := cacheSize(ca), len(configured)+1; n != want {
		t.Errorf("cache holds %d leaves, want %d", n, want)
	}
}

func TestSetHostsDropsRemovedNames(t *testing.T) {
	ca := newTestCA(t)
	ca.SetHosts([]string{"keep.this", "gone.this"})
	kept, _ := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "keep.this"})
	if c, _ := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "gone.this"}); c == nil {
		t.Fatal("no leaf for configured gone.this")
	}

	ca.SetHosts([]string{"keep.this"}) // a routes reload that removed gone.this

	if n := cacheSize(ca); n != 1 {
		t.Errorf("cache holds %d leaves after the reload, want 1", n)
	}
	if c, _ := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "keep.this"}); c != kept {
		t.Errorf("a name still configured lost its cached leaf on reload")
	}
	if c, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "gone.this"}); c != nil ||
		err != nil {
		t.Errorf("GetCertificate(gone.this) after removal = %v, %v; want nil, nil", c, err)
	}
}

func TestGetCertificateConcurrent(t *testing.T) {
	ca := newTestCA(t)
	ca.SetHosts(configured)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for j := range 50 {
				for _, name := range []string{configured[j%len(configured)], fmt.Sprintf("x%d-%d.example", i, j), ""} {
					if _, err := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: name}); err != nil {
						t.Errorf("GetCertificate(%q): %v", name, err)
					}
				}
			}
		})
	}
	wg.Go(func() { // routes reloads racing the handshakes
		for j := range 50 {
			if j%2 == 0 {
				ca.SetHosts(configured[:1])
			} else {
				ca.SetHosts(configured)
			}
		}
	})
	wg.Wait()
	if n, limit := cacheSize(ca), len(configured)+1; n > limit {
		t.Errorf("cache holds %d leaves, want at most %d", n, limit)
	}
}

func newTestCA(t *testing.T) *CA {
	t.Helper()
	ca, err := EnsureCA(t.TempDir())
	if err != nil {
		t.Fatalf("EnsureCA: %v", err)
	}
	return ca
}

func cacheSize(ca *CA) int {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	return len(ca.leaves)
}

// handshake runs one real TLS handshake against ca on an ephemeral loopback
// port and returns the leaf the client was served. sni "" sends no server name
// (the client dials an IP literal, which never goes in SNI). The client skips
// verification; callers that care verify the leaf against the CA themselves.
func handshake(t *testing.T, ca *CA, sni string) (*x509.Certificate, error) {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: ca.GetCertificate})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.(*tls.Conn).Handshake()
		_ = conn.Close()
	}()
	conn, err := tls.Dial("tcp", ln.Addr().String(),
		&tls.Config{ServerName: sni, InsecureSkipVerify: true})
	if err != nil {
		<-done
		return nil, err
	}
	leaf := conn.ConnectionState().PeerCertificates[0]
	_ = conn.Close()
	<-done
	return leaf, nil
}

// A client with no server name (it dialed 127.0.0.1) gets the one localhost
// leaf whatever the routes say, as it did before names were limited; an
// explicit "localhost" gets the same leaf.
func TestGetCertificateEmptySNI(t *testing.T) {
	ca := newTestCA(t) // no SetHosts: the fallback needs no configured name
	leaf, err := handshake(t, ca, "")
	if err != nil {
		t.Fatalf("handshake with no server name: %v", err)
	}
	if leaf.Subject.CommonName != "localhost" {
		t.Errorf("empty-SNI leaf CN = %q, want localhost", leaf.Subject.CommonName)
	}
	empty, _ := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: ""})
	named, _ := ca.GetCertificate(&tls.ClientHelloInfo{ServerName: "localhost"})
	if empty == nil || empty != named {
		t.Errorf("empty and explicit localhost got different leaves: %p, %p", empty, named)
	}
	if n := cacheSize(ca); n != 1 {
		t.Errorf("cache holds %d leaves, want 1", n)
	}
}
