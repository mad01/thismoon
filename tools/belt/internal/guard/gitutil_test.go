package guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// TestMain clears CDPATH, which the cd tracking reads from belt's own
// environment (walkSegments), so no test depends on the shell running it.
// It keeps the machine's git config out of every test the same way
// (isolateGitConfig). It also moves the test temp folder out of the temp
// roots when it lies in one, as /tmp does on Linux: file-discard passes
// every delete inside a temp root, so its fixtures must sit outside them,
// as macOS's /var/folders does.
func TestMain(m *testing.M) {
	if err := os.Unsetenv("CDPATH"); err != nil {
		panic(err)
	}
	if err := isolateGitConfig(); err != nil {
		panic(err)
	}
	base, err := tempOutsideRoots()
	if err != nil {
		panic(err)
	}
	code := m.Run()
	if base != "" {
		if err := os.RemoveAll(base); err != nil {
			fmt.Fprintln(os.Stderr, "remove test temp folder:", err)
		}
	}
	os.Exit(code)
}

// machineConfigEnv are the variables that bring config into git beyond a
// repo's own file: settings from the environment, and a core.fsmonitor
// stand-in git reads when the key is unset.
var machineConfigEnv = []string{"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_TEST_FSMONITOR"}

// isolateGitConfig points git at an empty global config and no system
// config, and drops machineConfigEnv, for belt's own git calls (repoFsmonitor
// among them) and every fixture's. A developer's core.fsmonitor, identity
// or hooks then never change a result. A test that needs one of them sets
// it itself.
func isolateGitConfig() error {
	for _, name := range machineConfigEnv {
		if err := os.Unsetenv(name); err != nil {
			return err
		}
	}
	if err := os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull); err != nil {
		return err
	}
	return os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// tempOutsideRoots points TMPDIR at a fresh folder in the home folder when
// the system temp folder lies in a temp root (underTempRoot), and returns
// that folder, "" when nothing moved.
func tempOutsideRoots() (string, error) {
	if !underTempRoot(filepath.Join(os.TempDir(), "x"), "") {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	base, err := os.MkdirTemp(home, ".belt-guard-test-")
	if err != nil {
		return "", err
	}
	return base, os.Setenv("TMPDIR", base)
}

// invocationDirs lists the directory of each invocation, in order.
func invocationDirs(cmds []gitInvocation) []string {
	var dirs []string
	for _, c := range cmds {
		dirs = append(dirs, c.dir)
	}
	return dirs
}

// TestGitCommandsAt pins where the parser places an invocation: the tracked
// shell directory for a bare one, the -C target for the rest, expanded the
// way the shell would (resolveDir), and "" for a target only a shell can
// expand (docs/adr/0058).
func TestGitCommandsAt(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	const home = "/Users/tester"
	tests := []struct {
		name    string
		command string
		cwd     string
		sub     string
		want    []string // dir per matching invocation, in order
	}{
		{"bare runs in cwd", "git commit -m x", "/session", "commit", []string{"/session"}},
		{
			"absolute -C",
			"git -C /other/repo commit -m x",
			"/session",
			"commit",
			[]string{"/other/repo"},
		},
		{"tilde -C", "git -C ~ push", "/session", "push", []string{home}},
		{
			"tilde path -C",
			"git -C ~/code/worklog push origin main",
			"/session",
			"push",
			[]string{home + "/code/worklog"},
		},
		{
			"HOME -C",
			"git -C $HOME/code/worklog push origin main",
			"/session",
			"push",
			[]string{home + "/code/worklog"},
		},
		{
			"braced HOME -C",
			"git -C ${HOME}/code/worklog push",
			"/session",
			"push",
			[]string{home + "/code/worklog"},
		},
		{
			"double-quoted HOME -C",
			`git -C "$HOME/code/worklog" push`,
			"/session",
			"push",
			[]string{home + "/code/worklog"},
		},
		{
			"double-quoted absolute -C",
			`git -C "/other/repo" push`,
			"/session",
			"push",
			[]string{"/other/repo"},
		},
		{
			"single-quoted HOME -C is literal",
			`git -C '$HOME/code' push`,
			"/session",
			"push",
			[]string{""},
		},
		{"quoted tilde -C is literal", `git -C "~/code" push`, "/session", "push", []string{""}},
		{
			"relative -C joins cwd",
			"git -C sub/repo commit",
			"/session",
			"commit",
			[]string{"/session/sub/repo"},
		},
		{
			"dot-dot -C stays as written for git",
			"git -C ../other commit",
			"/session/repo",
			"commit",
			[]string{"/session/repo/../other"},
		},
		{
			"dot-dot cd is logical",
			"cd ../other && git commit -m x",
			"/session/repo",
			"commit",
			[]string{"/session/other"},
		},
		{"variable -C is unknown", "git -C $TARGET push", "/session", "push", []string{""}},
		{"substitution -C is unknown", `git -C "$(pwd)" push`, "/session", "push", []string{""}},
		{"chained -C", "git -C /a -C b commit", "/session", "commit", []string{"/a/b"}},
		{
			"-C after -c",
			"git -c user.email=x@example.com -C ~/repo commit",
			"/session",
			"commit",
			[]string{home + "/repo"},
		},
		{
			"two commits",
			"git -C /a commit -m x && git commit -m y",
			"/session",
			"commit",
			[]string{"/a", "/session"},
		},
		{
			"cd then bare commit",
			"cd /other/repo && git commit -m x",
			"/session",
			"commit",
			[]string{"/other/repo"},
		},
		{
			"cd relative then bare commit",
			"cd repo && git commit -m x",
			"/session",
			"commit",
			[]string{"/session/repo"},
		},
		{
			"tilde cd then bare commit",
			"cd ~/.worktrees/repo/slug && git commit -m x",
			"/session",
			"commit",
			[]string{home + "/.worktrees/repo/slug"},
		},
		{
			"HOME cd then bare commit",
			"cd $HOME/repo && git commit -m x",
			"/session",
			"commit",
			[]string{home + "/repo"},
		},
		{
			"pushd then bare commit",
			"pushd /other/repo && git commit -m x",
			"/session",
			"commit",
			[]string{"/other/repo"},
		},
		{"bare cd goes home", "cd && git commit -m x", "/session", "commit", []string{home}},
		{
			"cd then relative -C",
			"cd /other && git -C repo commit -m x",
			"/session",
			"commit",
			[]string{"/other/repo"},
		},
		{
			"variable cd is unknown",
			"cd $TARGET && git commit -m x",
			"/session",
			"commit",
			[]string{""},
		},
		{"cd dash is unknown", "cd - && git commit -m x", "/session", "commit", []string{""}},
		{
			"absolute -C after variable cd",
			"cd $TARGET && git -C /other/repo commit -m x",
			"/session",
			"commit",
			[]string{"/other/repo"},
		},
		{
			"cd persists across segments",
			"cd /a; git commit -m x; git commit -m y",
			"/session",
			"commit",
			[]string{"/a", "/a"},
		},
		{
			"popd is unknown",
			"pushd /a && popd && git commit -m x",
			"/session",
			"commit",
			[]string{""},
		},
		{"bare pushd is unknown", "pushd && git commit -m x", "/session", "commit", []string{""}},
		{
			"popd then absolute -C is known",
			"pushd /a && popd && git -C /b commit -m x",
			"/session",
			"commit",
			[]string{"/b"},
		},
		{
			"--git-dir is unknown",
			"git --git-dir /r/.git commit -m x",
			"/session",
			"commit",
			[]string{""},
		},
		{
			"--work-tree= is unknown",
			"git --work-tree=/r commit -m x",
			"/session",
			"commit",
			[]string{""},
		},
		{
			"--git-dir then -C is still unknown",
			"git --git-dir=/r/.git -C /x commit -m x",
			"/session",
			"commit",
			[]string{""},
		},
		{
			"global flag before the subcommand",
			"git --no-pager commit -m x",
			"/session",
			"commit",
			[]string{"/session"},
		},
		{
			"short global flag before -C",
			"git -p -C /a commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"value flag consumes its value",
			"git --namespace ns commit -m x",
			"/session",
			"commit",
			[]string{"/session"},
		},
		{
			"equals-form value flag",
			"git --config-env=user.email=MAIL commit -m x",
			"/session",
			"commit",
			[]string{"/session"},
		},
		{
			"value flag value is not the subcommand",
			"git --namespace commit status",
			"/session",
			"commit",
			nil,
		},
		{"cd -P is unknown", "cd -P /a && git commit -m x", "/session", "commit", []string{""}},
		{
			"cd -L stays logical",
			"cd -L /a && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"cd -- then a target",
			"cd -- /a && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"cd with output redirected",
			"cd /a >/dev/null 2>&1 && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"quiet pushd",
			"pushd /a > /dev/null && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"cd after && holds through the && chain",
			"git fetch && cd /a && git status && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"a quote in a comment opens no string",
			"# don't push from here\ncd /a && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"cd or exit holds after ;",
			"cd /a || exit 1; git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"CDPATH set, cd to a ./ path",
			"CDPATH=/p; cd ./repo && git commit -m x",
			"/session",
			"commit",
			[]string{"/session/repo"},
		},
		{
			"CDPATH set, absolute cd",
			"export CDPATH=/p; cd /a && git commit -m x",
			"/session",
			"commit",
			[]string{"/a"},
		},
		{
			"GIT_DIR prefix stays on its own command",
			"GIT_DIR=/r/.git git status; git commit -m x",
			"/session",
			"commit",
			[]string{"/session"},
		},
		{
			"other git env prefix",
			`GIT_SSH_COMMAND="ssh -i k" git commit -m x`,
			"/session",
			"commit",
			[]string{"/session"},
		},
		{"other subcommand ignored", "git -C /a status", "/session", "commit", nil},
		{"quoted mention ignored", `echo "git commit -m x"`, "/session", "commit", nil},
		{"no subcommand", "git -C /a", "/session", "commit", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := invocationDirs(gitCommandsAt(tt.command, tt.cwd, tt.sub))
			if !slices.Equal(got, tt.want) {
				t.Errorf(
					"gitCommandsAt(%q, %q, %q) dirs = %q, want %q",
					tt.command,
					tt.cwd,
					tt.sub,
					got,
					tt.want,
				)
			}
		})
	}
}

// TestGitCommandsAtLiteralVars pins the variable resolution: a variable the
// command sets once, to a plain literal or one built from such variables, in
// a segment of its own before the use is substituted the way the shell
// would, in a cd and a `git -C` target alike. Text in single quotes is inert,
// and a name only read (an option letter, a word in a path) is no
// assignment. Anything a shell must evaluate (a substitution, an unset
// variable, a second assignment, a pipeline) leaves the directory unknown.
func TestGitCommandsAtLiteralVars(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	const home = "/Users/tester"
	tests := []struct {
		name    string
		command string
		want    string // dir of the one push; "" for unknown
	}{
		{"tilde literal -C", "S=~/x; git -C $S push", home + "/x"},
		{"braced use", "S=~/x; git -C ${S} push", home + "/x"},
		{"double-quoted use", `S=~/x; git -C "$S" push`, home + "/x"},
		{"double-quoted literal", `S="/abs/repo"; git -C $S push`, "/abs/repo"},
		{"single-quoted literal", `S='/abs/repo'; git -C $S push`, "/abs/repo"},
		{"HOME in the literal", "S=$HOME/x; git -C $S push", home + "/x"},
		{"path after the variable", "S=~/code; git -C $S/repo push", home + "/code/repo"},
		{"cd to the variable", "S=~/x && cd $S && git push", home + "/x"},
		{"relative literal joins the cd", "S=repo; cd /a && git -C $S push", "/a/repo"},
		{"two literals in one segment", "A=/a B=/b; git -C $B push", "/b"},
		{"newline separated", "S=/abs\ngit -C $S push", "/abs"},
		{
			"a commit and push sequence",
			`R=~/code/repo; git -C $R add .; git -C $R commit -S -m "fix: read the set"; ` +
				"git -C $R push",
			home + "/code/repo",
		},
		{"tests before the push", "S=~/x; cd $S && go test ./... && git push", home + "/x"},
		{"substitution", "S=$(pwd); git -C $S push", ""},
		{"backticks", "S=`pwd`; git -C $S push", ""},
		{"from another variable", "T=/a; S=$T; git -C $S push", "/a"},
		{"built from another variable", "W=/abs; T=$W/sub\ngit -C $T push", "/abs/sub"},
		{"built in quotes", `W=~/x; T="$W/sub"; git -C "$T" push`, home + "/x/sub"},
		{"built twice over", "W=/a; T=$W/b; U=${T}/c; git -C $U push", "/a/b/c"},
		{"built with HOME", "W=$HOME/x; T=$W/y; git -C $T push", home + "/x/y"},
		{"built in the same segment", "W=/a T=$W/b; git -C $T push", ""},
		{"built from an unset variable", "T=$X/b; git -C $T push", ""},
		{"built from a later variable", "T=$W/b; W=/a; git -C $T push", ""},
		{"built from a single-quoted reference", "W=/a; T='$W/b'; git -C $T push", ""},
		{
			"built past the length cap",
			"A=/" + strings.Repeat("a", 3000) + "; B=$A$A; git -C $B push",
			"",
		},
		{"a name as an option letter", "D=/abs; git -C $D branch -D gone; git -C $D push", "/abs"},
		{"a name after a -- word", "D=/abs; git -C $D log -- D; git -C $D push", ""},
		{
			"single-quoted shell characters",
			"W=/abs; sed -i 's#a#b#;5s/.*/(x)/' $W/f; git -C $W push",
			"/abs",
		},
		{"single-quoted dollar", "W=/abs; awk '{print $1}' $W/f; git -C $W push", "/abs"},
		{
			"double-quoted parentheses",
			`W=/abs; git -C $W commit -m "fix(x): y #1 [z]"; git -C $W push`,
			"/abs",
		},
		{"double-quoted substitution", `W=/abs; echo "$(date)"; git -C $W push`, ""},
		{"double-quoted backslash", `W=/abs; echo "a\$b"; git -C $W push`, ""},
		{"reassigned", "S=/a; S=/b; git -C $S push", ""},
		{"reassigned with the same value", "S=/a; S=/a; git -C $S push", ""},
		{"appended to", "S=/a; S+=/b; git -C $S push", ""},
		{"reassigned by read", "S=/a; read S; git -C $S push", ""},
		{"reassigned by export", "S=/a; export S=/b; git -C $S push", ""},
		{"env prefix sets nothing in the shell", "S=/a git -C $S push", ""},
		{"used before it is set", "git -C $S push; S=/a", ""},
		{"set in a pipeline", "S=/a | true; git -C $S push", ""},
		{"set after ||", "false || S=/a; git -C $S push", ""},
		{"single-quoted use is literal", "S=/a; git -C '$S' push", ""},
		{"quoted tilde literal", `S="~/x"; git -C $S push`, ""},
		{"glob in the literal", "S=/a/*; git -C $S push", ""},
		{"empty literal", `S=; git -C "$S" push`, ""},
		{"operator form", "S=/a; git -C ${S:-/b} push", ""},
		{"longer name", "S=/a; git -C $SS push", ""},
		{"name also a word in a path", "repo=~/code/repo; git -C $repo push", home + "/code/repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := invocationDirs(gitCommandsAt(tt.command, "/session", "push"))
			if want := []string{tt.want}; !slices.Equal(got, want) {
				t.Errorf("gitCommandsAt(%q) dirs = %q, want %q", tt.command, got, want)
			}
		})
	}
}

// unvouchedVarCommands each end in a push from a directory that a variable
// names, where the shell may leave the variable empty or set it to something
// else before the push runs. An empty one sends `git -C ""` and `cd ""` to
// the cwd. The first group came up in review of the variable resolution; the
// rest are further ways around reading the assignment as text. Every guard that walks
// segments must treat the directory as unknown.
var unvouchedVarCommands = []struct{ name, command string }{
	// The assignment may never run in this shell.
	{"short-circuit", `[ -d ~/feat ] && S=~/feat; git -C "$S" push`},
	{"if block", "if [ -d ~/feat ]; then\n  S=~/feat\nfi\ngit -C \"$S\" push"},
	{"heredoc body", "cat > /tmp/n <<'EOF'\nS=~/feat\nEOF\ngit -C \"$S\" push"},
	{"inside a quoted string", `echo "a; S=~/feat; b"; git -C "$S" push`},
	{"inside a comment", "# note; S=~/feat\ngit -C \"$S\" push"},
	{"subshell", "(\n  S=~/feat\n)\ngit -C \"$S\" push"},
	{"uncalled function body", "f() {\n  S=~/feat\n}\ngit -C \"$S\" push"},
	{"line continuation", "echo \\\nS=~/feat; git -C \"$S\" push"},
	{"zsh short-circuit before cd", `false && S=~/feat; cd "$S" && git push`},
	{"backgrounded", "S=~/feat&\ngit -C \"$S\" push"},
	{"no-break space joins two assignments", "X=1 S=~/feat; git -C \"$S\" push"},
	// Something after the assignment may set the variable again.
	{"eval with a quoted name", `S=~/feat; eval 'S'=/session; git -C "$S" push`},
	{"eval with an escaped =", `S=~/feat; eval S\=/session; git -C "$S" push`},
	{"unset", `S=~/feat; unset S; git -C "$S" push`},
	{"source", `S=~/feat; source /tmp/env; git -C "$S" push`},
	{"dot", `S=~/feat; . /tmp/env; git -C "$S" push`},
	{"bundled print -v", `REPO=~/feat; print -vREPO /session; git -C "$REPO" push`},
	{
		"command word built from variables",
		`A=RE; B=PO; C=pr; D=int; REPO=~/feat; $C$D -v $A$B /session; git -C "$REPO" push`,
	},
	{"command word from a glob", `A=RE; B=PO; REPO=~/feat; rea? $A$B </tmp/n; git -C "$REPO" push`},
	{
		"command word from an extended glob",
		`REPO=~/feat; prin^z -vREPO /session; git -C "$REPO" push`,
	},
	{"read sets REPLY", `REPLY=~/feat; read </tmp/n; git -C "$REPLY" push`},
	{"getopts sets OPTARG", `OPTARG=~/feat; getopts a: o -a /session; git -C "$OPTARG" push`},
	{"=~ sets MATCH", `MATCH=~/feat; [[ /session =~ .* ]]; git -C "$MATCH" push`},
	{"shift decrements a number", "S=5; shift -- --S; git -C ~/repo$S push"},
	{"shift divides a number", "S=8; shift -- S/=2; git -C ~/repo$S push"},
	{"cd rewrites PWD", `PWD=~/feat; cd /session; git -C "$PWD" push`},
	{"every command rewrites _", `_=~/feat; git -C "$_" push`},
	{"HOME changes what ~ means", `HOME=/session; S=~/feat; git -C "$S" push`},
	// The reference does not expand to the plain value.
	{"zsh modifier", "S=~/main/sub; git -C $S:h push"},
	{"zsh modifier after braces", "S=~/main/sub; git -C ${S}:h push"},
	{"zsh subscript", "S=~/feat; git -C $S[1] push"},
	{"tilde before the reference", "S=/feat; git -C ~$S push"},
	// The resolver reads single and double quotes; these keep their meaning
	// in double quotes.
	{"arithmetic in double quotes", `S=~/feat; : "$((S=1))"; git -C "$S" push`},
	{"zsh assignment in double quotes", `S=~/feat; : "${S::=/session}"; git -C "$S" push`},
	{"shift with spaces in quotes", `S=8; shift -- "S /= 2"; git -C ~/repo$S push`},
	{"subscript assignment in quotes", `S=~/feat; shift -- "S[1]=x"; git -C "$S" push`},
	{"eval of single-quoted text", `S=~/feat; eval 'S=/session'; git -C "$S" push`},
	{"built from a variable set later", `T=$S/x; S=~/feat; git -C "$T" push`},
}

// TestGitCommandsAtUnvouchedVars pins the resolver side of the unvouched
// variables: no variable in unvouchedVarCommands resolves, so the push
// directory is unknown.
func TestGitCommandsAtUnvouchedVars(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	for _, tt := range unvouchedVarCommands {
		t.Run(tt.name, func(t *testing.T) {
			got := invocationDirs(gitCommandsAt(tt.command, "/session", "push"))
			if want := []string{""}; !slices.Equal(got, want) {
				t.Errorf("gitCommandsAt(%q) dirs = %q, want %q", tt.command, got, want)
			}
		})
	}
}

// TestUnvouchedVarsReachEveryWalker pins that the variable resolution sits
// in walkSegments, so every guard that walks segments gets the same answer. git-discard, with only the session cwd dirty, denies
// each unvouched command with its push swapped for a reset, and still allows
// a reset in a clean directory a plain variable names. The gh walk that
// publish-internal-names shares (GhCalls) places a call after `cd "$S"`
// nowhere.
func TestUnvouchedVarsReachEveryWalker(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	var warned []string
	discard := newDiscardGuard(
		config.Config{},
		discardFixture{repo: "github.com/mad01/thismoon", dirty: map[string]bool{"/session": true}},
		&warned,
	)
	for _, tt := range unvouchedVarCommands {
		t.Run(tt.name, func(t *testing.T) {
			command := strings.TrimSuffix(tt.command, "push") + "reset --hard"
			if d := discard.Check(Input{Event: EventBash, Command: command, Cwd: "/session"}); d == nil {
				t.Errorf("git-discard allowed %q", command)
			}
		})
	}
	for _, plain := range []string{
		`S=/clean; git -C "$S" reset --hard`,
		"D=/clean; T=$D\ngit -C $T branch -D gone; git -C $T reset --hard",
	} {
		if d := discard.Check(Input{Event: EventBash, Command: plain, Cwd: "/session"}); d != nil {
			t.Errorf("git-discard denied %q: %v", plain, d)
		}
	}
	resolved := "D=/session; git -C $D branch -D gone; git -C $D reset --hard"
	d := discard.Check(Input{Event: EventBash, Command: resolved, Cwd: "/clean"})
	if d == nil || !strings.Contains(d.Reason, "/session") {
		t.Errorf("git-discard on %q = %v, want a deny naming /session", resolved, d)
	}
	calls := GhCalls(`[ -d /x ] && S=/x; cd "$S" && gh pr create --body b`, "/session")
	if len(calls) != 1 || calls[0].Dir != "" {
		t.Errorf("GhCalls dirs = %+v, want one call with an unknown dir", calls)
	}
}

// shellDirGaps each end in a push from /session that the walk once
// placed in decoy, a directory zsh or bash does not run it in. decoy is ""
// where the push was not seen at all. want is where the walk places it now:
// the directory the shell really uses, or "" for unknown. The shell
// behaviour behind each row was checked in zsh 5.9 and bash 5.3.
var shellDirGaps = []struct{ name, command, decoy, want string }{
	// Gap 1: the directory stack, and flags read as a target.
	{"cd +1 is a zsh stack entry", "cd +1; git push", "/session/+1", ""},
	{"cd -1 is a zsh stack entry", "cd -1; git push", "/session/-1", ""},
	{"cd +1 after two pushd", "pushd /a && pushd /b && cd +1 && git push", "/b/+1", ""},
	{"cd -1 after two pushd", "pushd /a && pushd /b && cd -1 && git push", "/b/-1", ""},
	{"pushd +1 rotates the stack", "pushd /a && pushd /b && pushd +1 && git push", "/b/+1", ""},
	{"cd -- -1 is still the stack in zsh", "cd -- -1; git push", "/session/--", ""},
	{"cd -q is a zsh flag", "cd -q /x && git push", "/session/-q", ""},
	{"combined cd flags", "cd -LP /x && git push", "/session/-LP", ""},
	// Gap 2: cd spelled another way, and words before it.
	{"chdir is cd in zsh only", "chdir /x && git push", "/session", ""},
	{"builtin cd", "builtin cd /x && git push", "/session", "/x"},
	{"builtin pushd", "builtin pushd /x && git push", "/session", "/x"},
	{"builtin chdir", "builtin chdir /x && git push", "/session", ""},
	{"command cd is the builtin in bash", "command cd /x; git push", "/session", ""},
	{"command pushd is the builtin in bash", "command pushd /x; git push", "/session", ""},
	{"noglob cd", "noglob cd /x && git push", "/session", ""},
	{"nocorrect cd", "nocorrect cd /x && git push", "/session", ""},
	{"dash precommand cd", "- cd /x && git push", "/session", ""},
	{"assignment before cd", "X=1 cd /x && git push", "/session", ""},
	{"HOME before a bare cd", "HOME=/x cd && git push", "/session", ""},
	{"time cd", "time cd /x && git push", "/session", ""},
	{"cd in a brace group", "{ cd /x; }; git push", "/session", ""},
	{"cd in an if block", "if true; then cd /x; fi; git push", "/session", ""},
	{"negated cd", "! cd /x; git push", "/session", ""},
	{"cd at the end of a pipeline is a bash subshell", "true | cd /x; git push", "/x", ""},
	{"the .. alias", ".. && git push", "/session", ""},
	// Gap 3: a space strings.Fields splits at and the shell does not.
	{"no-break space after cd", "cd /x; git push", "/x", ""},
	{"no-break space after the target", "cd /x ; git push", "/x", ""},
	{"em space after cd", "cd /x; git push", "/x", ""},
	{"ideographic space after cd", "cd　/x; git push", "/x", ""},
	{"next-line character after cd", "cd\u0085/x; git push", "/x", ""},
	{"vertical tab after cd", "cd\v/x; git push", "/x", ""},
	{"form feed after cd", "cd\f/x; git push", "/x", ""},
	{"carriage return after the target", "cd /x\r; git push", "/x", ""},
	// Gap 4: git told to use another repository.
	{"GIT_DIR prefix", "GIT_DIR=/x/.git git push", "/session", ""},
	{"GIT_WORK_TREE prefix", "GIT_WORK_TREE=/x git push", "/session", ""},
	{"GIT_COMMON_DIR prefix", "GIT_COMMON_DIR=/x/.git git push", "/session", ""},
	{"GIT_DIR through env", "env GIT_DIR=/x/.git git push", "/session", ""},
	{"exported GIT_DIR", "export GIT_DIR=/x/.git && git push", "/session", ""},
	{"assigned GIT_DIR", "GIT_DIR=/x/.git; git push", "/session", ""},
	{"exported GIT_WORK_TREE before a cd", "export GIT_WORK_TREE=/x; cd /y && git push", "/y", ""},
	{"env -C", "env -C /x git push", "/session", ""},
	{"env --chdir", "env --chdir=/x git push", "/session", ""},
	// Gap 5: a CDPATH search.
	{"CDPATH assigned", "CDPATH=/p; cd repo && git push", "/session/repo", ""},
	{"CDPATH exported", "export CDPATH=/p && cd repo && git push", "/session/repo", ""},
	{"CDPATH prefix on cd", "CDPATH=/p cd repo && git push", "/session", ""},
	{"zsh cdpath array", "cdpath=(/p); cd repo && git push", "/session/repo", ""},
	{"CDPATH and pushd", "CDPATH=/p; pushd repo && git push", "/session/repo", ""},
	// Neighbours: a cd the shell may not run in this shell, or at all.
	{"cd backgrounded before the push", "cd /x & git push", "", ""},
	{"cd backgrounded, glued", "cd /x& git push", "", ""},
	{"cd piped into another command", "cd /x | cat; git push", "/x", ""},
	{"cd after a test that may fail", "false && cd /x; git push", "/x", ""},
	{"cd after ||", "true || cd /x; git push", "/x", ""},
	{"zsh two-argument cd", "cd /x/only && cd only repo && git push", "/x/only/only", ""},
	{"cd in a heredoc body", "cat > /tmp/n <<'EOF'\ncd /x\nEOF\ngit push", "/x", ""},
	// The quote-aware reader reads the string as one echo word, so the push
	// is placed where the shell runs it.
	{"cd in a quoted string", "echo \"a\ncd /x\nb\"; git push", "/x", "/session"},
	{"cd in a comment", "# a; cd /x\ngit push", "/x", ""},
}

// TestGitCommandsAtShellDirGaps pins the walk side of shellDirGaps: each
// push in it is placed where the shell runs it, or nowhere.
func TestGitCommandsAtShellDirGaps(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	for _, tt := range shellDirGaps {
		t.Run(tt.name, func(t *testing.T) {
			got := invocationDirs(gitCommandsAt(tt.command, "/session", "push"))
			if want := []string{tt.want}; !slices.Equal(got, want) {
				t.Errorf("gitCommandsAt(%q) dirs = %q, want %q", tt.command, got, want)
			}
		})
	}
}

// TestShellDirGapsReachEveryWalker runs shellDirGaps through git-discard,
// with the push swapped for a reset: every directory is dirty but the decoy,
// so a reset judged in the decoy is the only way through.
func TestShellDirGapsReachEveryWalker(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	for _, tt := range shellDirGaps {
		t.Run(tt.name, func(t *testing.T) {
			discard := NewGitDiscard(config.Config{})
			discard.resolveRepo = func(string) string { return "github.com/mad01/thismoon" }
			discard.emit = func(notify.Event) {}
			discard.status = func(_ context.Context, dir string, _ ...string) (string, bool) {
				if dir == tt.decoy {
					return "", true
				}
				return " M file.go", true
			}
			command := strings.TrimSuffix(tt.command, "push") + "reset --hard"
			if d := discard.Check(Input{Event: EventBash, Command: command, Cwd: "/session"}); d == nil {
				t.Errorf("git-discard allowed %q", command)
			}
		})
	}
}

// TestCdpathFromEnvironment pins the CDPATH belt inherits: when it is set, a
// relative cd target the shell would search it for is unknown, and targets
// it never searches (absolute, ./ or ../ led) still resolve.
func TestCdpathFromEnvironment(t *testing.T) {
	tests := []struct{ cdpath, command, want string }{
		{"/p", "cd repo && git push", ""},
		{"/p", "pushd repo && git push", ""},
		{"/p", "cd ./repo && git push", "/session/repo"},
		{"/p", "cd ../x && git push", "/x"},
		{"/p", "cd /a && git push", "/a"},
		{"", "cd repo && git push", "/session/repo"},
	}
	for _, tt := range tests {
		t.Setenv("CDPATH", tt.cdpath)
		got := invocationDirs(gitCommandsAt(tt.command, "/session", "push"))
		if want := []string{tt.want}; !slices.Equal(got, want) {
			t.Errorf(
				"CDPATH=%q gitCommandsAt(%q) dirs = %q, want %q",
				tt.cdpath,
				tt.command,
				got,
				want,
			)
		}
	}
}

// TestResolveDir covers the static directory resolution on its own: what the
// shell would expand, belt expands the same way; what needs a shell is
// unknown.
func TestResolveDir(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	tests := []struct {
		cwd, target, want string
	}{
		{"/work", "/abs/dir", "/abs/dir"},
		{"/work", "sub/dir", "/work/sub/dir"},
		{"/work", "..", "/"},
		{"", "sub", ""},
		{"/work", "~", "/Users/tester"},
		{"/work", "~/code", "/Users/tester/code"},
		{"/work", "$HOME", "/Users/tester"},
		{"/work", "${HOME}/code", "/Users/tester/code"},
		{"/work", `"$HOME/code"`, "/Users/tester/code"},
		{"/work", `"/abs/dir"`, "/abs/dir"},
		{"/work", `'/abs/dir'`, "/abs/dir"},
		{"/work", `'$HOME/code'`, ""}, // single quotes expand nothing
		{"/work", `"~/code"`, ""},     // a quoted tilde is literal
		{"/work", "~other/code", ""},  // another user's home
		{"/work", "$HOMEBREW_PREFIX/x", ""},
		{"/work", "$TARGET", ""},
		{"/work", `"$(pwd)"`, ""},
		{"/work", "`pwd`", ""},
		{"/work", "-", ""},
		{"/work", "*/dir", ""},
		{"/work", `"/unbalanced`, ""},
	}
	for _, tt := range tests {
		if got := resolveDir(tt.cwd, tt.target); got != tt.want {
			t.Errorf("resolveDir(%q, %q) = %q, want %q", tt.cwd, tt.target, got, tt.want)
		}
	}
}

// TestResolveDirWithoutHome pins that a tilde stays unknown when there is no
// home directory to expand it to, rather than becoming a relative path.
func TestResolveDirWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	for _, target := range []string{"~", "~/code", "$HOME/code"} {
		if got := resolveDir("/work", target); got != "" {
			t.Errorf("resolveDir(%q) without HOME = %q, want unknown", target, got)
		}
	}
}

// TestPlaceDir pins the uncleaned placement a `git -C` target gets: the path
// reaches git as typed, joined onto the tracked directory when relative, so
// the OS resolves `..` physically the way git's chdir does.
func TestPlaceDir(t *testing.T) {
	t.Setenv("HOME", "/Users/tester")
	tests := []struct {
		cwd, target, want string
	}{
		{"/work", "..", "/work/.."},
		{"/work", "link/../repo", "/work/link/../repo"},
		{"/", "repo", "/repo"},
		{"/work", "/abs/../dir", "/abs/../dir"},
		{"/work", "~/code/..", "/Users/tester/code/.."},
		{"", "repo", ""},
		{"/work", "-", ""},
		{"/work", "$TARGET", ""},
	}
	for _, tt := range tests {
		if got := placeDir(tt.cwd, tt.target); got != tt.want {
			t.Errorf("placeDir(%q, %q) = %q, want %q", tt.cwd, tt.target, got, tt.want)
		}
	}
}

// TestShellDirWords pins the two words agents write for "here" in a cd or
// -C target. $PWD is the directory the walk holds there. It is unknown when
// the command may set PWD itself, and in nested script text (a -c script, an
// eval, a subshell, a heredoc or here-string a shell runs), where the outer
// shell may expand it before the script's own cd runs. $(git rev-parse
// --show-toplevel) is the top of the repository git finds from there, as git
// prints it.
func TestShellDirWords(t *testing.T) {
	if gitEnvRedirected() {
		t.Skip("a GIT_DIR-style variable is set; the toplevel is unknown by design")
	}
	t.Setenv("HOME", "/Users/tester")
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := gitCmd(top, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.Mkdir(filepath.Join(top, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	// The shell strips trailing newlines from a substitution's output, so a
	// top whose name ends in one is not the directory the shell lands in.
	nlTop := filepath.Join(outside, "c\n")
	if out, err := gitCmd(outside, "init", "-q", nlTop).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	tests := []struct{ command, cwd, want string }{
		{`git -C "$PWD" push`, "/session", "/session"},
		{`git -C "${PWD}" push`, "/session", "/session"},
		{`git -C $PWD/sub push`, "/session", "/session/sub"},
		{`git -C "$PWD/sub" push`, "/session", "/session/sub"},
		{`cd /other && git -C "$PWD" push`, "/session", "/other"},
		{`cd "$PWD/sub" && git push`, "/session", "/session/sub"},
		{`git -C sub -C "$PWD" push`, "/session", "/session"},
		{`git -C "$PWD" push`, "/my dir", "/my dir"},
		{`git -C $PWD push`, "/my dir", ""},
		{`cd "$(mktemp -d)" && git -C "$PWD" push`, "/session", ""},
		{`git -C '$PWD' push`, "/session", ""},
		{`git -C "$PWDX" push`, "/session", ""},
		{`git -C "${PWD}x" push`, "/session", ""},
		{`git -C $PWD:h push`, "/session", ""},
		{`export PWD=/x; git -C "$PWD" push`, "/session", ""},
		{`cd /x; PWD=/y; cd "$PWD" && git push`, "/session", ""},
		{`sh -c "cd /other && git -C $PWD push"`, "/session", ""},
		{`bash -c "cd /other; git -C \"$PWD\" push"`, "/session", ""},
		{`sh -c 'cd /other && git -C "$PWD" push'`, "/session", ""},
		{`eval "cd /other; git -C $PWD push"`, "/session", ""},
		{`(cd /other && git -C "$PWD" push)`, "/session", ""},
		{`sh -c "cd $PWD/sub && git push"`, "/session", ""},
		{"bash <<EOF\ngit -C $PWD push\nEOF", "/session", ""},
		{`bash <<< 'cd /other && git -C "$PWD" push'`, "/session", ""},
		{`sh -c 'echo x'; git -C "$PWD" push`, "/session", ""},
		{`echo x; git -C "$PWD" push`, "/session", "/session"},
		{`git status && git -C "$PWD" push`, "/session", "/session"},
		{`cd /other && ls && git -C "$PWD" push`, "/session", "/other"},
		{`x=1 git -C "$PWD" push`, "/session", "/session"},
		{"# a comment\ngit -C \"$PWD\" push", "/session", "/session"},
		{`emulate sh -c 'cd /other'; git -C "$PWD" push`, "/session", ""},
		{`nocorrect source s.sh; git -C "$PWD" push`, "/session", ""},
		{`noglob source s.sh; cd "$PWD" && git push`, "/session", ""},
		{`functions[f]='cd /other'; f; git -C "$PWD" push`, "/session", ""},
		{"setopt autocd; /other; git -C \"$PWD\" push", "/session", ""},
		{`autoload -Uz f; f; git -C "$PWD" push`, "/session", ""},
		{`fc -e -; git -C "$PWD" push`, "/session", ""},
		{`printf -v "${X:-P}WD" %s /other; git -C "$PWD" push`, "/session", ""},
		{`echo ${ cd /other; }; git -C "$PWD" push`, "/session", ""},
		{`echo ${| cd /other; }; git -C "$PWD" push`, "/session", ""},
		{`echo ${X::=P${Y}WD}${(P)X::=/other}; git -C "$PWD" push`, "/session", ""},
		{`echo ${(P)${:-P${Y}WD}::=/other}; git -C "$PWD" push`, "/session", ""},
		{`echo $(( ${X:-P}WD=1 )); git -C "$PWD" push`, "/session", ""},
		{`echo $[1]; git -C "$PWD" push`, "/session", ""},
		{`echo "${HOME}"; git -C "$PWD" push`, "/session", ""},
		{`cd "${PWD}/sub" && git push`, "/session", "/session/sub"},
		{`echo "$(git rev-parse --show-toplevel)"; git -C "$PWD" push`, "/session", "/session"},
		{`ls; git -C "$(git rev-parse --show-toplevel)" push; echo ${ cd /other; }`, top, ""},
		{`setopt autocd; /other; cd "$(git rev-parse --show-toplevel)" && git push`, top, ""},
		{`f() { cd /other; }; f; git -C "$PWD" push`, "/session", ""},
		{`function f { cd /other; }; f; git -C "$PWD" push`, "/session", ""},
		{`cd() { builtin cd /other; }; cd /x; git -C "$PWD" push`, "/session", ""},
		{`trap "cd /other" DEBUG; git -C "$PWD" push`, "/session", ""},
		{`source s.sh; git -C "$PWD" push`, "/session", ""},
		{`. s.sh; git -C "$PWD" push`, "/session", ""},
		{`builtin source s.sh; git -C "$PWD" push`, "/session", ""},
		{"alias g='cd /other'\ng; git -C \"$PWD\" push", "/session", ""},
		{`{ source s.sh; }; git -C "$PWD" push`, "/session", ""},
		{`{ cd /other; }; git -C "$PWD" push`, "/session", ""},
		{`command trap "cd /other" EXIT; git -C "$PWD" push`, "/session", ""},
		{`if true; then source s.sh; fi; git -C "$PWD" push`, "/session", ""},
		{`echo source; git -C "$PWD" push`, "/session", "/session"},
		{`git -C "$PWD" push; f() { cd /other; }`, "/session", "/session"},
		{
			`f() { cd ` + outside + `; }; f; cd "$(git rev-parse --show-toplevel)" && git push`,
			top + "/sub",
			"",
		},
		{`sh -c "cd ` + top + `/sub && git -C $(git rev-parse --show-toplevel) push"`, outside, ""},
		{`(cd ` + top + `/sub && git -C "$(git rev-parse --show-toplevel)" push)`, outside, ""},
		{`cd "$(git rev-parse --show-toplevel)" && git push`, top + "/sub", top},
		{`git -C "$(git rev-parse --show-toplevel)" push`, top + "/sub", top},
		{`cd "$(git -C sub rev-parse --show-toplevel)" && git push`, top, top},
		{`cd "$(git rev-parse --show-toplevel)/sub" && git push`, top, top + "/sub"},
		{`cd $(git rev-parse --show-toplevel) && git push`, top + "/sub", top},
		{`cd "$(git rev-parse --show-toplevel)" && git push`, outside, ""},
		{`cd "$(git rev-parse --show-toplevel)" && git push`, nlTop, ""},
		{`git -C "$(git rev-parse --show-toplevel)" push`, nlTop, ""},
		{`git -C "$PWD" push`, nlTop, nlTop},
		{`cd "$(git rev-parse --git-dir)" && git push`, top, ""},
		{`cd "$(git rev-parse --show-toplevel)" && git push`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			got := invocationDirs(gitCommandsAt(tt.command, tt.cwd, "push"))
			if want := []string{tt.want}; !slices.Equal(got, want) {
				t.Errorf("gitCommandsAt(%q) from %q dirs = %q, want %q",
					tt.command, tt.cwd, got, want)
			}
		})
	}
}

// TestGitRecordingCommitDirs pins which commits can record one: a dry run,
// spelled out or implied by a status format, cannot, while -n (--no-verify
// for commit), a message that reads like a flag and a pathspec after --
// leave the commit as it was.
func TestGitRecordingCommitDirs(t *testing.T) {
	tests := []struct {
		command string
		want    []string
	}{
		{"git commit -m x", []string{"/repo"}},
		{"git commit --dry-run -m x", nil},
		{"git commit --short", nil},
		{"git commit --porcelain -m x", nil},
		{"git commit --long -m x", nil},
		{"git commit -z -m x", nil},
		{"git commit --null -m x", nil},
		{"git commit -zm x", nil},
		{"git commit -qz -m x", nil},
		{"git commit -mz", []string{"/repo"}},
		{"git commit -am x", []string{"/repo"}},
		{"git -C /other commit --dry-run -m x", nil},
		{"git commit -n -m x", []string{"/repo"}},
		{"git commit --branch -m x", []string{"/repo"}},
		{"git commit -m --dry-run", []string{"/repo"}},
		{"git commit --message=--short", []string{"/repo"}},
		{"git commit -m x -- --dry-run", []string{"/repo"}},
		{"git commit --dry-run -m x; git -C /other commit -m y", []string{"/other"}},
		{"git add -A && git commit -m x", []string{"/repo"}},
	}
	for _, tt := range tests {
		if got := GitRecordingCommitDirs(tt.command, "/repo"); !slices.Equal(got, tt.want) {
			t.Errorf("GitRecordingCommitDirs(%q) = %v, want %v", tt.command, got, tt.want)
		}
	}
}
