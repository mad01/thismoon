package secretscan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// awsLine holds a secret-shaped value DefaultRules flags as
// aws-access-key-id. It is a made-up fixture, not a real key.
const awsLine = "AWS_ACCESS_KEY_ID=AKIA1234567890ABCDEF"

// writeIgnoreFile writes content as a .suspenders.yaml in a temp dir and
// returns its path.
func writeIgnoreFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ".suspenders.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// hasRule reports whether findings holds one of the rule id.
func hasRule(findings []Finding, id string) bool {
	for _, f := range findings {
		if f.Rule.ID == id {
			return true
		}
	}
	return false
}

// TestIgnoreChecksOnly_dropsSuppressions: each way a .suspenders.yaml can
// drop a finding, the empty pattern and the match-all glob included, hides
// the finding when the file counts in full and stops hiding it under
// IgnoreChecksOnly.
func TestIgnoreChecksOnly_dropsSuppressions(t *testing.T) {
	files := []struct {
		name    string
		content string
	}{
		{"empty pattern", "patterns: [\"\"]\n"},
		{"match-all path", "paths: [\"**\"]\n"},
		{"rule id", "rules: [aws-access-key-id]\n"},
		{"allowlist value", "allowlist:\n  - match: AKIA1234567890ABCDEF\n"},
	}
	for _, f := range files {
		t.Run(f.name, func(t *testing.T) {
			p := writeIgnoreFile(t, f.content)
			for _, checksOnly := range []bool{false, true} {
				sc := New(DefaultRules)
				sc.IgnoreFile = p
				sc.IgnoreChecksOnly = checksOnly
				findings, err := sc.ScanContent("creds.env", []byte(awsLine+"\n"))
				if err != nil {
					t.Fatalf("ScanContent: %v", err)
				}
				if got := hasRule(findings, "aws-access-key-id"); got != checksOnly {
					t.Errorf("IgnoreChecksOnly=%v: finding reported = %v, want %v",
						checksOnly, got, checksOnly)
				}
			}
		})
	}
}

// TestIgnoreChecksOnly_keepsWatchRules: a repo watch rule adds a check, so
// it still runs when the file's suppressions are dropped.
func TestIgnoreChecksOnly_keepsWatchRules(t *testing.T) {
	p := writeIgnoreFile(t, "watch:\n  - id: repo-watch\n    pattern: 'PROJECT_X_TOKEN'\n"+
		"patterns: [\"\"]\n")
	sc := New(DefaultRules)
	sc.IgnoreFile = p
	sc.IgnoreChecksOnly = true

	findings, err := sc.ScanContent("notes.txt", []byte("PROJECT_X_TOKEN here\n"))
	if err != nil {
		t.Fatalf("ScanContent: %v", err)
	}
	if !hasRule(findings, "repo-watch") {
		t.Errorf("findings = %+v, want the repo watch rule to fire", findings)
	}
}

// TestIgnoreChecksOnly_invalidEntryStillFails: a dropped entry that does not
// compile still fails the scan, so a broken file reads the same whatever its
// trust (tools/suspenders/docs/adr/0001).
func TestIgnoreChecksOnly_invalidEntryStillFails(t *testing.T) {
	for _, content := range []string{
		"allowlist:\n  - match: known-safe\n    paths: [\"[unclosed\"]\n",
		"paths:\n  - \"[unclosed\"\n",
	} {
		p := writeIgnoreFile(t, content)
		sc := New(DefaultRules)
		sc.IgnoreFile = p
		sc.IgnoreChecksOnly = true
		_, err := sc.ScanLine("f.go", 1, "nothing to see")
		if err == nil || !strings.Contains(err.Error(), "[unclosed") {
			t.Errorf("content %q: err = %v, want one naming the bad glob", content, err)
		}
	}
}

// TestIgnoreConfig_everyFieldIsSorted: every field of IgnoreConfig either
// suppresses (Suppresses counts it) or adds a check (ChecksOnly keeps it),
// never both and never neither. A new field fails here until it is sorted.
func TestIgnoreConfig_everyFieldIsSorted(t *testing.T) {
	for _, path := range leafFields(reflect.TypeFor[IgnoreConfig](), nil) {
		name := fieldName(reflect.TypeFor[IgnoreConfig](), path)
		t.Run(name, func(t *testing.T) {
			var ic IgnoreConfig
			leaf := reflect.ValueOf(&ic).Elem().FieldByIndex(path)
			if leaf.Kind() != reflect.Slice {
				t.Fatalf("%s is a %s; sort it by hand and extend this test", name, leaf.Kind())
			}
			leaf.Set(reflect.MakeSlice(leaf.Type(), 1, 1))

			kept := reflect.ValueOf(ic.ChecksOnly()).Elem().FieldByIndex(path).Len() > 0
			if suppresses := ic.Suppresses(); suppresses == kept {
				t.Errorf("Suppresses() = %v and ChecksOnly keeps it = %v; want exactly one",
					suppresses, kept)
			}
		})
	}
}

// leafFields returns the index path of every field of t, descending into
// struct fields.
func leafFields(t reflect.Type, prefix []int) [][]int {
	var paths [][]int
	for i := range t.NumField() {
		path := append(append([]int{}, prefix...), i)
		if f := t.Field(i); f.Type.Kind() == reflect.Struct {
			paths = append(paths, leafFields(f.Type, path)...)
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

// fieldName spells the field at path as Outer.Inner.
func fieldName(t reflect.Type, path []int) string {
	var parts []string
	for _, i := range path {
		f := t.Field(i)
		parts = append(parts, f.Name)
		t = f.Type
	}
	return strings.Join(parts, ".")
}
