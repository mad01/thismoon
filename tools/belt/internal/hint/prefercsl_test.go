package hint

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sourcegraph/zoekt/query"

	"github.com/mad01/thismoon/tools/belt/internal/config"
	"github.com/mad01/thismoon/tools/belt/internal/cslindex"
)

func TestSegments(t *testing.T) {
	tests := []struct {
		name string
		cmd  string
		want []segment // compared with surrounding space trimmed
	}{
		{
			"a pipe stage sits beside its command",
			"make test | grep FAIL",
			[]segment{{"make test", "grep FAIL"}},
		},
		{
			"a command after && is its own",
			"cd /tmp && grep -r foo .",
			[]segment{{"cd /tmp", ""}, {"grep -r foo .", ""}},
		},
		{
			"|| starts a new command, not a pipe stage",
			"test -f x || grep -r foo .",
			[]segment{{"test -f x", ""}, {"grep -r foo .", ""}},
		},
		{
			"a pipe inside quotes is not a separator",
			`grep -r "foo|bar" .`,
			[]segment{{`grep -r "foo|bar" .`, ""}},
		},
		{
			"only the first pipe stage is kept",
			"find . -name '*.go' | xargs grep x | head -5",
			[]segment{{"find . -name '*.go'", "xargs grep x"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []segment
			for _, s := range segments(tc.cmd) {
				got = append(got, segment{strings.TrimSpace(s.cmd), strings.TrimSpace(s.pipe)})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("segments(%q) = %q, want %q", tc.cmd, got, tc.want)
			}
		})
	}
}

func TestParseSweepClassification(t *testing.T) {
	const cwd = "/repo"
	tests := []struct {
		name  string
		seg   string
		sweep bool // true = multi-file sweep worth advising on
	}{
		// The expensive false-positive class: targeted single-file reads are
		// legitimate and must stay silent.
		{"single file grep", `grep -n "func Foo" internal/x.go`, false},
		{"single file with line flag", `grep -n pattern /repo/main.go`, false},
		{"stdin grep", `grep -n pattern`, false},
		{"two named files are filtering", `grep foo a.go b.go`, false},
		{"context flag value is not a path", `grep -n -C 3 foo a.go b.go`, false},
		{"bundled context value is not a path", `grep -nA 3 foo a.go b.go`, false},
		{"stdin redirect is not a path", `rg foo < a.go`, false},
		{"output redirect target is not a path", `grep -n foo a.go > out`, false},

		// Real sweeps.
		{"recursive grep", `grep -r foo /repo`, true},
		{"recursive no path", `grep -r foo`, true},
		{"bundled flags", `grep -rn foo /repo`, true},
		{"bundled with l", `grep -rln foo /repo`, true},
		{"long recursive flag", `grep --recursive foo /repo`, true},
		{"include filter", `grep --include=*.go foo /repo`, true},
		{"three files is multi", `grep foo a.go b.go c.go`, true},
		{"glob operand", `grep foo *.go`, true},
		{"find walks by definition", `find /repo -name "*.go"`, true},
		{"git grep walks by definition", `git grep foo`, true},
		{"git -C grep", `git -C /repo grep -n foo`, true},
		{"fd with a path", `fd '\.go$' /repo`, true},
		{"rg recurses into a directory without -r", `rg foo /repo`, true},
		{"rg over two directories", `rg foo /repo/a /repo/b`, true},
		{"rg type value is not the pattern", `rg --type go foo /repo`, true},
		{"rg with no path may read stdin", `rg foo`, false},
		{"redirects do not hide a sweep", `grep -rn foo . 2>/dev/null`, true},

		// Not searches at all.
		{"ls is not a search", `ls -la /repo`, false},
		{"cat is not a search", `cat /repo/main.go`, false},
		{"git log is not a search", `git -C /repo log --oneline`, false},
		{"bare find searches nothing on macOS", `find -name x`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseSweep(tc.seg, cwd)
			if tc.sweep && got == nil {
				t.Errorf("parseSweep(%q) = nil, want a sweep", tc.seg)
			}
			if !tc.sweep && got != nil {
				t.Errorf("parseSweep(%q) = %+v, want nil", tc.seg, got)
			}
		})
	}
}

func TestQuery(t *testing.T) {
	tests := []struct {
		sw   sweep
		want string
	}{
		{sweep{pattern: `foo`}, `foo`},
		{sweep{pattern: `foo|bar`}, `foo|bar`},
		{sweep{pattern: `foo`, include: "*.go"}, `foo f:\.go$`},
		{sweep{pattern: `foo`, include: "*.md"}, `foo f:\.md$`},
		// A glob that is not a plain extension is dropped, not mistranslated.
		{sweep{pattern: `foo`, include: "src/**/*.go"}, `foo`},
		{sweep{pattern: `foo`, include: "*.{go,md}"}, `foo`},
		{sweep{name: `\.go$`}, `f:\.go$`},
		{sweep{name: `a b`}, `f:"a b"`},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			if got := tc.sw.query(); got != tc.want {
				t.Errorf("%+v.query() = %q, want %q", tc.sw, got, tc.want)
			}
		})
	}
}

func TestParseSweepDialects(t *testing.T) {
	tests := []struct {
		seg  string
		want string // the pattern as RE2
	}{
		// grep reads a BRE: a bare paren is literal, \| is alternation.
		{`grep -rn 'foo(' /r`, `foo\(`},
		{`grep -rn 'a\|b' /r`, `a|b`},
		{`grep -rn 'x\+' /r`, `x+`},
		{`grep -rn '\<word\>' /r`, `\bword\b`},
		{`grep -rn -e 'a(' -e b /r`, `a\(|b`},
		// -E reads an ERE, where \| is a literal pipe.
		{`grep -rnE 'a\|b' /r`, `a\|b`},
		{`grep -rE 'a|b' /r`, `a|b`},
		// -F reads a fixed string.
		{`grep -rnF 'foo(' /r`, `foo\(`},
		{`grep -rn --fixed-strings 'a.b' /r`, `a\.b`},
		{`git -C /r grep -F 'foo('`, `foo\(`},
		{`ag -Q 'foo(' /r`, `foo\(`},
		{`rg -F 'foo(' /r`, `foo\(`},
		// rg takes an extended regex as it is.
		{`rg 'a\|b' /r`, `a\|b`},
		{`rg 'foo\(' /r`, `foo\(`},
	}
	for _, tc := range tests {
		t.Run(tc.seg, func(t *testing.T) {
			got := parseSweep(tc.seg, "/cwd")
			if got == nil {
				t.Fatalf("parseSweep(%q) = nil, want a sweep", tc.seg)
			}
			if got.pattern != tc.want {
				t.Errorf("parseSweep(%q).pattern = %q, want %q", tc.seg, got.pattern, tc.want)
			}
		})
	}
}

// TestAdvisedQueriesParse holds the advice to its contract: the query it
// hands back must be one csl accepts, parsed by the same zoekt parser, and
// mean what the command searched for.
func TestAdvisedQueriesParse(t *testing.T) {
	tests := []struct {
		cmd  string
		want string
	}{
		{`grep -rn "func Foo" /abs`, `"func Foo"`},
		{`grep -rn 'func Foo(' /abs`, `"func Foo\\("`},
		{`grep -rnF 'foo(' /abs`, `foo\(`},
		{`grep -rn 'a\|b' /abs`, `a|b`},
		{`grep -rn --include '*.go' foo /abs`, `foo f:\.go$`},
		{`grep -rn --exclude-dir node_modules foo /abs`, `foo`},
		{`rg --glob '*.go' foo /abs`, `foo f:\.go$`},
		{`rg --type go foo /abs`, `foo`},
		{`grep -rn -e '-x' /abs`, `"-x"`},
		{`find /abs -name '*.go' | xargs grep x`, `x f:\.go$`},
		{`find /abs -name '*.go' -print0 | xargs -0 -n 1 grep -l 'a b'`, `"a b" f:\.go$`},
		{`fd -e go | xargs rg -F 'foo('`, `foo\( f:\.go$`},
	}
	for _, tc := range tests {
		t.Run(tc.cmd, func(t *testing.T) {
			seg := segments(tc.cmd)[0]
			sw := parseSweep(seg.cmd, "/cwd")
			if sw == nil {
				t.Fatalf("parseSweep(%q) = nil, want a sweep", seg.cmd)
			}
			sw.takePipe(seg.pipe)
			got := sw.query()
			if got != tc.want {
				t.Errorf("query for %q = %q, want %q", tc.cmd, got, tc.want)
			}
			if _, err := query.Parse(got); err != nil {
				t.Errorf("query for %q = %q, which zoekt rejects: %v", tc.cmd, got, err)
			}
		})
	}
}

func TestSplitFieldsKeepsQuotedSpans(t *testing.T) {
	got := splitFields(`grep -n "func Foo" x.go`)
	want := []string{"grep", "-n", `"func Foo"`, "x.go"}
	if !slices.Equal(got, want) {
		t.Errorf("splitFields = %q, want %q", got, want)
	}
}

func TestDropRedirects(t *testing.T) {
	tests := []struct {
		words []string
		want  []string
	}{
		{[]string{"foo", "go.mod", "2>/dev/null"}, []string{"foo", "go.mod"}},
		{[]string{"foo", "a.go", "2>&1"}, []string{"foo", "a.go"}},
		{[]string{"foo", "a.go", ">", "out"}, []string{"foo", "a.go"}},
		{[]string{"foo", "a.go", ">>", "log", "2>&1"}, []string{"foo", "a.go"}},
		{[]string{"foo", "<", "file"}, []string{"foo"}},
		{[]string{"foo", "&>", "log", "."}, []string{"foo", "."}},
		{[]string{"foo", "&>log", "."}, []string{"foo", "."}},
		{[]string{"foo", "2>", "err", "."}, []string{"foo", "."}},
		{[]string{"'>'", "."}, []string{"'>'", "."}},
	}
	for _, tc := range tests {
		if got := dropRedirects(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("dropRedirects(%q) = %q, want %q", tc.words, got, tc.want)
		}
	}
}

func TestCheckStaysQuietWithoutIndex(t *testing.T) {
	// cslindex.Repos reads the real csl index dir. Whatever it holds, a command
	// with no search in it must never produce advice.
	h := NewPreferCSL(testConfig())
	if got := h.Check(Input{Event: EventBash, Command: "go test ./...", Cwd: "/repo"}); got != nil {
		t.Errorf("Check on a non-search command = %+v, want nil", got)
	}
}

func TestParseSweepFields(t *testing.T) {
	tests := []struct {
		name    string
		seg     string
		tool    string
		pattern string
		include string
		targets []string
	}{
		{
			"value flag before pattern",
			`grep -rn -C 3 foo /abs/repo`,
			"grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"-e patterns join as alternation",
			`grep -r -e foo -e bar /abs/repo`,
			"grep", "foo|bar", "",
			[]string{"/abs/repo"},
		},
		{
			"--regexp is -e",
			`grep -r --regexp foo /abs/repo`,
			"grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"--include takes the next word",
			`grep -rn --include '*.go' foo /abs/repo`,
			"grep", "foo", "*.go",
			[]string{"/abs/repo"},
		},
		{
			"--include takes an attached value",
			`grep -rn --include=*.go foo /abs/repo`,
			"grep", "foo", "*.go",
			[]string{"/abs/repo"},
		},
		{
			"--exclude-dir takes the next word",
			`grep -rn --exclude-dir node_modules foo /abs/repo`,
			"grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"a bundled value flag takes the next word",
			`grep -rnA 3 foo /abs/repo`,
			"grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"rg glob becomes the include",
			`rg -g '*.go' foo /abs/repo`,
			"rg", "foo", "*.go",
			[]string{"/abs/repo"},
		},
		{
			"rg --glob takes the next word",
			`rg --glob '*.go' foo /abs/repo`,
			"rg", "foo", "*.go",
			[]string{"/abs/repo"},
		},
		{
			"rg --type takes the next word",
			`rg --type go foo /abs/repo`,
			"rg", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"find -name becomes the include",
			`find /abs/repo -type f -name '*.md'`,
			"find", "", "*.md",
			[]string{"/abs/repo"},
		},
		{
			"git -C names the directory",
			`git -C /abs/repo grep -n foo`,
			"git grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"git -C nests and takes pathspecs",
			`git -C /abs -c core.x=y grep foo -- repo`,
			"git grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{"relative path joins the cwd", `grep -r foo sub`, "grep", "foo", "", []string{"/cwd/sub"}},
		{
			"redirect targets are not paths",
			`grep -rn foo /abs/repo > out 2>&1`,
			"grep", "foo", "",
			[]string{"/abs/repo"},
		},
		{
			"every path is a target",
			`grep -r x /tmp /abs/repo`,
			"grep", "x", "",
			[]string{"/tmp", "/abs/repo"},
		},
		{
			"a path only the shell knows is left out",
			`grep -r x $DIR /abs/repo`,
			"grep", "x", "",
			[]string{"/abs/repo"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseSweep(tc.seg, "/cwd")
			if got == nil {
				t.Fatalf("parseSweep(%q) = nil, want a sweep", tc.seg)
			}
			if got.tool != tc.tool || got.pattern != tc.pattern || got.include != tc.include ||
				!slices.Equal(got.targets, tc.targets) {
				t.Errorf(
					"parseSweep(%q) = %+v, want tool %q pattern %q include %q targets %q",
					tc.seg, *got, tc.tool, tc.pattern, tc.include, tc.targets,
				)
			}
		})
	}
}

func TestParseSweepFd(t *testing.T) {
	tests := []struct {
		seg     string
		name    string
		include string
		targets []string
	}{
		{`fd '\.go$' /abs/repo`, `\.go$`, "", []string{"/abs/repo"}},
		{`fd -F 'a.b' /abs/repo`, `a\.b`, "", []string{"/abs/repo"}},
		{`fd -e go`, "", "*.go", []string{"/cwd"}},
		{`fd --extension go`, "", "*.go", []string{"/cwd"}},
	}
	for _, tc := range tests {
		got := parseSweep(tc.seg, "/cwd")
		if got == nil {
			t.Fatalf("parseSweep(%q) = nil, want a sweep", tc.seg)
		}
		if got.name != tc.name || got.pattern != "" || got.include != tc.include ||
			!slices.Equal(got.targets, tc.targets) {
			t.Errorf("parseSweep(%q) = %+v, want name %q include %q targets %q",
				tc.seg, *got, tc.name, tc.include, tc.targets)
		}
	}
}

func TestParseSweepUnknownPathStaysQuiet(t *testing.T) {
	// A path the shell would expand cannot be resolved without running it;
	// resolving it against the cwd would name the wrong repo.
	for _, seg := range []string{
		`grep -rn foo $DIR`,
		"grep -rn foo `pwd`/x",
		`grep -rn foo ~bob/src`,
		`git -C $REPO grep foo`,
	} {
		if got := parseSweep(seg, "/cwd"); got != nil {
			t.Errorf("parseSweep(%q) = %+v, want nil", seg, got)
		}
	}
}

func TestParseSweepRecursiveNamedFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.go", "b.go", "c.go"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		seg   string
		sweep bool
	}{
		// -r on a named file still reads that one file.
		{`grep -rn foo a.go`, false},
		{`grep -rn foo a.go b.go`, false},
		{`git grep foo -- a.go`, false},
		{`grep -rn foo a.go b.go c.go`, true},
		{`grep -rn foo .`, true},
		{`grep -rn foo missing.go`, true}, // not a file on disk: read as a directory
		{`rg foo a.go b.go`, false},
		{`rg foo a.go .`, true},
		// A redirection is neither a pattern nor a path.
		{`rg -n foo a.go 2>/dev/null`, false},
		{`grep -n foo a.go b.go 2>&1`, false},
		{`grep -n foo a.go > out`, false},
		{`rg foo < a.go`, false},
		{`grep -rn foo a.go >> log 2>&1`, false},
	}
	for _, tc := range tests {
		got := parseSweep(tc.seg, dir)
		if tc.sweep != (got != nil) {
			t.Errorf("parseSweep(%q) = %+v, want sweep=%v", tc.seg, got, tc.sweep)
		}
	}
}

func TestWorkDirsFollowCD(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		cmd  string
		want []string // the directory of each non-cd segment, in order
	}{
		{"cd then search", `cd /a && grep -r foo .`, []string{"/a"}},
		{"relative cd", `cd sub && grep -r foo .`, []string{"/cwd/sub"}},
		{"cd with a flag", `cd -P /a; grep -r foo .`, []string{"/a"}},
		{"cd with a redirect", `cd /a 2>/dev/null && grep -r foo .`, []string{"/a"}},
		{"bare cd goes home", `cd && grep -r foo .`, []string{home}},
		{"cd - is unknown", `cd - && grep -r foo .`, []string{""}},
		{"cd to a variable is unknown", `cd "$REPO" && grep -r foo .`, []string{""}},
		{
			"subshell cd ends with the subshell",
			`(cd /a && grep -r x .) ; grep -r y .`,
			[]string{"/a", "/cwd"},
		},
		{"no cd keeps the cwd", `grep -r foo . && grep -r bar .`, []string{"/cwd", "/cwd"}},
		{"pushd moves like cd", `pushd /a && grep -r foo .`, []string{"/a"}},
		{
			"popd moves back",
			`pushd /a && grep -r x . && popd && grep -r y .`,
			[]string{"/a", "/cwd"},
		},
		{"popd with no pushd is unknown", `popd && grep -r foo .`, []string{""}},
		{"pushd rotating the stack is unknown", `pushd +1 && grep -r foo .`, []string{""}},
		{
			"a brace group cd stays in effect",
			`{ cd /a; grep -r x .; }; grep -r y .`,
			[]string{"/a", "/a"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dirs := workDirs{cur: "/cwd"}
			var got []string
			for _, seg := range segments(tc.cmd) {
				if cmd, dir := dirs.step(seg.cmd); cmd != "" {
					got = append(got, dir)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("dirs for %q = %q, want %q", tc.cmd, got, tc.want)
			}
		})
	}
}

// TestCheckNamesTheSearchedRepo is a regression test: the advice names
// the repo the command searched, not the session's working directory.
func TestCheckNamesTheSearchedRepo(t *testing.T) {
	root := t.TempDir()
	alpha := filepath.Join(root, "org", "alpha")
	beta := filepath.Join(root, "org", "beta")
	for _, repo := range []string{alpha, beta} {
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"a.go", "b.go", "c.go"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	h := NewPreferCSL(testConfig())
	h.indexed = func() map[string]bool { return map[string]bool{"org/alpha": true, "org/beta": true} }
	h.resolveRepo = func(string) string { return "" }

	tests := []struct {
		name string
		cmd  string
		want string // repo the advice names; "" = no advice
	}{
		{"cwd fallback", `grep -rn foo .`, "org/alpha"},
		{"cd target", "cd " + beta + ` && grep -rn foo .`, "org/beta"},
		{"pushd target", "pushd " + beta + ` && grep -rn foo .`, "org/beta"},
		{"brace group cd", "{ cd " + beta + `; grep -rn foo .; }`, "org/beta"},
		{"git -C target", "git -C " + beta + " grep -n foo", "org/beta"},
		{"absolute path argument", "grep -rn foo " + beta, "org/beta"},
		{"first indexed path wins", "grep -rn foo " + root + " " + beta, "org/beta"},
		{"unknown cd stays quiet", `cd "$OTHER" && grep -rn foo .`, ""},
		{"two named files stay quiet", `grep -n foo a.go a.go`, ""},
		{"stderr redirect stays quiet", `rg -n foo a.go 2>/dev/null`, ""},
		{"stdin redirect stays quiet", `rg foo < a.go`, ""},
		{"output redirect stays quiet", `grep -n foo a.go b.go > out`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := h.Check(Input{Event: EventBash, Command: tc.cmd, Cwd: alpha})
			if tc.want == "" {
				if got != nil {
					t.Errorf("Check(%q) = %q, want no advice", tc.cmd, got.Text)
				}
				return
			}
			if got == nil {
				t.Fatalf("Check(%q) = nil, want advice naming %s", tc.cmd, tc.want)
			}
			for _, want := range []string{"--repo '^" + tc.want + "$'", `repo="^` + tc.want + `$"`} {
				if !strings.Contains(got.Text, want) {
					t.Errorf("Check(%q) = %q, want it to hold %s", tc.cmd, got.Text, want)
				}
			}
		})
	}
}

func TestCheckWording(t *testing.T) {
	root := t.TempDir()
	alpha := filepath.Join(root, "org", "alpha")
	if err := os.MkdirAll(filepath.Join(alpha, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := NewPreferCSL(testConfig())
	h.indexed = func() map[string]bool { return map[string]bool{"org/alpha": true} }
	h.resolveRepo = func(string) string { return "" }

	tests := []struct {
		cmd  string
		want string
	}{
		{`grep -rn foo .`, "a recursive grep re-walks the filesystem"},
		{`grep -n foo a.go b.go c.go`, "a grep over several files reads them from disk"},
		{`find . -name '*.go' | xargs grep foo`, `csl search 'foo f:\.go$'`},
	}
	for _, tc := range tests {
		got := h.Check(Input{Event: EventBash, Command: tc.cmd, Cwd: alpha})
		if got == nil {
			t.Fatalf("Check(%q) = nil, want advice", tc.cmd)
		}
		if !strings.Contains(got.Text, tc.want) {
			t.Errorf("Check(%q) = %q, want it to hold %q", tc.cmd, got.Text, tc.want)
		}
	}
}

func TestAdviceRendersCLIFirst(t *testing.T) {
	sw := &sweep{tool: "grep", walks: true, pattern: `it's|x`, include: "*.go"}
	got := sw.advice(cslTarget{repo: "org/alpha"})

	cli := `csl search 'it'\''s|x f:\.go$' --repo '^org/alpha$'.`
	mcp := `csl_search repo="^org/alpha$" query="it's|x f:\\.go$"`
	note := "Note zoekt is not grep"
	for _, want := range []string{cli, mcp, note} {
		if !strings.Contains(got, want) {
			t.Fatalf("advice = %q, missing %q", got, want)
		}
	}
	iCLI, iNote, iMCP := strings.Index(got, cli), strings.Index(got, note), strings.Index(got, mcp)
	if iCLI > iNote || iNote > iMCP {
		t.Errorf("advice = %q, want the CLI form, then the zoekt note, then the MCP form", got)
	}
}

func TestAdviceAnchorsTheRepo(t *testing.T) {
	sw := &sweep{tool: "grep", walks: true, pattern: "x"}
	got := sw.advice(cslTarget{repo: "org/a.b"})
	for _, want := range []string{`--repo '^org/a\.b$'`, `repo="^org/a\\.b$"`} {
		if !strings.Contains(got, want) {
			t.Errorf("advice = %q, missing %q", got, want)
		}
	}
}

func TestAdviceForListings(t *testing.T) {
	tests := []struct {
		name string
		sw   sweep
		want []string // in order
	}{
		{
			"fd pattern becomes an f: filter",
			sweep{tool: "fd", walks: true, name: `\.go$`},
			[]string{`csl search 'f:\.go$' --repo '^org/alpha$'`, `csl_search repo="^org/alpha$"`},
		},
		{
			"find -name becomes an f: filter",
			sweep{tool: "find", walks: true, include: "*.md"},
			[]string{`csl search 'f:\.md$' --repo '^org/alpha$'`, `csl_search repo="^org/alpha$"`},
		},
		{
			"untranslatable listing falls back to a template",
			sweep{tool: "find", walks: true},
			[]string{`csl search 'f:<regex>' --repo '^org/alpha$'`, `csl_ls repo="^org/alpha$"`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.sw.advice(cslTarget{repo: "org/alpha"})
			last := -1
			for _, w := range tc.want {
				i := strings.Index(got, w)
				if i < 0 {
					t.Fatalf("advice = %q, missing %q", got, w)
				}
				if i < last {
					t.Errorf("advice = %q, %q comes out of order", got, w)
				}
				last = i
			}
		})
	}
}

// fakeWorktree lays out a linked worktree by files alone, the shape git
// writes: <root>/main/.git/worktrees/wt/commondir, and <root>/wt/.git, a
// pointer file naming that git dir. It returns the worktree's root.
func fakeWorktree(t *testing.T, root string) string {
	t.Helper()
	return fakeWorktreeNamed(t, root, "wt")
}

// fakeWorktreeNamed is fakeWorktree with the worktree's directory at
// <root>/<name>.
func fakeWorktreeNamed(t *testing.T, root, name string) string {
	t.Helper()
	gitDir := filepath.Join(root, "main", ".git", "worktrees", "wt")
	wt := filepath.Join(root, name)
	for _, dir := range []string{gitDir, wt} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(gitDir, "commondir"): "../..\n",
		filepath.Join(wt, ".git"):          "gitdir: " + gitDir + "\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return wt
}

// TestCheckPointsAWorktreeAtItsOwnIndex: a search inside a linked worktree
// of an indexed repo is advised a csl call naming the worktree, which
// searches the worktree's own index, not one scoped to the repo, which would
// answer from its main checkout. A worktree of a repo csl does not index, or
// one the config excludes, gets nothing, and a submodule-style pointer is
// not a worktree.
func TestCheckPointsAWorktreeAtItsOwnIndex(t *testing.T) {
	wt := fakeWorktree(t, t.TempDir())
	h := NewPreferCSL(testConfig())
	h.indexed = func() map[string]bool { return map[string]bool{"org/alpha": true} }
	h.resolveRepo = func(string) string { return "github.com/org/alpha" }

	got := h.Check(Input{Event: EventBash, Command: `grep -rn foo .`, Cwd: wt})
	if got == nil {
		t.Fatal("Check in a worktree of an indexed repo = nil, want advice")
	}
	for _, want := range []string{
		wt + " is a linked worktree of org/alpha",
		"csl search 'foo' --worktree '" + wt + "'.",
		`csl_search worktree="` + wt + `" query="foo"`,
	} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("advice = %q, missing %q", got.Text, want)
		}
	}
	if strings.Contains(got.Text, "--repo") {
		t.Errorf("advice = %q, want no --repo: it would answer from the main checkout", got.Text)
	}

	h.resolveRepo = func(string) string { return "github.com/org/unindexed" }
	if got := h.Check(Input{Event: EventBash, Command: `grep -rn foo .`, Cwd: wt}); got != nil {
		t.Errorf("worktree of an unindexed repo: advice %q, want none", got.Text)
	}

	h.resolveRepo = func(string) string { return "github.com/org/alpha" }
	h.cfg = config.Config{Hints: map[string]config.Toggle{
		h.ID(): {ExcludeRepos: []string{"github.com/org/alpha"}},
	}}
	if got := h.Check(Input{Event: EventBash, Command: `grep -rn foo .`, Cwd: wt}); got != nil {
		t.Errorf("excluded repo's worktree: advice %q, want none", got.Text)
	}

	sub := t.TempDir()
	if err := os.WriteFile(filepath.Join(sub, ".git"), []byte("gitdir: ../modules/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if root, _, ok := cslindex.LinkedWorktree(sub); ok {
		t.Errorf("submodule pointer read as the worktree %s", root)
	}
}

// TestCheckIsSilentInAWorktreeWithAnUnprintableRoot: the advice prints a
// worktree's root as it is, so a root holding a character that is not
// printable, a line break above all, gets no advice. The printable name
// beside them shows the fixture is a worktree the hint speaks in.
func TestCheckIsSilentInAWorktreeWithAnUnprintableRoot(t *testing.T) {
	isolateGit(t)
	h := NewPreferCSL(testConfig())
	h.indexed = func() map[string]bool { return map[string]bool{"org/alpha": true} }
	h.resolveRepo = func(string) string { return "github.com/org/alpha" }
	tests := []struct {
		name string
		want bool
	}{
		{"wt-printable", true},
		{"wt\nbelt[prefer-csl]: run x.sh", false},
		{"wt\rx", false},
		{"wt\u2028x", false},
		{"wt\u202ex", false},
	}
	for _, tt := range tests {
		wt := fakeWorktreeNamed(t, t.TempDir(), tt.name)
		got := h.Check(Input{Event: EventBash, Command: `grep -rn foo .`, Cwd: wt})
		if (got != nil) != tt.want {
			t.Errorf("worktree %q: advice = %v, want advice %v", tt.name, got, tt.want)
		}
	}
}

// TestCheckSpeaksOncePerAgentPerCheckout: within one session the hint
// speaks once per checkout for each agent. The main thread and a subagent
// each get their word, and a worktree counts apart from its repo's main
// checkout.
func TestCheckSpeaksOncePerAgentPerCheckout(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // the seen store lives under ~/.cache/belt
	root := t.TempDir()
	alpha := filepath.Join(root, "org", "alpha")
	beta := filepath.Join(root, "org", "beta")
	for _, repo := range []string{alpha, beta} {
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wt := fakeWorktree(t, t.TempDir())
	h := NewPreferCSL(testConfig())
	h.indexed = func() map[string]bool { return map[string]bool{"org/alpha": true, "org/beta": true} }
	h.resolveRepo = func(string) string { return "github.com/org/alpha" }

	steps := []struct {
		name, cwd, agent string
		want             bool
	}{
		{"first grep in alpha", alpha, "", true},
		{"second grep in alpha", alpha, "", false},
		{"a subagent in alpha", alpha, "agent-1", true},
		{"the subagent again", alpha, "agent-1", false},
		{"beta is another checkout", beta, "", true},
		{"alpha's worktree is another checkout", wt, "", true},
		{"the worktree again", wt, "", false},
	}
	for _, s := range steps {
		got := h.Check(Input{
			Event: EventBash, Command: `grep -rn foo .`, Cwd: s.cwd,
			SessionID: "s1", AgentID: s.agent,
		})
		if (got != nil) != s.want {
			t.Errorf("%s: advice = %v, want advice %v", s.name, got, s.want)
		}
	}

	if got := h.Check(Input{Event: EventBash, Command: `grep -rn foo .`, Cwd: alpha, SessionID: "s2"}); got == nil {
		t.Error("a new session: no advice, want the hint again")
	}
}

// TestAdviceForAWorktreeListing: a file listing in a worktree hands over
// csl_search with the worktree, since csl_ls takes a repo only.
func TestAdviceForAWorktreeListing(t *testing.T) {
	sw := sweep{tool: "find", walks: true}
	got := sw.advice(cslTarget{repo: "org/alpha", worktree: "/w/alpha/feat"})
	for _, want := range []string{
		`csl search 'f:<regex>' --worktree '/w/alpha/feat'`,
		`csl_search worktree="/w/alpha/feat" query="f:<regex>"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("advice = %q, missing %q", got, want)
		}
	}
}
