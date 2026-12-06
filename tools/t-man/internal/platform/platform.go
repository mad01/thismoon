package platform

import (
	"fmt"
	"runtime"
)

type Type string

const (
	Darwin  Type = "darwin"
	Linux   Type = "linux"
	Windows Type = "windows"
	Unknown Type = "unknown"
)

type Platform struct {
	Type    Type
	OS      string
	Arch    string
	Version string
}

func Detect() *Platform {
	p := &Platform{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	switch runtime.GOOS {
	case "darwin":
		p.Type = Darwin
	case "linux":
		p.Type = Linux
	case "windows":
		p.Type = Windows
	default:
		p.Type = Unknown
	}

	return p
}

// IsDarwin returns true if the current platform is macOS
func IsDarwin() bool {
	return runtime.GOOS == "darwin"
}

func IsLinux() bool {
	return runtime.GOOS == "linux"
}

func IsWindows() bool {
	return runtime.GOOS == "windows"
}

func IsSupported() bool {
	return IsDarwin()
}

func (p *Platform) String() string {
	return fmt.Sprintf("%s/%s", p.OS, p.Arch)
}

func (p *Platform) IsSupported() bool {
	return p.Type == Darwin
}
