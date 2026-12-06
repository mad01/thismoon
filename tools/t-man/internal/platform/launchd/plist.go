package launchd

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/mad01/thismoon/tools/t-man/internal/service"
	"howett.net/plist"
)

const (
	// ManagedByValue is the identifier for t-man managed services
	ManagedByValue = "t-man"

	// MarkerComment is the XML comment added to identify t-man managed plists
	MarkerComment = "<!-- Managed by t-man - DO NOT EDIT MANUALLY -->"

	// SandboxExecPath is the macOS seatbelt wrapper binary
	SandboxExecPath = "/usr/bin/sandbox-exec"
)

type TManMetadata struct {
	Hash      string `plist:"Hash"`
	ManagedBy string `plist:"ManagedBy"`
	Version   string `plist:"Version"`
	// The Definition fields with no launchd key, stored here so
	// plistToDefinition can read them back (docs/adr/0045).
	SandboxProfile       string            `plist:"SandboxProfile,omitempty"`
	SandboxProfileSHA256 string            `plist:"SandboxProfileSHA256,omitempty"`
	ExtraLogs            map[string]string `plist:"ExtraLogs,omitempty"`
}

// LaunchdPlist represents a launchd property list with t-man metadata
type LaunchdPlist struct {
	Label                string            `plist:"Label"`
	ProgramArguments     []string          `plist:"ProgramArguments"`
	WorkingDirectory     string            `plist:"WorkingDirectory,omitempty"`
	EnvironmentVariables map[string]string `plist:"EnvironmentVariables,omitempty"`
	RunAtLoad            bool              `plist:"RunAtLoad"`
	KeepAlive            bool              `plist:"KeepAlive"`
	StandardOutPath      string            `plist:"StandardOutPath,omitempty"`
	StandardErrorPath    string            `plist:"StandardErrorPath,omitempty"`
	// StartCalendarInterval and StartInterval are the two launchd triggers
	// for a scheduled job; t-man always writes the calendar form as an array
	// of dicts and reads the single-dict form launchd also accepts.
	StartCalendarInterval CalendarIntervals `plist:"StartCalendarInterval,omitempty"`
	StartInterval         int               `plist:"StartInterval,omitempty"`
	TManMetadata          TManMetadata      `plist:"TManMetadata"`
}

// plistOwnership is the one slice of a plist the ownership check reads.
// Decoding only this keeps the check independent of every other key's
// shape, so an unrelated plist in the directory (a dict-form
// StartCalendarInterval, a KeepAlive dict) can never fail it.
type plistOwnership struct {
	TManMetadata struct {
		ManagedBy string `plist:"ManagedBy"`
	} `plist:"TManMetadata"`
}

func GeneratePlist(def *service.Definition, version string) ([]byte, error) {
	if def == nil {
		return nil, fmt.Errorf("service definition cannot be nil")
	}

	if err := def.Validate(); err != nil {
		return nil, fmt.Errorf("invalid service definition: %w", err)
	}

	// Record the profile digest before hashing when the caller skipped it,
	// so the plist stores it (docs/adr/0045).
	if def.SandboxProfile != "" && def.SandboxProfileSHA256 == "" {
		if err := def.PopulateSandboxDigest(); err != nil {
			return nil, fmt.Errorf("failed to digest sandbox profile: %w", err)
		}
	}

	hash, err := def.Hash()
	if err != nil {
		return nil, fmt.Errorf("failed to calculate definition hash: %w", err)
	}

	// Build program arguments (command + args), wrapped in sandbox-exec when
	// a seatbelt profile is set. t-man supplies -D HOME= so profiles can use
	// (param "HOME") without every caller remembering it. sandbox-exec
	// exec()s the target in place (same PID), so KeepAlive semantics are
	// unchanged.
	var programArgs []string
	if def.SandboxProfile != "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("failed to resolve home directory for sandbox params: %w", err)
		}
		programArgs = []string{SandboxExecPath, "-D", "HOME=" + homeDir, "-f", def.SandboxProfile}
	}
	programArgs = append(programArgs, def.Command)
	programArgs = append(programArgs, def.Args...)

	plistData := &LaunchdPlist{
		Label:                 def.Name,
		ProgramArguments:      programArgs,
		WorkingDirectory:      def.WorkingDir,
		EnvironmentVariables:  def.Environment,
		RunAtLoad:             def.RunAtLoad,
		KeepAlive:             def.KeepAlive,
		StandardOutPath:       def.StandardOutPath,
		StandardErrorPath:     def.StandardErrPath,
		StartCalendarInterval: calendarToPlist(def.Calendar),
		StartInterval:         def.IntervalSeconds,
		TManMetadata: TManMetadata{
			Hash:                 hash,
			ManagedBy:            ManagedByValue,
			Version:              version,
			SandboxProfile:       def.SandboxProfile,
			SandboxProfileSHA256: def.SandboxProfileSHA256,
			ExtraLogs:            def.ExtraLogs,
		},
	}

	var buf bytes.Buffer
	encoder := plist.NewEncoderForFormat(&buf, plist.XMLFormat)
	if err := encoder.Encode(plistData); err != nil {
		return nil, fmt.Errorf("failed to encode plist: %w", err)
	}

	xmlContent := buf.String()
	xmlWithMarker := addMarkerComment(xmlContent)

	return []byte(xmlWithMarker), nil
}

// addMarkerComment inserts the marker comment after the XML declaration
func addMarkerComment(xmlContent string) string {
	lines := strings.Split(xmlContent, "\n")
	if len(lines) == 0 {
		return xmlContent
	}

	var result []string
	for i, line := range lines {
		result = append(result, line)
		if i == 0 && strings.HasPrefix(strings.TrimSpace(line), "<?xml") {
			result = append(result, MarkerComment)
		}
	}

	return strings.Join(result, "\n")
}

// ParsePlist parses a launchd plist and extracts t-man metadata
func ParsePlist(data []byte) (*LaunchdPlist, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("plist data cannot be empty")
	}

	var plistData LaunchdPlist
	decoder := plist.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&plistData); err != nil {
		return nil, fmt.Errorf("failed to decode plist: %w", err)
	}

	return &plistData, nil
}

// IsManagedByTMan checks if a plist is managed by t-man. It decodes only
// the ownership metadata, so it answers for any well-formed plist.
func IsManagedByTMan(data []byte) (bool, error) {
	if len(data) == 0 {
		return false, fmt.Errorf("plist data cannot be empty")
	}

	var owner plistOwnership
	decoder := plist.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&owner); err != nil {
		return false, fmt.Errorf("failed to decode plist: %w", err)
	}

	return owner.TManMetadata.ManagedBy == ManagedByValue, nil
}

func HasMarkerComment(data []byte) bool {
	return bytes.Contains(data, []byte(MarkerComment))
}

func IsServicemanPlist(data []byte) bool {
	return bytes.Contains(data, []byte("Generated for serviceman"))
}
