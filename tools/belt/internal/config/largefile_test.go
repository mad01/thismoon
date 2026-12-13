package config

import (
	"strings"
	"testing"
)

// TestLargeFileThreshold pins large_file_lines: unset and 0 mean the
// default, a positive value replaces it, and a negative one is a config
// error rather than a threshold that refuses or advises on every read.
func TestLargeFileThreshold(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name, yaml string
		want       int
		wantErr    string
	}{
		{"unset", "guards: {}\n", DefaultLargeFileLines, ""},
		{"zero", "large_file_lines: 0\n", DefaultLargeFileLines, ""},
		{"set", "large_file_lines: 120\n", 120, ""},
		{"negative", "large_file_lines: -5\n", DefaultLargeFileLines, "large_file_lines is -5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadFrom(Paths{BeltYAML: writeFile(t, dir, tt.name+".yaml", tt.yaml)})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("LoadFrom: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("LoadFrom error = %v, want one containing %q", err, tt.wantErr)
			}
			if got := cfg.LargeFileThreshold(); got != tt.want {
				t.Errorf("LargeFileThreshold() = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestRangedReadValues pins the two large-read keys: unset and 0 mean the
// defaults, a valid value replaces them, a value the guard cannot use is a
// config error, and another guard setting either key is one too.
func TestRangedReadValues(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name, yaml string
		share      float64
		small      int
		wantErr    string
	}{
		{"unset", "guards: {}\n", DefaultRangedReadShare, DefaultSmallRangeLines, ""},
		{
			"zero",
			"guards:\n  large-read:\n    ranged_read_share: 0\n    small_range_lines: 0\n",
			DefaultRangedReadShare, DefaultSmallRangeLines, "",
		},
		{
			"set",
			"guards:\n  large-read:\n    ranged_read_share: 0.75\n    small_range_lines: 40\n",
			0.75, 40, "",
		},
		{
			"share of 1",
			"guards:\n  large-read:\n    ranged_read_share: 1\n",
			1,
			DefaultSmallRangeLines,
			"",
		},
		{
			"share above 1",
			"guards:\n  large-read:\n    ranged_read_share: 1.5\n",
			DefaultRangedReadShare, DefaultSmallRangeLines,
			"guards.large-read.ranged_read_share is 1.5",
		},
		{
			"negative share",
			"guards:\n  large-read:\n    ranged_read_share: -0.5\n",
			DefaultRangedReadShare, DefaultSmallRangeLines,
			"guards.large-read.ranged_read_share is -0.5",
		},
		{
			"negative region",
			"guards:\n  large-read:\n    small_range_lines: -1\n",
			DefaultRangedReadShare, DefaultSmallRangeLines,
			"guards.large-read.small_range_lines is -1",
		},
		{
			"on another guard",
			"guards:\n  git-discard:\n    small_range_lines: 40\n",
			DefaultRangedReadShare, DefaultSmallRangeLines,
			"guards.git-discard: small_range_lines has no effect",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadFrom(Paths{BeltYAML: writeFile(t, dir, tt.name+".yaml", tt.yaml)})
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("LoadFrom: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("LoadFrom error = %v, want one containing %q", err, tt.wantErr)
			}
			lr := cfg.Guards["large-read"]
			if got := lr.RangedShare(); got != tt.share {
				t.Errorf("RangedShare() = %g, want %g", got, tt.share)
			}
			if got := lr.SmallRange(); got != tt.small {
				t.Errorf("SmallRange() = %d, want %d", got, tt.small)
			}
		})
	}
}
