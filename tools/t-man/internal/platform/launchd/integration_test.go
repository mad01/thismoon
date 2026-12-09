package launchd

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mad01/thismoon/tools/t-man/internal/reconcile"
	"github.com/mad01/thismoon/tools/t-man/internal/service"
)

func TestIntegration_PlistGenerationAndParsing(t *testing.T) {
	tmpDir := t.TempDir()
	execPath := filepath.Join(tmpDir, "test-exec")
	if err := os.WriteFile(execPath, []byte("#!/bin/sh\necho test"), 0o755); err != nil {
		t.Fatalf("Failed to create test executable: %v", err)
	}

	tests := []struct {
		name string
		def  *service.Definition
	}{
		{
			name: "minimal service",
			def: &service.Definition{
				Name:      "test.minimal",
				Command:   execPath,
				RunAtLoad: true,
			},
		},
		{
			name: "service with arguments",
			def: &service.Definition{
				Name:      "test.withargs",
				Command:   execPath,
				Args:      []string{"arg1", "arg2", "arg3"},
				RunAtLoad: true,
				KeepAlive: true,
			},
		},
		{
			name: "service with environment",
			def: &service.Definition{
				Name:    "test.withenv",
				Command: execPath,
				Environment: map[string]string{
					"FOO": "bar",
					"BAZ": "qux",
				},
				RunAtLoad: true,
			},
		},
		{
			name: "full service configuration",
			def: &service.Definition{
				Name:            "test.full",
				Command:         execPath,
				Args:            []string{"--port", "8080"},
				WorkingDir:      tmpDir,
				Environment:     map[string]string{"ENV": "test"},
				RunAtLoad:       true,
				KeepAlive:       true,
				StandardOutPath: filepath.Join(tmpDir, "out.log"),
				StandardErrPath: filepath.Join(tmpDir, "err.log"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plistData, err := GeneratePlist(tt.def, "0.1.0")
			if err != nil {
				t.Fatalf("GeneratePlist() error = %v", err)
			}

			if !HasMarkerComment(plistData) {
				t.Error("Generated plist missing marker comment")
			}

			parsed, err := ParsePlist(plistData)
			if err != nil {
				t.Fatalf("ParsePlist() error = %v", err)
			}

			if parsed.Label != tt.def.Name {
				t.Errorf("Label = %v, want %v", parsed.Label, tt.def.Name)
			}

			expectedArgs := append([]string{tt.def.Command}, tt.def.Args...)
			if len(parsed.ProgramArguments) != len(expectedArgs) {
				t.Errorf(
					"ProgramArguments length = %v, want %v",
					len(parsed.ProgramArguments),
					len(expectedArgs),
				)
			}

			if parsed.TManMetadata.ManagedBy != ManagedByValue {
				t.Errorf("ManagedBy = %v, want %v", parsed.TManMetadata.ManagedBy, ManagedByValue)
			}

			if parsed.TManMetadata.Version != "0.1.0" {
				t.Errorf("Version = %v, want 0.1.0", parsed.TManMetadata.Version)
			}

			if parsed.TManMetadata.Hash == "" {
				t.Error("Hash is empty")
			}

			isManagedByTMan, err := IsManagedByTMan(plistData)
			if err != nil {
				t.Fatalf("IsManagedByTMan() error = %v", err)
			}
			if !isManagedByTMan {
				t.Error("IsManagedByTMan() = false, want true")
			}
		})
	}
}

// TestIntegration_RoundTrip tests Definition -> Plist -> Definition conversion
func TestIntegration_RoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	execPath := filepath.Join(tmpDir, "test-exec")
	if err := os.WriteFile(execPath, []byte("#!/bin/sh\necho test"), 0o755); err != nil {
		t.Fatalf("Failed to create test executable: %v", err)
	}

	original := &service.Definition{
		Name:    "test.roundtrip",
		Command: execPath,
		Args:    []string{"arg1", "arg2"},
		Environment: map[string]string{
			"KEY1": "value1",
			"KEY2": "value2",
		},
		WorkingDir:      tmpDir,
		RunAtLoad:       true,
		KeepAlive:       true,
		StandardOutPath: filepath.Join(tmpDir, "out.log"),
		StandardErrPath: filepath.Join(tmpDir, "err.log"),
	}

	plistData, err := GeneratePlist(original, "0.1.0")
	if err != nil {
		t.Fatalf("GeneratePlist() error = %v", err)
	}

	parsed, err := ParsePlist(plistData)
	if err != nil {
		t.Fatalf("ParsePlist() error = %v", err)
	}

	reconstructed := &service.Definition{
		Name:            parsed.Label,
		Command:         parsed.ProgramArguments[0],
		Args:            parsed.ProgramArguments[1:],
		WorkingDir:      parsed.WorkingDirectory,
		Environment:     parsed.EnvironmentVariables,
		RunAtLoad:       parsed.RunAtLoad,
		KeepAlive:       parsed.KeepAlive,
		StandardOutPath: parsed.StandardOutPath,
		StandardErrPath: parsed.StandardErrorPath,
	}

	if reconstructed.Name != original.Name {
		t.Errorf("Name = %v, want %v", reconstructed.Name, original.Name)
	}

	if reconstructed.Command != original.Command {
		t.Errorf("Command = %v, want %v", reconstructed.Command, original.Command)
	}

	if len(reconstructed.Args) != len(original.Args) {
		t.Errorf("Args length = %v, want %v", len(reconstructed.Args), len(original.Args))
	}

	if reconstructed.RunAtLoad != original.RunAtLoad {
		t.Errorf("RunAtLoad = %v, want %v", reconstructed.RunAtLoad, original.RunAtLoad)
	}

	if reconstructed.KeepAlive != original.KeepAlive {
		t.Errorf("KeepAlive = %v, want %v", reconstructed.KeepAlive, original.KeepAlive)
	}

	originalHash, err := original.Hash()
	if err != nil {
		t.Fatalf("original.Hash() error = %v", err)
	}

	reconstructedHash, err := reconstructed.Hash()
	if err != nil {
		t.Fatalf("reconstructed.Hash() error = %v", err)
	}

	if originalHash != reconstructedHash {
		t.Errorf(
			"Hash mismatch: original = %v, reconstructed = %v",
			originalHash,
			reconstructedHash,
		)
	}
}

func TestIntegration_FileOperations(t *testing.T) {
	tmpDir := t.TempDir()
	execPath := filepath.Join(tmpDir, "test-exec")
	if err := os.WriteFile(execPath, []byte("#!/bin/sh\necho test"), 0o755); err != nil {
		t.Fatalf("Failed to create test executable: %v", err)
	}

	plistDir := filepath.Join(tmpDir, "plists")
	if err := os.MkdirAll(plistDir, 0o755); err != nil {
		t.Fatalf("Failed to create plist directory: %v", err)
	}

	def := &service.Definition{
		Name:      "test.fileops",
		Command:   execPath,
		Args:      []string{"--test"},
		RunAtLoad: true,
	}

	plistData, err := GeneratePlist(def, "0.1.0")
	if err != nil {
		t.Fatalf("GeneratePlist() error = %v", err)
	}

	plistPath := filepath.Join(plistDir, "test.fileops.plist")
	if err := os.WriteFile(plistPath, plistData, 0o644); err != nil {
		t.Fatalf("Failed to write plist file: %v", err)
	}

	readData, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("Failed to read plist file: %v", err)
	}

	if string(readData) != string(plistData) {
		t.Error("File content doesn't match original plist data")
	}

	parsed, err := ParsePlist(readData)
	if err != nil {
		t.Fatalf("ParsePlist() error = %v", err)
	}

	if parsed.Label != def.Name {
		t.Errorf("Label = %v, want %v", parsed.Label, def.Name)
	}

	isManagedByTMan, err := IsManagedByTMan(readData)
	if err != nil {
		t.Fatalf("IsManagedByTMan() error = %v", err)
	}
	if !isManagedByTMan {
		t.Error("File should be detected as t-man managed")
	}
}

func TestIntegration_ServicemanDetection(t *testing.T) {
	testdataPath := filepath.Join("..", "..", "..", "testdata", "plists", "serviceman")

	files, err := os.ReadDir(testdataPath)
	if err != nil {
		t.Fatalf("failed to read serviceman fixtures: %v", err)
	}

	for _, file := range files {
		if filepath.Ext(file.Name()) != ".plist" {
			continue
		}

		t.Run(file.Name(), func(t *testing.T) {
			filePath := filepath.Join(testdataPath, file.Name())
			data, err := os.ReadFile(filePath)
			if err != nil {
				t.Fatalf("Failed to read file: %v", err)
			}

			if !IsServicemanPlist(data) {
				t.Error("File should be detected as serviceman-generated")
			}

			isManagedByTMan, err := IsManagedByTMan(data)
			if err != nil {
				t.Fatalf("IsManagedByTMan() error = %v", err)
			}
			if isManagedByTMan {
				t.Error("Serviceman plist should NOT be detected as t-man managed")
			}
		})
	}
}

func TestIntegration_TManPlists(t *testing.T) {
	testdataPath := filepath.Join("..", "..", "..", "testdata", "plists", "t-man")

	files, err := os.ReadDir(testdataPath)
	if err != nil {
		t.Fatalf("failed to read t-man fixtures: %v", err)
	}

	for _, file := range files {
		if filepath.Ext(file.Name()) != ".plist" {
			continue
		}

		t.Run(file.Name(), func(t *testing.T) {
			filePath := filepath.Join(testdataPath, file.Name())
			data, err := os.ReadFile(filePath)
			if err != nil {
				t.Fatalf("Failed to read file: %v", err)
			}

			if !HasMarkerComment(data) {
				t.Error("t-man plist should have marker comment")
			}

			isManagedByTMan, err := IsManagedByTMan(data)
			if err != nil {
				t.Fatalf("IsManagedByTMan() error = %v", err)
			}
			if !isManagedByTMan {
				t.Error("File should be detected as t-man managed")
			}

			parsed, err := ParsePlist(data)
			if err != nil {
				t.Fatalf("ParsePlist() error = %v", err)
			}

			if parsed.TManMetadata.ManagedBy != ManagedByValue {
				t.Errorf("ManagedBy = %v, want %v", parsed.TManMetadata.ManagedBy, ManagedByValue)
			}

			if parsed.TManMetadata.Hash == "" {
				t.Error("Hash is empty")
			}

			if parsed.TManMetadata.Version == "" {
				t.Error("Version is empty")
			}

			if parsed.Label == "" {
				t.Error("Label is empty")
			}

			if len(parsed.ProgramArguments) == 0 {
				t.Error("ProgramArguments is empty")
			}
		})
	}
}

// TestIntegration_ManagerReconciliation runs the reconciler against a launchd
// Manager in a temp plist dir: a new service is written and loaded, an
// unchanged re-add calls no launchctl, and a changed one is reloaded.
func TestIntegration_ManagerReconciliation(t *testing.T) {
	mgr := newTestManager(t)
	rec := recordLaunchctl(mgr)
	reconciler := reconcile.NewReconciler(mgr)
	ctx := context.Background()
	plistPath := filepath.Join(mgr.plistDir, "reconcile-service.plist")

	steps := []struct {
		name       string
		args       []string
		wantChange reconcile.ChangeType
		wantCalls  [][]string
	}{
		{
			name:       "new service",
			args:       []string{"one"},
			wantChange: reconcile.ChangeTypeCreate,
			wantCalls:  [][]string{{"launchctl", "load", "-w", plistPath}},
		},
		{
			name:       "unchanged re-add",
			args:       []string{"one"},
			wantChange: reconcile.ChangeTypeNone,
		},
		{
			name:       "changed args",
			args:       []string{"two"},
			wantChange: reconcile.ChangeTypeUpdate,
			wantCalls: [][]string{
				{"launchctl", "unload", plistPath},
				{"launchctl", "load", "-w", plistPath},
			},
		},
	}

	for _, step := range steps {
		rec.calls = nil
		desired := &service.Definition{
			Name:      "reconcile-service",
			Command:   "/usr/bin/true",
			Args:      step.args,
			RunAtLoad: true,
			KeepAlive: true,
		}

		result, err := reconciler.Reconcile(ctx, desired)
		if err != nil {
			t.Fatalf("%s: Reconcile() error = %v", step.name, err)
		}
		if result.Change.Type != step.wantChange {
			t.Errorf("%s: change = %s, want %s", step.name, result.Change.Type, step.wantChange)
		}
		if !reflect.DeepEqual(rec.calls, step.wantCalls) {
			t.Errorf("%s: launchctl calls = %v, want %v", step.name, rec.calls, step.wantCalls)
		}

		got, err := mgr.Get(ctx, desired.Name)
		if err != nil {
			t.Fatalf("%s: Get() error = %v", step.name, err)
		}
		if !reflect.DeepEqual(got.Args, step.args) {
			t.Errorf("%s: plist args = %v, want %v", step.name, got.Args, step.args)
		}
	}
}
