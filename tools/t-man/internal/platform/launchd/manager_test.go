package launchd

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mad01/thismoon/tools/t-man/internal/service"
)

// newTestManager returns a Manager confined to a per-test temp plist dir with
// launchctl stubbed out, so no test can ever touch the real
// ~/Library/LaunchAgents or the live launchd session. A test that ran
// Manager.Reconcile against the real home dir once deleted every managed
// service on the machine (mad01/issues#12) — always use this helper.
func newTestManager(t *testing.T) *Manager {
	t.Helper()
	return &Manager{
		launchctl: &LaunchctlClient{execCommand: mockExecCommand("", nil)},
		version:   "1.0.0",
		userMode:  true,
		plistDir:  t.TempDir(),
	}
}

// writeManagedPlist generates a t-man-managed plist for def and writes it
// into the manager's injected plist dir.
func writeManagedPlist(t *testing.T, mgr *Manager, def *service.Definition) string {
	t.Helper()
	data, err := GeneratePlist(def, mgr.version)
	if err != nil {
		t.Fatalf("GeneratePlist() error = %v", err)
	}
	path := filepath.Join(mgr.plistDir, def.Name+".plist")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("failed to write plist: %v", err)
	}
	return path
}

// launchctlRecorder is a launchctl fake that records each call and succeeds
// without running launchctl.
type launchctlRecorder struct {
	calls [][]string
}

func (r *launchctlRecorder) command(_ context.Context, name string, args ...string) *exec.Cmd {
	r.calls = append(r.calls, append([]string{name}, args...))
	return exec.Command("true")
}

// recordLaunchctl swaps mgr's launchctl for a recorder and returns it.
func recordLaunchctl(mgr *Manager) *launchctlRecorder {
	rec := &launchctlRecorder{}
	mgr.launchctl = &LaunchctlClient{execCommand: rec.command}
	return rec
}

func TestNewManager(t *testing.T) {
	tests := []struct {
		name     string
		version  string
		userMode bool
	}{
		{
			name:     "create user mode manager",
			version:  "1.0.0",
			userMode: true,
		},
		{
			name:     "create system mode manager",
			version:  "1.0.0",
			userMode: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := NewManager(tt.version, tt.userMode)
			if mgr == nil {
				t.Fatal("NewManager() returned nil")
			}
			if mgr.version != tt.version {
				t.Errorf("version = %s, want %s", mgr.version, tt.version)
			}
			if mgr.userMode != tt.userMode {
				t.Errorf("userMode = %v, want %v", mgr.userMode, tt.userMode)
			}
		})
	}
}

func TestGetPlistDir(t *testing.T) {
	tests := []struct {
		name     string
		userMode bool
		wantErr  bool
	}{
		{
			name:     "user mode plist directory",
			userMode: true,
			wantErr:  false,
		},
		{
			name:     "system mode plist directory",
			userMode: false,
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := NewManager("1.0.0", tt.userMode)
			dir, err := mgr.getPlistDir()
			if (err != nil) != tt.wantErr {
				t.Errorf("getPlistDir() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr && dir == "" {
				t.Error("getPlistDir() returned empty directory")
			}

			if tt.userMode {
				homeDir, _ := os.UserHomeDir()
				expectedDir := filepath.Join(homeDir, UserLaunchAgentsDir)
				if dir != expectedDir {
					t.Errorf("getPlistDir() = %s, want %s", dir, expectedDir)
				}
			} else {
				if dir != SystemLaunchDaemonsDir {
					t.Errorf("getPlistDir() = %s, want %s", dir, SystemLaunchDaemonsDir)
				}
			}
		})
	}
}

func TestGetPlistDir_Override(t *testing.T) {
	mgr := newTestManager(t)
	dir, err := mgr.getPlistDir()
	if err != nil {
		t.Fatalf("getPlistDir() error = %v", err)
	}
	if dir != mgr.plistDir {
		t.Errorf("getPlistDir() = %s, want injected dir %s", dir, mgr.plistDir)
	}
}

func TestGetPlistPath(t *testing.T) {
	mgr := newTestManager(t)

	tests := []struct {
		name        string
		serviceName string
		wantErr     bool
	}{
		{
			name:        "valid service name",
			serviceName: "test-service",
			wantErr:     false,
		},
		{
			name:        "service name with dots",
			serviceName: "com.example.service",
			wantErr:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, err := mgr.getPlistPath(tt.serviceName)
			if (err != nil) != tt.wantErr {
				t.Errorf("getPlistPath() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !tt.wantErr {
				if path == "" {
					t.Error("getPlistPath() returned empty path")
				}
				if filepath.Ext(path) != ".plist" {
					t.Errorf("getPlistPath() = %s, want .plist extension", path)
				}
			}
		})
	}
}

func TestPlistToDefinition(t *testing.T) {
	mgr := newTestManager(t)

	tests := []struct {
		name  string
		plist *LaunchdPlist
		want  *service.Definition
	}{
		{
			name: "minimal plist",
			plist: &LaunchdPlist{
				Label:            "test-service",
				ProgramArguments: []string{"/usr/bin/echo"},
				RunAtLoad:        true,
				KeepAlive:        false,
			},
			want: &service.Definition{
				Name:      "test-service",
				Command:   "/usr/bin/echo",
				Args:      nil,
				RunAtLoad: true,
				KeepAlive: false,
			},
		},
		{
			name: "plist with all fields",
			plist: &LaunchdPlist{
				Label:                "test-service",
				ProgramArguments:     []string{"/usr/bin/echo", "hello", "world"},
				WorkingDirectory:     "/tmp",
				EnvironmentVariables: map[string]string{"FOO": "bar"},
				RunAtLoad:            true,
				KeepAlive:            true,
				StandardOutPath:      "/tmp/out.log",
				StandardErrorPath:    "/tmp/err.log",
			},
			want: &service.Definition{
				Name:            "test-service",
				Command:         "/usr/bin/echo",
				Args:            []string{"hello", "world"},
				WorkingDir:      "/tmp",
				Environment:     map[string]string{"FOO": "bar"},
				RunAtLoad:       true,
				KeepAlive:       true,
				StandardOutPath: "/tmp/out.log",
				StandardErrPath: "/tmp/err.log",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mgr.plistToDefinition(tt.plist)

			if got.Name != tt.want.Name {
				t.Errorf("Name = %s, want %s", got.Name, tt.want.Name)
			}
			if got.Command != tt.want.Command {
				t.Errorf("Command = %s, want %s", got.Command, tt.want.Command)
			}
			if len(got.Args) != len(tt.want.Args) {
				t.Errorf("len(Args) = %d, want %d", len(got.Args), len(tt.want.Args))
			}
			if got.WorkingDir != tt.want.WorkingDir {
				t.Errorf("WorkingDir = %s, want %s", got.WorkingDir, tt.want.WorkingDir)
			}
			if got.RunAtLoad != tt.want.RunAtLoad {
				t.Errorf("RunAtLoad = %v, want %v", got.RunAtLoad, tt.want.RunAtLoad)
			}
			if got.KeepAlive != tt.want.KeepAlive {
				t.Errorf("KeepAlive = %v, want %v", got.KeepAlive, tt.want.KeepAlive)
			}
		})
	}
}

func TestListEmpty(t *testing.T) {
	mgr := newTestManager(t)

	definitions, err := mgr.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if definitions == nil {
		t.Fatal("List() returned nil, want non-nil slice")
	}
	if len(definitions) != 0 {
		t.Errorf("List() returned %d definitions, want 0", len(definitions))
	}
}

func TestListWithServices(t *testing.T) {
	mgr := newTestManager(t)

	def := &service.Definition{
		Name:      "test-service",
		Command:   "/usr/bin/true",
		RunAtLoad: true,
		KeepAlive: false,
	}
	writeManagedPlist(t, mgr, def)

	definitions, err := mgr.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(definitions) != 1 {
		t.Fatalf("List() returned %d definitions, want 1", len(definitions))
	}
	if definitions[0].Name != def.Name {
		t.Errorf("Name = %s, want %s", definitions[0].Name, def.Name)
	}
	if definitions[0].Command != def.Command {
		t.Errorf("Command = %s, want %s", definitions[0].Command, def.Command)
	}
}

func TestGet(t *testing.T) {
	mgr := newTestManager(t)

	def := &service.Definition{
		Name:      "get-service",
		Command:   "/usr/bin/true",
		RunAtLoad: true,
	}
	writeManagedPlist(t, mgr, def)

	got, err := mgr.Get(context.Background(), "get-service")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.Name != def.Name {
		t.Errorf("Name = %s, want %s", got.Name, def.Name)
	}
	if got.Command != def.Command {
		t.Errorf("Command = %s, want %s", got.Command, def.Command)
	}
}

func TestGetNotFound(t *testing.T) {
	mgr := newTestManager(t)

	_, err := mgr.Get(context.Background(), "nonexistent-service-12345")
	if err == nil {
		t.Error("Get() expected error for nonexistent service, got nil")
	}
}

// linkPlist puts a symlink at name's plist path in mgr's plist dir and
// returns its target, a path outside that dir. The target holds content, or
// does not exist when content is nil.
func linkPlist(t *testing.T, mgr *Manager, name string, content []byte) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "target.plist")
	if content != nil {
		if err := os.WriteFile(target, content, 0o644); err != nil {
			t.Fatalf("failed to write symlink target: %v", err)
		}
	}
	if err := os.Symlink(target, filepath.Join(mgr.plistDir, name+".plist")); err != nil {
		t.Fatalf("failed to create symlink: %v", err)
	}
	return target
}

// assertContent fails the test unless the file at path holds want.
func assertContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s = %q, want %q", path, got, want)
	}
}

func TestCreateService_PlistAlreadyExists(t *testing.T) {
	mgr := newTestManager(t)
	rec := recordLaunchctl(mgr)
	existing := []byte("existing plist")
	plistPath := filepath.Join(mgr.plistDir, "test-service.plist")
	if err := os.WriteFile(plistPath, existing, 0o644); err != nil {
		t.Fatalf("failed to write existing plist: %v", err)
	}

	def := &service.Definition{Name: "test-service", Command: "/usr/bin/true"}
	if err := mgr.Create(context.Background(), def); err == nil {
		t.Fatal("Create() over an existing plist: want error, got nil")
	}
	assertContent(t, plistPath, existing)
	if len(rec.calls) != 0 {
		t.Errorf("launchctl calls = %v, want none", rec.calls)
	}
}

func TestCreateService_SymlinkAtTarget(t *testing.T) {
	tests := []struct {
		name    string
		content []byte // symlink target content; nil leaves the symlink dangling
	}{
		{name: "symlink to an existing file", content: []byte("target content")},
		{name: "dangling symlink", content: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := newTestManager(t)
			rec := recordLaunchctl(mgr)
			target := linkPlist(t, mgr, "evil-service", tt.content)

			def := &service.Definition{Name: "evil-service", Command: "/usr/bin/true"}
			if err := mgr.Create(context.Background(), def); err == nil {
				t.Fatal("Create() through a symlink: want error, got nil")
			}
			if tt.content != nil {
				assertContent(t, target, tt.content)
			} else if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Errorf("Create() wrote through the dangling symlink to %s", target)
			}
			if len(rec.calls) != 0 {
				t.Errorf("launchctl calls = %v, want none", rec.calls)
			}
		})
	}
}

func TestUpdateService_SymlinkRejection(t *testing.T) {
	mgr := newTestManager(t)
	rec := recordLaunchctl(mgr)
	content := []byte("real content")
	target := linkPlist(t, mgr, "linked-service", content)

	def := &service.Definition{Name: "linked-service", Command: "/usr/bin/true"}
	if err := mgr.Update(context.Background(), def); err == nil {
		t.Fatal("Update() through a symlink: want error, got nil")
	}
	fi, err := os.Lstat(filepath.Join(mgr.plistDir, "linked-service.plist"))
	if err != nil {
		t.Fatalf("Lstat() error = %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Error("Update() replaced the symlink with a regular file")
	}
	assertContent(t, target, content)
	if len(rec.calls) != 0 {
		t.Errorf("launchctl calls = %v, want none", rec.calls)
	}
}

// TestUpdateService_RollbackReportsReloadOutcome: when the updated plist
// fails to load, the old plist is restored and loaded again. The error claims
// a rollback only when that reload worked; when it fails too, the error says
// the service is not loaded. launchctl is faked and never run.
func TestUpdateService_RollbackReportsReloadOutcome(t *testing.T) {
	tests := []struct {
		name        string
		reloadFails bool
		want        string
		notWant     string
	}{
		{"reload works", false, "rolled back to previous version", "not loaded"},
		{"reload fails", true, "the service is not loaded", "rolled back"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := newTestManager(t)
			loads := 0
			mgr.launchctl = &LaunchctlClient{
				execCommand: func(_ context.Context, _ string, args ...string) *exec.Cmd {
					if len(args) > 0 && args[0] == "load" {
						loads++
						if loads == 1 || tt.reloadFails {
							return exec.Command("sh", "-c", "exit 1")
						}
					}
					return exec.Command("sh", "-c", "exit 0")
				},
			}
			plistPath := writeManagedPlist(
				t,
				mgr,
				&service.Definition{Name: "svc-update", Command: "/usr/bin/true"},
			)
			oldContent, err := os.ReadFile(plistPath)
			if err != nil {
				t.Fatal(err)
			}

			err = mgr.Update(
				t.Context(),
				&service.Definition{Name: "svc-update", Command: "/usr/bin/false"},
			)
			if err == nil {
				t.Fatal("Update() error = nil, want a load failure")
			}
			if msg := err.Error(); !strings.Contains(msg, tt.want) ||
				strings.Contains(msg, tt.notWant) {
				t.Errorf("Update() error = %q, want %q and not %q", msg, tt.want, tt.notWant)
			}
			if got, _ := os.ReadFile(plistPath); !bytes.Equal(got, oldContent) {
				t.Error("previous plist not restored")
			}
		})
	}
}

// TestUpdateService_FailedRenameReportsReloadOutcome: when the staged plist
// cannot be renamed into place, the previous plist is still on disk and is
// loaded again. The error says whether that reload worked. launchctl is faked
// and never run; the fake unload deletes the staged file so the rename fails.
func TestUpdateService_FailedRenameReportsReloadOutcome(t *testing.T) {
	tests := []struct {
		name        string
		reloadFails bool
		want        string
		notWant     string
	}{
		{"reload works", false, "previous version reloaded", "not loaded"},
		{"reload fails", true, "the service is not loaded", "previous version reloaded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := newTestManager(t)
			plistPath := writeManagedPlist(
				t,
				mgr,
				&service.Definition{Name: "svc-rename", Command: "/usr/bin/true"},
			)
			oldContent, err := os.ReadFile(plistPath)
			if err != nil {
				t.Fatal(err)
			}
			loads := 0
			mgr.launchctl = &LaunchctlClient{
				execCommand: func(_ context.Context, _ string, args ...string) *exec.Cmd {
					switch {
					case len(args) > 0 && args[0] == "unload":
						removeAllBut(t, mgr.plistDir, plistPath)
					case len(args) > 0 && args[0] == "load":
						loads++
						if tt.reloadFails {
							return exec.Command("sh", "-c", "exit 1")
						}
					}
					return exec.Command("sh", "-c", "exit 0")
				},
			}

			err = mgr.Update(
				t.Context(),
				&service.Definition{Name: "svc-rename", Command: "/usr/bin/false"},
			)
			if err == nil {
				t.Fatal("Update() error = nil, want a rename failure")
			}
			if msg := err.Error(); !strings.Contains(msg, tt.want) ||
				strings.Contains(msg, tt.notWant) {
				t.Errorf("Update() error = %q, want %q and not %q", msg, tt.want, tt.notWant)
			}
			if loads != 1 {
				t.Errorf("launchctl load calls = %d, want 1 for the previous plist", loads)
			}
			assertContent(t, plistPath, oldContent)
		})
	}
}

// removeAllBut deletes every entry in dir except keep.
func removeAllBut(t *testing.T, dir, keep string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	for _, e := range entries {
		if path := filepath.Join(dir, e.Name()); path != keep {
			if err := os.Remove(path); err != nil {
				t.Fatalf("Remove() error = %v", err)
			}
		}
	}
}

func TestDeleteService_NonexistentPlist(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	err := mgr.Delete(ctx, "nonexistent-service-xyz-12345")
	if err == nil {
		t.Error("Delete() should return error for nonexistent plist")
	}
}

// TestRestartReregistersService pins the restart contract: restart must
// re-register the job (launchctl unload then load -w on the plist), not
// stop/start — only re-registration clears the "spawn scheduled" EX_CONFIG
// wedge that hits KeepAlive agents after a binary replacement. The unload
// is best-effort: a failing unload must not prevent the load.
func TestRestartReregistersService(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	var calls [][]string
	mgr.launchctl = &LaunchctlClient{
		execCommand: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			calls = append(calls, append([]string{name}, args...))
			if len(args) > 0 && args[0] == "unload" {
				return exec.Command("sh", "-c", "exit 1") // unload failure is tolerated
			}
			return exec.Command("echo")
		},
	}

	plistPath := writeManagedPlist(
		t,
		mgr,
		&service.Definition{Name: "svc-wedged", Command: "/usr/bin/true"},
	)

	if err := mgr.Restart(ctx, "svc-wedged"); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}

	want := [][]string{
		{"launchctl", "unload", plistPath},
		{"launchctl", "load", "-w", plistPath},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("launchctl calls = %v, want %v", calls, want)
	}
}

func TestRestartUnknownService(t *testing.T) {
	mgr := newTestManager(t)
	if err := mgr.Restart(context.Background(), "no-such-service"); err == nil {
		t.Error("Restart() on an unknown service must error, got nil")
	}
}

func TestDeleteService_RemovesOnlyNamedService(t *testing.T) {
	mgr := newTestManager(t)
	ctx := context.Background()

	writeManagedPlist(t, mgr, &service.Definition{Name: "svc-a", Command: "/usr/bin/true"})
	keepPath := writeManagedPlist(
		t,
		mgr,
		&service.Definition{Name: "svc-b", Command: "/usr/bin/true"},
	)

	if err := mgr.Delete(ctx, "svc-a"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	if _, err := os.Stat(filepath.Join(mgr.plistDir, "svc-a.plist")); !os.IsNotExist(err) {
		t.Error("svc-a.plist should be removed")
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Errorf("svc-b.plist should be untouched: %v", err)
	}
}

func TestDeleteService_SymlinkHandling(t *testing.T) {
	mgr := newTestManager(t)
	content := []byte("real content")
	target := linkPlist(t, mgr, "linked-service", content)

	if err := mgr.Delete(context.Background(), "linked-service"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	plistPath := filepath.Join(mgr.plistDir, "linked-service.plist")
	if _, err := os.Lstat(plistPath); !os.IsNotExist(err) {
		t.Error("Delete() left the symlink in place")
	}
	assertContent(t, target, content)
}

// TestListMissingDirectory covers a machine with no LaunchAgents dir yet:
// List reports no services instead of an error. TestListEmpty covers an
// empty dir.
func TestListMissingDirectory(t *testing.T) {
	mgr := newTestManager(t)
	mgr.plistDir = filepath.Join(mgr.plistDir, "LaunchAgents")

	definitions, err := mgr.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if definitions == nil {
		t.Fatal("List() returned nil, want non-nil slice")
	}
	if len(definitions) != 0 {
		t.Errorf("List() returned %d definitions, want 0", len(definitions))
	}
}

func TestListDirectoryWithMixedFiles(t *testing.T) {
	mgr := newTestManager(t)

	// Create a valid t-man managed plist
	writeManagedPlist(
		t,
		mgr,
		&service.Definition{Name: "valid-service", Command: "/usr/bin/true", RunAtLoad: true},
	)

	// Create a non-plist file (should be skipped)
	if err := os.WriteFile(filepath.Join(mgr.plistDir, "readme.txt"), []byte("not a plist"), 0o644); err != nil {
		t.Fatalf("Failed to write non-plist file: %v", err)
	}

	// Create a corrupted plist file (should be skipped with warning)
	if err := os.WriteFile(filepath.Join(mgr.plistDir, "corrupted.plist"), []byte("not valid xml"), 0o644); err != nil {
		t.Fatalf("Failed to write corrupted plist: %v", err)
	}

	// Create a non-managed plist (should be skipped)
	nonManagedPlist := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>com.other.service</string>
	<key>ProgramArguments</key>
	<array>
		<string>/usr/bin/echo</string>
	</array>
</dict>
</plist>`)
	if err := os.WriteFile(filepath.Join(mgr.plistDir, "non-managed.plist"), nonManagedPlist, 0o644); err != nil {
		t.Fatalf("Failed to write non-managed plist: %v", err)
	}

	// Create a subdirectory (should be skipped)
	if err := os.MkdirAll(filepath.Join(mgr.plistDir, "subdir"), 0o755); err != nil {
		t.Fatalf("Failed to create subdir: %v", err)
	}

	definitions, err := mgr.List(context.Background())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(definitions) != 1 {
		t.Fatalf("List() returned %d definitions, want 1", len(definitions))
	}
	if definitions[0].Name != "valid-service" {
		t.Errorf("Name = %s, want valid-service", definitions[0].Name)
	}
}

func TestPlistToDefinition_EmptyProgramArguments(t *testing.T) {
	mgr := newTestManager(t)

	plist := &LaunchdPlist{
		Label:            "empty-args-service",
		ProgramArguments: []string{},
	}

	def := mgr.plistToDefinition(plist)
	if def.Command != "" {
		t.Errorf("Expected empty command for empty ProgramArguments, got %q", def.Command)
	}
	if def.Args != nil {
		t.Errorf("Expected nil args for empty ProgramArguments, got %v", def.Args)
	}
}

func TestPlistToDefinition_SingleProgramArgument(t *testing.T) {
	mgr := newTestManager(t)

	plist := &LaunchdPlist{
		Label:            "single-arg-service",
		ProgramArguments: []string{"/usr/bin/echo"},
	}

	def := mgr.plistToDefinition(plist)
	if def.Command != "/usr/bin/echo" {
		t.Errorf("Command = %q, want /usr/bin/echo", def.Command)
	}
	if def.Args != nil {
		t.Errorf("Args should be nil for single ProgramArgument, got %v", def.Args)
	}
}
