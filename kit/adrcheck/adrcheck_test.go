package adrcheck

import (
	"os"
	"slices"
	"testing"
	"testing/fstest"
)

// repoRoot is the repository this package sits in, as upgradenotes reaches
// docs/UPGRADING.md: two levels up from the package directory.
const repoRoot = "../.."

// TestRepoPointers is the gate: a pull request that adds a pointer with no
// record, or a record nothing points at, fails here with the full list.
func TestRepoPointers(t *testing.T) {
	problems, err := Check(os.DirFS(repoRoot))
	if err != nil {
		t.Fatalf("checking %s: %v", repoRoot, err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

const (
	acceptedRecord   = "# ADR-0001: a rule\n\n**Date:** 2026-12-06\n**Status:** Accepted\n"
	amendedRecord    = "# ADR-0001: a rule\n\n**Status:** Accepted, amended 2026-12-07\n"
	supersededRecord = "# ADR-0001: a rule\n\n**Status:** Superseded by ADR-0002\n"
	retiredRecord    = "# ADR-0001: a rule\n\n**Status:** Retired 2026-12-01\n"
	oldRecord        = "# 1. A rule\n\nWe decided this before records had a status.\n"
	pointerComment   = "package a\n\n// The rule holds here (docs/adr/0001).\n"
)

func TestCheck(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name: "clean",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": acceptedRecord,
				"internal/a/a.go":         pointerComment,
			},
		},
		{
			name:  "no records and no pointers",
			files: map[string]string{"internal/a/a.go": "package a\n"},
		},
		{
			name:  "bare number names no record",
			files: map[string]string{"internal/a/a.go": pointerComment},
			want:  []string{"internal/a/a.go:3: docs/adr/0001 names no record"},
		},
		{
			name: "slug names no record file",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": acceptedRecord,
				"README.md":               "See [the rule](docs/adr/0001-old-name.md).\n",
				"CLAUDE.md":               "- A rule (docs/adr/0001)\n",
			},
			want: []string{
				"README.md:1: docs/adr/0001-old-name.md names no record; " +
					"the record with that number is docs/adr/0001-a-rule.md",
			},
		},
		{
			name: "accepted record with no pointer",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": acceptedRecord,
				"internal/a/a.go":         "package a\n",
			},
			want: []string{
				"docs/adr/0001-a-rule.md: accepted record has no pointer from outside docs/adr/",
			},
		},
		{
			name:  "amended record still needs a pointer",
			files: map[string]string{"docs/adr/0001-a-rule.md": amendedRecord},
			want: []string{
				"docs/adr/0001-a-rule.md: accepted record has no pointer from outside docs/adr/",
			},
		},
		{
			name:  "old record with no status line needs a pointer",
			files: map[string]string{"docs/adr/0001-a-rule.md": oldRecord},
			want: []string{
				"docs/adr/0001-a-rule.md: record with no status line has no pointer from outside docs/adr/",
			},
		},
		{
			name: "retired and superseded records need no pointer",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": retiredRecord,
				"docs/adr/0002-b-rule.md": supersededRecord,
			},
		},
		{
			name: "a pointer inside the record's own folder does not count",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": acceptedRecord,
				"docs/adr/0002-b-rule.md": supersededRecord + "\nReplaced by docs/adr/0001.\n",
				"docs/adr/README.md":      "Start at docs/adr/0001.\n",
			},
			want: []string{
				"docs/adr/0001-a-rule.md: accepted record has no pointer from outside docs/adr/",
			},
		},
		{
			name: "two record folders keep their own numbers",
			files: map[string]string{
				"docs/adr/0001-root-rule.md": acceptedRecord,
				"docs/adr/0002-root-rule.md": acceptedRecord,
				"tools/scan/docs/adr/0001-tool-rule.md": acceptedRecord +
					"\nBuilds on ../../../../docs/adr/0002-root-rule.md.\n",
				"tools/scan/docs/adr/0002-tool-rule.md": acceptedRecord,
				"tools/scan/docs/adr/0003-tool-only.md": supersededRecord,
				"CLAUDE.md":                             "- Root rule (docs/adr/0001)\n- Tool rule (docs/adr/0003)\n",
				"README.md":                             "Kept apart (tools/scan/docs/adr/0002).\n",
				"tools/scan/internal/x/x.go":            "// A tool rule (tools/scan/docs/adr/0001).\n",
			},
			want: []string{"CLAUDE.md:2: docs/adr/0003 names no record"},
		},
		{
			name: "a bare number in a component folder names the root record",
			files: map[string]string{
				"docs/adr/0001-root-rule.md":            acceptedRecord,
				"tools/scan/docs/adr/0001-tool-rule.md": acceptedRecord,
				"tools/scan/docs/adr/0002-tool-rule.md": supersededRecord,
				"tools/scan/CLAUDE.md":                  "- Root rule (docs/adr/0001)\n- Tool rule (docs/adr/0002)\n",
			},
			want: []string{
				"tools/scan/CLAUDE.md:2: docs/adr/0002 names no record",
				"tools/scan/docs/adr/0001-tool-rule.md: accepted record has no pointer " +
					"from outside tools/scan/docs/adr/",
			},
		},
		{
			name: "relative links from nested files",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": acceptedRecord,
				"docs/adr/0002-b-rule.md": acceptedRecord,
				"docs/adr/0003-c-rule.md": acceptedRecord,
				"docs/GUIDE.md":           "See [adr/0001-a-rule.md](adr/0001-a-rule.md).\n",
				"docs/guides/deep.md":     "See [the rule](../adr/0002-b-rule.md).\n",
				"services/web/NOTES.md":   "See [the rule](../../docs/adr/0003-c-rule.md).\n",
			},
		},
		{
			name: "a link resolves from its file, then from the root, never from a parent",
			files: map[string]string{
				"docs/adr/0001-root-rule.md":            acceptedRecord,
				"tools/scan/docs/adr/0001-tool-rule.md": acceptedRecord,
				"tools/scan/README.md": "See [the tool rule](docs/adr/0001-tool-rule.md) " +
					"and [the root rule](docs/adr/0001-root-rule.md).\n",
				"tools/scan/docs/guide.md": "See [the root rule](../../docs/adr/0001-root-rule.md) " +
					"and [the old name](adr/0001-old-name.md).\n",
			},
			want: []string{
				"tools/scan/docs/guide.md:1: ../../docs/adr/0001-root-rule.md names no record",
				"tools/scan/docs/guide.md:1: adr/0001-old-name.md names no record; " +
					"the record with that number is tools/scan/docs/adr/0001-tool-rule.md",
			},
		},
		{
			name: "two records share a number in one folder",
			files: map[string]string{
				"docs/adr/0001-a-rule.md":  acceptedRecord,
				"docs/adr/0001-another.md": acceptedRecord,
				"CLAUDE.md":                "- A rule (docs/adr/0001)\n",
			},
			want: []string{
				"docs/adr/0001-another.md: record number 0001 is also used by docs/adr/0001-a-rule.md",
			},
		},
		{
			name: "a pointer from CLAUDE.md, a Makefile or YAML counts",
			files: map[string]string{
				"docs/adr/0001-a-rule.md":  acceptedRecord,
				"docs/adr/0002-b-rule.md":  acceptedRecord,
				"docs/adr/0003-c-rule.md":  acceptedRecord,
				"CLAUDE.md":                "- A rule (docs/adr/0001)\n",
				"Makefile":                 "# Keep this target (docs/adr/0002).\n",
				".github/workflows/ci.yml": "# Pinned on purpose (docs/adr/0003).\n",
			},
		},
		{
			name: "a pointer from JavaScript, TypeScript, Python or Swift counts",
			files: map[string]string{
				"docs/adr/0001-a-rule.md":       acceptedRecord,
				"docs/adr/0002-b-rule.md":       acceptedRecord,
				"docs/adr/0003-c-rule.md":       acceptedRecord,
				"docs/adr/0004-d-rule.md":       acceptedRecord,
				"internal/server/app.js":        "// Rendered here (docs/adr/0001).\n",
				"web/src/main.ts":               "// Typed here (docs/adr/0002).\n",
				"scripts/sync.py":               "# Kept in Python (docs/adr/0003).\n",
				"apps/ios/Sources/App.swift":    "// One build (docs/adr/0004).\n",
				"internal/server/legacy.min.js": "// See docs/adr/0009.\n",
			},
			want: []string{"internal/server/legacy.min.js:1: docs/adr/0009 names no record"},
		},
		{
			name: "ADR-NNNN text is no pointer",
			files: map[string]string{
				"docs/adr/0001-a-rule.md": acceptedRecord,
				"internal/a/a.go":         "// Kept short (ADR-0001, ADR 0001).\n",
			},
			want: []string{
				"docs/adr/0001-a-rule.md: accepted record has no pointer from outside docs/adr/",
			},
		},
		{
			name: "fixture, generated and non-text files are no pointer source",
			files: map[string]string{
				".git/COMMIT_EDITMSG.md":                         "docs/adr/0009\n",
				"tools/x/CHANGELOG.md":                           "* a rule (docs/adr/0009)\n",
				"services/x/internal/y/testdata/a.sh":            "# docs/adr/0009\n",
				"skills/x/evals/cases/a/source.md":               "See docs/adr/0009-pick.md.\n",
				"skills/present/gallery/talk.json":               `{"url": "docs/adr/0009-pick.md"}`,
				"services/csl/internal/cli/search_docs_test.go":  `"acme/b/docs/adr/0009-pick.md"`,
				"services/csl/internal/lexical/lexicaltest/x.go": `"docs/adr/0009-pick.md"`,
				"services/csl/docs/cli.md":                       "acme/platform/docs/adr/0009-pick.md\n",
				"services/csl/internal/semantic/docs_test.go":    `"acme/platform/docs/adr/0009-pick.md"`,
				"kit/adrcheck/x_test.go":                         "// docs/adr/0009\n",
				"kit/adrcheck/sub/x_test.go":                     "// docs/adr/0009\n",
				"services/csl/README.md":                         "See docs/adr/0009.\n",
				"services/csl/internal/mcpserver/server_test.go": "// Capped at three lines (docs/adr/0009).\n",
			},
			want: []string{
				"kit/adrcheck/sub/x_test.go:1: docs/adr/0009 names no record",
				"services/csl/README.md:1: docs/adr/0009 names no record",
				"services/csl/internal/mcpserver/server_test.go:1: docs/adr/0009 names no record",
			},
		},
		{
			name: "a record under a fixture folder is no record",
			files: map[string]string{
				"services/x/testdata/repo/docs/adr/0001-pick.md": acceptedRecord,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems, err := Check(mapFS(tt.files))
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			got := make([]string, 0, len(problems))
			for _, p := range problems {
				got = append(got, p.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("problems:\n got  %q\n want %q", got, tt.want)
			}
		})
	}
}

func TestFindPointers(t *testing.T) {
	tests := []struct {
		line string
		want []string
	}{
		{line: "see docs/adr/0032.", want: []string{"docs/adr/0032"}},
		{line: "(docs/adr/0032-some-slug.md)", want: []string{"docs/adr/0032-some-slug.md"}},
		{line: "tools/suspenders/docs/adr/0001", want: []string{"tools/suspenders/docs/adr/0001"}},
		{
			line: "[adr/0006-x.md](../../docs/adr/0006-x.md)",
			want: []string{"adr/0006-x.md", "../../docs/adr/0006-x.md"},
		},
		{line: "docs/adr/0001 and docs/adr/0002", want: []string{"docs/adr/0001", "docs/adr/0002"}},
		{line: "ADR-0009, ADR 0009, adr-0009"},
		{line: "readr/0001, docs/adr/00012, docs/adr/0001x, docs/adr/"},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			var got []string
			for _, p := range findPointers("a.md", []byte(tt.line)) {
				got = append(got, p.text())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("pointers in %q:\n got  %q\n want %q", tt.line, got, tt.want)
			}
		})
	}
}

// mapFS turns file contents keyed by path into an in-memory repository.
func mapFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

func TestCheckSkipsNestedCheckout(t *testing.T) {
	fsys := fstest.MapFS{
		"docs/adr/0001-a.md": {Data: []byte("# ADR-0001: a\n\n**Status:** Accepted\n")},
		"main.go":            {Data: []byte("// rule (docs/adr/0001)\n")},
		// A linked worktree inside the repo: a second copy with a stale pointer.
		".claude/worktrees/x/.git":               {Data: []byte("gitdir: elsewhere\n")},
		".claude/worktrees/x/docs/adr/0001-a.md": {Data: []byte("# ADR-0001: a\n\n**Status:** Accepted\n")},
		".claude/worktrees/x/main.go":            {Data: []byte("// rule (docs/adr/0009)\n")},
	}
	problems, err := Check(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Errorf("Check() = %v, want no problems", problems)
	}
}
