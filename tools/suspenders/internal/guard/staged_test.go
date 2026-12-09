package guard

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/tools/suspenders/internal/config"
)

// acmecorpConfig is a guard config with "acmecorp" as the only blocked word.
func acmecorpConfig(t *testing.T) config.GuardConfig {
	t.Helper()
	return config.GuardConfig{
		Enabled:       true,
		WorkspaceDirs: []string{t.TempDir()},
		BlockedWords:  []string{"acmecorp"},
	}
}

// writeAttrs writes the repo's .gitattributes, which git reads from the
// working tree whether or not it is committed.
func writeAttrs(t *testing.T, repoPath, attrs string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repoPath, ".gitattributes"), []byte(attrs), 0o644); err != nil {
		t.Fatal(err)
	}
}

// replaceWithFile swaps the symlink at path for a regular file holding
// content, in one rename.
func replaceWithFile(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// TestCheck_textGitDiffsAsBinary: an attribute or a diff driver that makes
// git show a text file as "Binary files ... differ" used to hide its added
// lines from the guard.
func TestCheck_textGitDiffsAsBinary(t *testing.T) {
	tests := []struct {
		name   string
		attrs  string
		config [][2]string
	}{
		{name: "-diff attribute", attrs: "*.txt -diff\n"},
		{name: "binary macro", attrs: "*.txt binary\n"},
		{
			name:   "diff driver marked binary",
			attrs:  "*.txt diff=opaque\n",
			config: [][2]string{{"diff.opaque.binary", "true"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoPath := committedRepo(t)
			for _, kv := range tt.config {
				runGit(t, repoPath, "config", kv[0], kv[1])
			}
			writeAttrs(t, repoPath, tt.attrs)
			addFile(t, repoPath, "notes.txt", []byte("hello\nconnect to acmecorp\n"))

			findings := checkAcmecorp(t, repoPath)
			if len(findings) != 1 || findings[0].Match != "acmecorp" {
				t.Errorf("findings = %v, want acmecorp", findings)
			}
		})
	}
}

// TestCheck_textGitDiffsAsBinaryAddedLinesOnly: a modified file git shows as
// binary is checked by the lines the change adds, like a text diff. A name
// already in the file passes; a name the change adds blocks.
func TestCheck_textGitDiffsAsBinaryAddedLinesOnly(t *testing.T) {
	repoPath := committedRepo(t)
	writeAttrs(t, repoPath, "*.txt -diff\n")
	addFile(t, repoPath, "notes.txt", []byte("acmecorp was here\n"))
	runGit(t, repoPath, "commit", "-q", "-m", "notes")

	addFile(t, repoPath, "notes.txt", []byte("acmecorp was here\nclean line\n"))
	if findings := checkAcmecorp(t, repoPath); len(findings) != 0 {
		t.Errorf("findings = %v, want none for a name the change did not add", findings)
	}

	addFile(t, repoPath, "notes.txt", []byte("acmecorp was here\nclean line\nand acmecorp\n"))
	findings := checkAcmecorp(t, repoPath)
	if len(findings) != 1 || findings[0].Match != "acmecorp" {
		t.Errorf("findings = %v, want acmecorp", findings)
	}
}

// TestCheck_fileNamedLikeBlobID: a file named like a blob id does not turn
// the blob diff's ids into paths.
func TestCheck_fileNamedLikeBlobID(t *testing.T) {
	repoPath := committedRepo(t)
	writeAttrs(t, repoPath, "*.txt -diff\n")
	addFile(t, repoPath, "notes.txt", []byte("first\n"))
	runGit(t, repoPath, "commit", "-q", "-m", "notes")
	addFile(t, repoPath, "notes.txt", []byte("first\nacmecorp\n"))
	out, err := exec.Command("git", "-C", repoPath, "rev-parse", ":notes.txt").Output()
	if err != nil {
		t.Fatalf("git rev-parse: %v", err)
	}
	name := filepath.Join(repoPath, strings.TrimSpace(string(out)))
	if err := os.WriteFile(name, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	findings := checkAcmecorp(t, repoPath)
	if len(findings) != 1 || findings[0].Match != "acmecorp" {
		t.Errorf("findings = %v, want acmecorp", findings)
	}
}

// TestCheck_binaryToTextChecksEveryLine: when the earlier blob is binary by
// content there is no text to diff against, so every line of the new text
// is checked.
func TestCheck_binaryToTextChecksEveryLine(t *testing.T) {
	repoPath := committedRepo(t)
	writeAttrs(t, repoPath, "*.dat -diff\n")
	addFile(t, repoPath, "data.dat", []byte("x\x00y\n"))
	runGit(t, repoPath, "commit", "-q", "-m", "data")

	addFile(t, repoPath, "data.dat", []byte("now text\nacmecorp\n"))
	findings := checkAcmecorp(t, repoPath)
	if len(findings) != 1 || findings[0].Match != "acmecorp" {
		t.Errorf("findings = %v, want acmecorp", findings)
	}
}

// TestCheck_binaryByContentStaysUnchecked: a NUL byte in the first
// sniffBytes makes a file binary, as git judges it with no attribute, so its
// content is not checked, with or without an attribute.
func TestCheck_binaryByContentStaysUnchecked(t *testing.T) {
	for _, attrs := range []string{"", "*.bin -diff\n"} {
		repoPath := committedRepo(t)
		writeAttrs(t, repoPath, attrs)
		addFile(t, repoPath, "blob.bin", []byte("acmecorp\x00\x01"))

		if findings := checkAcmecorp(t, repoPath); len(findings) != 0 {
			t.Errorf("attrs %q: findings = %v, want none in a binary file", attrs, findings)
		}
	}
}

// TestCheck_largeTextGitDiffsAsBinarySurfacedAsSkip: text git shows as
// binary and that is over maxFileBytes is skipped and surfaced, not read. A
// large binary file is not reported, and the blob after both is still read
// in its place in the stream.
func TestCheck_largeTextGitDiffsAsBinarySurfacedAsSkip(t *testing.T) {
	repoPath := committedRepo(t)
	writeAttrs(t, repoPath, "* -diff\n")
	addFile(t, repoPath, "big.bin", []byte("acmecorp\x00"+strings.Repeat("a", maxFileBytes)))
	addFile(t, repoPath, "deps.lock", []byte(strings.Repeat("a\n", maxFileBytes/2+1)+"acmecorp\n"))
	addFile(t, repoPath, "small.txt", []byte("acmecorp\n"))

	var skips []string
	g := New(acmecorpConfig(t))
	g.OnSkip = func(s SkippedFile) { skips = append(skips, filepath.Base(s.Path)) }
	findings, err := g.Check(repoPath)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(findings) != 1 || findings[0].Match != "acmecorp" || findings[0].File != "" {
		t.Errorf("findings = %v, want acmecorp from small.txt only", findings)
	}
	if !slices.Equal(skips, []string{"deps.lock"}) {
		t.Errorf("skips = %q, want [deps.lock]", skips)
	}
}

// TestCheck_typechange: a symlink replaced by a file is checked like an
// added file; the diff filter used to leave typechanges out.
func TestCheck_typechange(t *testing.T) {
	repoPath := committedRepo(t)
	if err := os.Symlink("init.txt", filepath.Join(repoPath, "link")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoPath, "add", "link")
	runGit(t, repoPath, "commit", "-q", "-m", "link")
	replaceWithFile(t, filepath.Join(repoPath, "link"), "connect to acmecorp\n")
	runGit(t, repoPath, "add", "link")

	findings := checkAcmecorp(t, repoPath)
	if len(findings) != 1 || findings[0].Match != "acmecorp" {
		t.Errorf("findings = %v, want acmecorp", findings)
	}
}

// TestStagedFiles_typechange: a typechanged path is a staged file, so a hook
// whose file pattern matches it runs.
func TestStagedFiles_typechange(t *testing.T) {
	repoPath := committedRepo(t)
	if err := os.Symlink("init.txt", filepath.Join(repoPath, "link.go")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repoPath, "add", "link.go")
	runGit(t, repoPath, "commit", "-q", "-m", "link")
	replaceWithFile(t, filepath.Join(repoPath, "link.go"), "package main\n")
	runGit(t, repoPath, "add", "link.go")

	files, err := StagedFiles(repoPath)
	if err != nil {
		t.Fatalf("StagedFiles: %v", err)
	}
	if !slices.Equal(files, []string{"link.go"}) {
		t.Errorf("StagedFiles = %q, want [link.go]", files)
	}
}

// TestCheck_pathHoldsBlockedName: the path of a file the commit adds or
// renames is checked like an added line, through the same file patterns,
// safe references and allow phrases. A modified or type-changed file keeps a
// path HEAD already has.
func TestCheck_pathHoldsBlockedName(t *testing.T) {
	commitFile := func(t *testing.T, repoPath, rel string) {
		addFile(t, repoPath, rel, []byte("clean\n"))
		runGit(t, repoPath, "commit", "-q", "-m", "add "+rel)
	}
	tests := []struct {
		name  string
		edit  func(*config.GuardConfig)
		stage func(t *testing.T, repoPath string)
		want  []Finding
	}{
		{
			name: "added file",
			stage: func(t *testing.T, repoPath string) {
				addFile(t, repoPath, "docs/acmecorp-notes.md", []byte("clean\n"))
			},
			want: []Finding{{Match: "acmecorp", File: "docs/acmecorp-notes.md"}},
		},
		{
			name: "renamed file",
			stage: func(t *testing.T, repoPath string) {
				commitFile(t, repoPath, "notes.md")
				runGit(t, repoPath, "mv", "notes.md", "AcmeCorp.md")
			},
			want: []Finding{{Match: "acmecorp", File: "AcmeCorp.md"}},
		},
		{
			name: "modified file keeps its path",
			stage: func(t *testing.T, repoPath string) {
				commitFile(t, repoPath, "acmecorp.md")
				addFile(t, repoPath, "acmecorp.md", []byte("changed\n"))
			},
		},
		{
			name: "typechanged file keeps its path",
			stage: func(t *testing.T, repoPath string) {
				link := filepath.Join(repoPath, "acmecorp-link")
				if err := os.Symlink("init.txt", link); err != nil {
					t.Fatal(err)
				}
				runGit(t, repoPath, "add", "acmecorp-link")
				runGit(t, repoPath, "commit", "-q", "-m", "link")
				replaceWithFile(t, link, "clean\n")
				runGit(t, repoPath, "add", "acmecorp-link")
			},
		},
		{
			name: "outside the file patterns",
			edit: func(c *config.GuardConfig) { c.FilePatterns = []string{"*.go"} },
			stage: func(t *testing.T, repoPath string) {
				addFile(t, repoPath, "acmecorp.md", []byte("clean\n"))
			},
		},
		{
			name: "safe reference",
			edit: func(c *config.GuardConfig) { c.Allowlist = []string{"acmecorp"} },
			stage: func(t *testing.T, repoPath string) {
				addFile(t, repoPath, "acmecorp.md", []byte("clean\n"))
			},
		},
		{
			name: "allow phrase",
			edit: func(c *config.GuardConfig) { c.AllowPhrases = []string{"acmecorp-ok"} },
			stage: func(t *testing.T, repoPath string) {
				addFile(t, repoPath, "acmecorp-ok.md", []byte("clean\n"))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoPath := committedRepo(t)
			tt.stage(t, repoPath)
			cfg := acmecorpConfig(t)
			if tt.edit != nil {
				tt.edit(&cfg)
			}
			findings, err := New(cfg).Check(repoPath)
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if !slices.Equal(findings, tt.want) {
				t.Errorf("findings = %+v, want %+v", findings, tt.want)
			}
		})
	}
}

// TestCheckDir_pathHoldsBlockedName: the plain scan checks the path of every
// tracked file, marked like a staged path finding and with the same file
// patterns, safe references and allow phrases. A file whose content is
// skipped still has its path checked.
func TestCheckDir_pathHoldsBlockedName(t *testing.T) {
	tests := []struct {
		name    string
		edit    func(*config.GuardConfig)
		rel     string
		content []byte
		want    []Finding
	}{
		{
			name:    "tracked file",
			rel:     "docs/acmecorp-notes.md",
			content: []byte("clean\n"),
			want:    []Finding{{Match: "acmecorp", File: "docs/acmecorp-notes.md"}},
		},
		{
			name:    "name in another casing",
			rel:     "AcmeCorp.md",
			content: []byte("clean\n"),
			want:    []Finding{{Match: "acmecorp", File: "AcmeCorp.md"}},
		},
		{
			name:    "path and content",
			rel:     "acmecorp.md",
			content: []byte("acmecorp\n"),
			want: []Finding{
				{Match: "acmecorp", File: "acmecorp.md"},
				{Match: "acmecorp", File: "acmecorp.md", Line: 1},
			},
		},
		{
			name:    "binary content skipped",
			rel:     "acmecorp.bin",
			content: []byte("x\x00y"),
			want:    []Finding{{Match: "acmecorp", File: "acmecorp.bin"}},
		},
		{
			name:    "oversize content skipped",
			rel:     "acmecorp.txt",
			content: bytes.Repeat([]byte("a"), maxFileBytes+1),
			want:    []Finding{{Match: "acmecorp", File: "acmecorp.txt"}},
		},
		{
			name:    "outside the file patterns",
			edit:    func(c *config.GuardConfig) { c.FilePatterns = []string{"*.go"} },
			rel:     "acmecorp.md",
			content: []byte("clean\n"),
		},
		{
			name:    "safe reference",
			edit:    func(c *config.GuardConfig) { c.Allowlist = []string{"acmecorp"} },
			rel:     "acmecorp.md",
			content: []byte("clean\n"),
		},
		{
			name:    "allow phrase",
			edit:    func(c *config.GuardConfig) { c.AllowPhrases = []string{"acmecorp-ok"} },
			rel:     "acmecorp-ok.md",
			content: []byte("clean\n"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoPath := committedRepo(t)
			addFile(t, repoPath, tt.rel, tt.content)
			cfg := acmecorpConfig(t)
			if tt.edit != nil {
				tt.edit(&cfg)
			}
			g := New(cfg)
			g.OnSkip = func(SkippedFile) {}
			findings, err := g.CheckDir(repoPath)
			if err != nil {
				t.Fatalf("CheckDir: %v", err)
			}
			if !slices.Equal(findings, tt.want) {
				t.Errorf("findings = %+v, want %+v", findings, tt.want)
			}
		})
	}
}

// TestParsePatch_binaryBlobs: a "Binary files" line records the blob id of
// its file's index line, except the all-zero id of a deleted side.
func TestParsePatch_binaryBlobs(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/a.txt b/a.txt",
		"new file mode 100644",
		"index 0000000000..aaaaaaaaaa",
		"Binary files /dev/null and b/a.txt differ",
		"diff --git a/link b/link",
		"deleted file mode 120000",
		"index bbbbbbbbbb..0000000000",
		"Binary files a/link and /dev/null differ",
		"diff --git a/x.go b/x.go",
		"index cccccccccc..dddddddddd 100644",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1 +1 @@",
		"+Binary files in a line of text",
		"",
	}, "\n")

	p, err := parsePatch([]byte(diff))
	if err != nil {
		t.Fatalf("parsePatch: %v", err)
	}
	if len(p.binary) != 1 || !p.binary["aaaaaaaaaa"] {
		t.Errorf("binary = %v, want only aaaaaaaaaa", p.binary)
	}
	if !slices.Equal(p.added, []string{"Binary files in a line of text"}) {
		t.Errorf("added = %q", p.added)
	}

	noIndex := "diff --git a/a b/a\nBinary files a/a and b/a differ\n"
	if _, err := parsePatch([]byte(noIndex)); err == nil {
		t.Error("parsePatch of a binary file with no index line: want error, got nil")
	}
}

// TestBinaryChanges_unlistedBlobFails: a binary blob the raw diff does not
// list fails the check instead of going unread.
func TestBinaryChanges_unlistedBlobFails(t *testing.T) {
	changes := []stagedChange{{status: 'A', path: "a.txt", newID: "aaaa"}}
	got, err := binaryChanges(changes, map[string]bool{"aaaa": true})
	if err != nil || len(got) != 1 {
		t.Fatalf("binaryChanges = %v, %v, want a.txt", got, err)
	}
	if _, err := binaryChanges(changes, map[string]bool{"bbbb": true}); err == nil {
		t.Error("binaryChanges with an unlisted blob: want error, got nil")
	}
}

// TestParseRawChanges: copies and renames keep the destination path, and
// every record keeps its status and both blob ids.
func TestParseRawChanges(t *testing.T) {
	const (
		zero = "0000000000000000000000000000000000000000"
		idA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		idB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	raw := ":000000 100644 " + zero + " " + idA + " A\x00new\nline.txt\x00" +
		":100644 100644 " + idA + " " + idB + " R090\x00old.txt\x00new.txt\x00" +
		":120000 100644 " + idA + " " + idB + " T\x00link\x00"
	got, err := parseRawChanges([]byte(raw))
	if err != nil {
		t.Fatalf("parseRawChanges: %v", err)
	}
	want := []stagedChange{
		{status: 'A', path: "new\nline.txt", oldID: zero, newID: idA},
		{status: 'R', path: "new.txt", oldID: idA, newID: idB},
		{status: 'T', path: "link", oldID: idA, newID: idB},
	}
	if !slices.Equal(got, want) {
		t.Errorf("parseRawChanges = %+v, want %+v", got, want)
	}
	if _, err := parseRawChanges([]byte("new.txt\x00")); err == nil {
		t.Error("parseRawChanges of a non-record: want error, got nil")
	}
}

// TestCheck_binaryBlobsNotHeld: blobs that are binary by content are
// discarded as they stream, so what Check allocates does not grow with their
// total size. Check used to hold every blob of at most maxFileBytes until it
// returned.
func TestCheck_binaryBlobsNotHeld(t *testing.T) {
	const (
		files    = 40
		fileSize = 900 << 10
		// Far below the files' total, far above what one stream needs.
		allocLimit = 4 << 20
	)
	repoPath := committedRepo(t)
	for i := range files {
		// A distinct first line gives each file a blob of its own.
		content := append(fmt.Appendf(nil, "%d\x00", i), make([]byte, fileSize)...)
		name := filepath.Join(repoPath, fmt.Sprintf("b%02d.bin", i))
		if err := os.WriteFile(name, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, repoPath, "add", ".")
	g := New(acmecorpConfig(t))

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := g.Check(repoPath); err != nil {
		t.Fatalf("Check: %v", err)
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > allocLimit {
		t.Errorf("Check allocated %d bytes for %d binary files of %d bytes, want at most %d",
			got, files, fileSize, allocLimit)
	}
}

// writeBlob stores content as a blob in repoPath and returns its id.
func writeBlob(t *testing.T, repoPath string, content []byte) string {
	t.Helper()
	cmd := exec.Command("git", "-C", repoPath, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(content)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git hash-object: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// describeBlob prints b without its content, which can be large.
func describeBlob(b blob) string {
	return fmt.Sprintf("{size %d, binary %t, content %d bytes, nil %t}",
		b.size, b.binary, len(b.content), b.content == nil)
}

// TestBlobStream_keepsOnlyTextWithinCap: next keeps the content of a text
// blob within maxFileBytes that it is asked for, and discards every other
// blob past its first sniffBytes, a binary blob over maxFileBytes included.
// Each blob after a discarded one is still read in its place.
func TestBlobStream_keepsOnlyTextWithinCap(t *testing.T) {
	text := []byte("connect to acmecorp\n")
	bin := append([]byte("a\x00"), make([]byte, 900<<10)...)
	bigBin := append([]byte("a\x00"), make([]byte, maxFileBytes)...)
	bigText := bytes.Repeat([]byte("a\n"), maxFileBytes/2+1)
	tests := []struct {
		name    string
		content []byte
		keep    bool
		want    blob
	}{
		{"binary", bin, true, blob{size: int64(len(bin)), binary: true}},
		{"binary over the cap", bigBin, true, blob{size: int64(len(bigBin)), binary: true}},
		{"text over the cap", bigText, true, blob{size: int64(len(bigText))}},
		{"text not asked for", text, false, blob{size: int64(len(text))}},
		{"text", text, true, blob{size: int64(len(text)), content: text}},
	}
	repoPath := committedRepo(t)
	ids := make([]string, len(tests))
	for i, tt := range tests {
		ids[i] = writeBlob(t, repoPath, tt.content)
	}

	s, err := openBlobStream(repoPath, ids)
	if err != nil {
		t.Fatalf("openBlobStream: %v", err)
	}
	for i, tt := range tests {
		got, err := s.next(ids[i], tt.keep)
		if err != nil {
			t.Fatalf("%s: next: %v", tt.name, err)
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: next = %s, want %s", tt.name, describeBlob(got), describeBlob(tt.want))
		}
	}
	if err := s.close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

// TestBlobStream_readFailures: an object git cannot find, an object that is
// not a blob, and a directory with no repository each fail the read, with
// git's reason when git gives one, and leave nothing for close to end.
func TestBlobStream_readFailures(t *testing.T) {
	repoPath := committedRepo(t)
	out, err := exec.Command("git", "-C", repoPath, "rev-parse", "HEAD^{tree}").Output()
	if err != nil {
		t.Fatalf("git rev-parse: %v", err)
	}
	tree := strings.TrimSpace(string(out))
	missing := strings.Repeat("e", len(tree))
	noRepo := t.TempDir()
	// Keep git from finding a repository above the temporary directory.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(noRepo))

	tests := []struct {
		name, dir, id, want string
	}{
		{name: "missing object", dir: repoPath, id: missing, want: missing + " missing"},
		{name: "not a blob", dir: repoPath, id: tree, want: tree + " tree"},
		{name: "no repository", dir: noRepo, id: missing, want: "not a git repository"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := openBlobStream(tt.dir, []string{tt.id})
			if err != nil {
				t.Fatalf("openBlobStream: %v", err)
			}
			_, err = s.next(tt.id, true)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("next = %v, want an error naming %q", err, tt.want)
			}
			if err := s.close(); err != nil {
				t.Errorf("close after a failed read: %v", err)
			}
		})
	}
}
