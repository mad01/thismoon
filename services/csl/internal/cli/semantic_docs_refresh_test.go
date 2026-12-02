package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// refreshTestBuild builds the docs index for the docs fixture's acme/a with
// a keyword-ranking Ollama stand-in, and returns acme/a's checkout. HOME and
// the XDG dirs sit in a temp folder.
func refreshTestBuild(t *testing.T) string {
	t.Helper()
	srv := pintest.New(t)
	srv.SetVectors(pintest.Keywords("docsmarker", "rollback"))
	fx := pinTestConfigFor(t, srv, "", "acme/a")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(os.Getenv("HOME"), ".cache"))
	if out, err := runDocsBuild(t); err != nil {
		t.Fatalf("csl index --docs = %v\n%s", err, out)
	}
	return fx.Repos[0].Path
}

// editIntro rewrites acme/a's docs/guide/intro.md about rollbacks.
func editIntro(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "docs", "guide", "intro.md")
	if err := os.WriteFile(path, []byte("# Intro\n\nRollback plan, rollback steps.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runDocsQuery runs csl semantic docs and returns its stdout.
func runDocsQuery(t *testing.T, query string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	if err := runSemanticDocs(indexTestCmd(&out, &errOut), []string{query}); err != nil {
		t.Fatalf("csl semantic docs = %v\n%s", err, errOut.String())
	}
	return out.String()
}

// TestSemanticDocsEmbedsChangedNote: csl semantic docs embeds a note edited
// since the build before it answers, so the new text ranks first, with no
// note.
func TestSemanticDocsEmbedsChangedNote(t *testing.T) {
	editIntro(t, refreshTestBuild(t))
	out := runDocsQuery(t, "rollback")
	if !strings.HasPrefix(out, "acme/a/docs/guide/intro.md ") || strings.Contains(out, "note:") {
		t.Errorf("csl semantic docs printed:\n%s\nwant acme/a/docs/guide/intro.md first and no note", out)
	}
}

// TestSemanticDocsNotesChangedUnderLock: with the sync lock held, csl
// semantic docs answers from the note it embedded without saving it, and
// prints the note with the count and the command, since the index still
// lacks it.
func TestSemanticDocsNotesChangedUnderLock(t *testing.T) {
	editIntro(t, refreshTestBuild(t))
	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := syncer.Lock(indexDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)

	out := runDocsQuery(t, "rollback")
	const note = "note: 1 file(s) changed since the build: run csl index --docs\n\n"
	if !strings.HasPrefix(out, note+"acme/a/docs/guide/intro.md ") {
		t.Errorf("csl semantic docs printed:\n%s\nwant the changed-files note, then the edited note first", out)
	}
}

// TestDocsStatusChangedColumn: csl index --docs --status counts the files
// changed since the build per source, in the table, the JSON and the line
// csl index --status prints.
func TestDocsStatusChangedColumn(t *testing.T) {
	editIntro(t, refreshTestBuild(t))
	t.Cleanup(func() { indexJSONFlag = false })

	var out, errOut bytes.Buffer
	if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
		t.Fatalf("printDocsStatus: %v", err)
	}
	var header, row []string
	for line := range strings.SplitSeq(out.String(), "\n") {
		switch {
		case strings.HasPrefix(line, "SOURCE "):
			header = strings.Fields(line)
		case strings.HasPrefix(line, "acme/a "):
			row = strings.Fields(line)
		}
	}
	if len(header) < 5 || header[4] != "CHANGED" || len(row) < 5 || row[4] != "1" {
		t.Errorf("status table:\n%s\nwant a CHANGED column with 1 for acme/a", out.String())
	}

	indexJSONFlag = true
	out.Reset()
	if err := printDocsStatus(indexTestCmd(&out, &errOut)); err != nil {
		t.Fatalf("printDocsStatus --json: %v", err)
	}
	var got docsStatusJSON
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	if len(got.Sources) != 1 || got.Sources[0].Changed != 1 {
		t.Errorf("status JSON sources = %+v, want acme/a with changed 1", got.Sources)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if line := docsStatusLine(cfg); !strings.Contains(line, "; 1 file(s) changed since the build") {
		t.Errorf("csl index --status line = %q, want the changed count", line)
	}
}
