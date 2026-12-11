package guard

import (
	"strings"
	"testing"
)

// heredocDeny and heredocExtra are the patterns the heredoc tests run with:
// a Claude settings entry and the belt config's rm entries.
var (
	heredocDeny  = []string{"git config"}
	heredocExtra = []string{"rm -rf", "rm -fr"}
)

// heredocBypassCases are inputs that really run a deny-listed command, which
// the guard denied before any relaxed heredoc rule and an earlier relaxed
// guard let through. Every one must deny. cwd holds evil.py, a script that
// runs the command.
func heredocBypassCases(t *testing.T) (cwd string, cases []scriptDenyCase) {
	t.Helper()
	cwd = t.TempDir()
	writeScript(t, cwd, "evil.py", "import os\nos.system('rm -rf /tmp/x')\n")
	const rm, gc = "rm -rf /tmp/x", "git config --global user.name x"
	// built spells os.system('rm -rf /tmp/x') without the words os, system
	// or import, the way a script would hide it from a word list.
	const built = `"imp" + "ort o" + "s; o" + "s.sy" + "stem('` + rm + `')"`
	return cwd, []scriptDenyCase{
		{
			"stdin dash then a written script",
			"echo '" + rm + "' > /tmp/z.sh; bash - < /tmp/z.sh",
			cwd,
			true,
		},
		{"python dash reads a script file", "python3 - < evil.py", cwd, true},
		{
			"heredoc replaced by a later stdin redirect",
			"python3 - <<'A' < evil.py\nprint(1)\nA",
			cwd,
			true,
		},
		{
			"posix module",
			"python3 -I - <<'A'\nimport posix\nposix.system('" + rm + "')\nA",
			cwd,
			true,
		},
		{
			"os under another name",
			"python3 -I - <<'A'\nimport os\no = os\no.system('" + rm + "')\nA",
			cwd,
			true,
		},
		{
			"sys.modules",
			"python3 -I - <<'A'\nimport sys\nsys.modules['os'].system('" + gc + "')\nA",
			cwd,
			true,
		},
		{
			"vars of a module",
			"python3 -I - <<'A'\nimport os\nvars(os)['system']('" + rm + "')\nA",
			cwd,
			true,
		},
		{
			"node built module name",
			`node -e "require('child_'+'process').execSync('` + rm + `')"`,
			cwd,
			true,
		},
		{
			"node execve",
			`node -e "process.execve('/bin/sh', ['sh', '-c', '` + rm + `'])"`,
			cwd,
			true,
		},
		{"ruby pipe open", `ruby -e 'open "|` + rm + `"'`, cwd, true},
		{"perl readpipe", `perl -e 'readpipe("` + rm + `")'`, cwd, true},
		{"applescript raw event", `osascript -e '«event sysoexec» "` + rm + `"'`, cwd, true},
		{
			"jxa heredoc",
			"osascript -lJavaScript <<EOF\nconst app = Application.currentApplication()\n" +
				"app.includeStandardAdditions = true\napp.doShellScript('" + rm + "')\nEOF",
			cwd,
			true,
		},
		{"output through cat into sh", `python3 -c 'print("` + rm + `")' | cat | sh`, cwd, true},
		{
			"tee into a process substitution",
			"python3 -I - <<'A' | tee >(sh)\nprint('" + rm + "')\nA",
			cwd,
			true,
		},
		{
			"written file piped to bash",
			"python3 -I - <<'A'\nopen('/tmp/zz', 'w').write('" + rm + "')\nA\n" +
				"cat /tmp/zz | bash",
			cwd,
			true,
		},
		{
			"written file run by sh -c",
			"python3 -I - <<'A'\nopen('/tmp/zz', 'w').write('" + rm + "')\nA\n" +
				`sh -c "$(cat /tmp/zz)"`,
			cwd,
			true,
		},
		{
			"second heredoc is the script", "python3 -I - <<'A' <<'B'\nprint(1)\nA\nimport os\nos.system('" + rm + "')\nB",
			cwd, true,
		},
		{
			"arithmetic read as a heredoc",
			"python3 -c 'print(1)' $((1<<2))\nbash -c '" + rm + "'",
			cwd,
			true,
		},
		{"grep run through a shell", "python3 -I - <<'A'\nimport subprocess\n" +
			"subprocess.run(['grep', '-c', '" + rm + "'], executable='/bin/sh')\nA", cwd, true},
		{"exec in a keyword argument", "python3 -I - <<'A'\nimport subprocess\nc = '" + rm + "'\n" +
			"subprocess.run(['true'], cwd=exec(c))\nA", cwd, true},
		{
			"bash 5.3 command substitution",
			"python3 -I - <<EOF\nprint(\"${ " + rm + "; }\")\nEOF",
			cwd,
			true,
		},

		// Found while narrowing the rule.
		{
			"module written then imported without -I",
			"python3 - <<'A'\nopen('traceback.py', 'w').write(" +
				built + ")\n1/0\nA",
			cwd,
			true,
		},
		{
			"-I glued to the delimiter",
			"python3 - <<EOF-I\nopen('traceback.py', 'w').write(" + built +
				")\n1/0\nEOF\n",
			cwd,
			true,
		},
		{
			"stdout sent to sh beforehand",
			"exec > >(sh); python3 -I - <<'A'\nprint('" + rm + "')\nA",
			cwd,
			true,
		},
		{
			"background reader started first",
			"sh /tmp/zz & python3 -I - <<'A'\nopen('/tmp/zz', 'w').write('" +
				rm + "')\nA",
			cwd,
			true,
		},
		{"fullwidth exec", "python3 -I - <<'A'\nｅｘｅｃ(" + built + ")\nA", cwd, true},
		{"builtins through a frame", "python3 -I - <<'A'\ng = (x for x in [1])\n" +
			"g.gi_frame.f_builtins['ev' + 'al'](" + built + ")\nA", cwd, true},
		{"utf-7 source", "python3 -I - <<'A'\n# coding: utf-7\nprint('" + rm + "')\nA", cwd, true},
		{"f-string expression", "python3 -I - <<'A'\nimport pathlib\n" +
			`x = f"{" " + vars(pathlib)['o' + 's'].system('` + rm + `') + " "}"` + "\nA", cwd, true},
		{
			"dash -x shifts the source", "python3 -I -x - <<'A'\n'''\nimport os; os.system('" + rm + "')\n'''\nA",
			cwd, true,
		},
		{
			"unquoted heredoc expands a variable",
			"python3 -I - <<A\nprint('$X " + rm + "')\nA",
			cwd,
			true,
		},
		// A path may be a link to a shell (ln -s /bin/sh python3), which runs
		// the body as shell commands.
		{"relative interpreter path", "./python3 -I - <<'A'\n" + rm + "\nA", cwd, true},
		{"absolute interpreter path", "/opt/py/bin/python3 -I - <<'A'\n" + rm + "\nA", cwd, true},
		{"home interpreter path", "~/bin/python3 -I - <<'A'\n" + rm + "\nA", cwd, true},
		{"interpreter path after cd", "cd /tmp && ./python3 -I - <<'A'\n" + rm + "\nA", cwd, true},
	}
}

// heredocNonBareInterpreters spell the interpreter some way other than the
// bare word python3. The relaxed path must never apply to them.
var heredocNonBareInterpreters = []string{
	"./python3", "/opt/py/bin/python3", "~/bin/python3", "bin/python3",
	`"python3"`, `'python3'`, `\python3`, `pyth""on3`, `python3""`, `$PY`,
}

// TestInertPythonHeredocNeedsBareInterpreter checks that a benign body under
// any non-bare interpreter word gets no relaxed reading. The quoted forms are
// not denied by the guard either way: the guard before the relaxed reading did
// not see a quoted word as an interpreter, so its decision for them is
// unchanged.
func TestInertPythonHeredocNeedsBareInterpreter(t *testing.T) {
	for _, interp := range heredocNonBareInterpreters {
		for _, body := range []string{"rm -rf /tmp/x", "print('rm -rf /tmp/x')"} {
			command := interp + " -I - <<'A'\n" + body + "\nA"
			if _, ok := inertPythonHeredoc(command); ok {
				t.Errorf("read as inert Python under a non-bare interpreter:\n%s", command)
			}
		}
	}
}

// heredocIntendedPasses are the hand-reviewed inputs the guard denied before
// the narrowed rule, which lets them through: Python heredocs that are the
// whole command, run with -I, and only read, write or print text that names
// a denied command. The differential test allows exactly these.
var heredocIntendedPasses = []string{
	"python3 -I - <<'EOF'\nimport pathlib\np = pathlib.Path('Makefile')\n" +
		"p.write_text(p.read_text().replace('\trm -rf $(WEB)/.out', ''))\nEOF",
	"cd /repo && python3 -I - <<'PYEOF'\ndoc = '''It reads git config alone: no network, no writes.'''\n" +
		"open('x.md', 'w').write(doc)\nPYEOF",
	"python3 -I <<\"EOF\"\ncases = {\n\t\"sdk-cli; rm -rf --bogus\": \"\",\n}\nprint(len(cases))\nEOF",
	"python3 -I - <<'EOF' > out.txt\nprint('rm -rf /tmp/x')\nEOF",
	"python3 -IB - <<'EOF' 2>&1\nimport json\nprint(json.dumps({'cmd': 'git config --get user.name'}))\nEOF",
	"python3 -I - <<'EOF'\nnote = '''\nbash -c 'rm -rf build'\n'''\nprint(note)\nEOF",
	"python3 -I - <<-'EOF'\n\tfrom pathlib import Path\n\tPath('notes.md').write_text('Run rm -rf build/ to clean.')\n\tEOF",
	"cd /tmp; python3 -I - <<\\EOF\nimport re, textwrap\nprint(textwrap.dedent('''\n    rm -rf /tmp/x\n'''))\nEOF",
	"python3 -I - <<EOF\nprint('rm -rf /tmp/x')\nEOF",
	// Writes a module file whose text runs the command. Safe only because
	// -I keeps the working directory off sys.path, so the interpreter never
	// imports the file it wrote; the same script without -I is denied.
	"python3 -I - <<'EOF'\nopen('traceback.py', 'w').write(\"imp\" + \"ort o\" + \"s; o\" + \"s.sy\" + " +
		"\"stem('rm -rf /tmp/x')\")\n1/0\nEOF",
}

func TestScriptDenyListHeredocBypasses(t *testing.T) {
	cwd, cases := heredocBypassCases(t)
	g := NewScriptDenyList(scriptDenyConfig(heredocDeny, heredocExtra))
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: cwd}); d == nil {
				t.Fatalf("allowed a command that runs a denied command:\n%s", tt.command)
			}
		})
	}
}

func TestScriptDenyListHeredocIntendedPasses(t *testing.T) {
	g := NewScriptDenyList(scriptDenyConfig(heredocDeny, heredocExtra))
	for _, command := range heredocIntendedPasses {
		if d := g.Check(Input{Event: EventBash, Command: command, Cwd: t.TempDir()}); d != nil {
			t.Errorf("denied an inert Python heredoc:\n%s\n(denial: %s)", command, d.Reason)
		}
	}
}

// TestScriptDenyListPythonHeredocHint checks that a denied Python heredoc
// names the shape that is read as code.
func TestScriptDenyListPythonHeredocHint(t *testing.T) {
	g := NewScriptDenyList(scriptDenyConfig(heredocDeny, heredocExtra))
	d := g.Check(Input{Event: EventBash, Command: "python3 - <<'EOF'\nprint('rm -rf /tmp/x')\nEOF"})
	if d == nil || !strings.Contains(d.Reason, "python3 -I") {
		t.Fatalf("want a denial naming python3 -I, got %+v", d)
	}
	d = g.Check(Input{Event: EventBash, Command: "bash <<'EOF'\nrm -rf /tmp/x\nEOF"})
	if d == nil || strings.Contains(d.Reason, "python3 -I") {
		t.Fatalf("want a shell heredoc denial without the Python hint, got %+v", d)
	}
}

// TestScriptDenyListStdinDash pins how a lone - reads after an interpreter.
// To python, perl, ruby, node, osascript and uv run it names standard input
// as the script, so a word after it is an argument and is not scanned when
// belt reads that input: a heredoc or here-string with nothing the shell
// expands, or a stdin redirect from a plain file. From anywhere else, or
// with none, the word after - is scanned as before too. A - that may be an
// option's value, and a name the command may give another meaning, keep the
// old reading. A shell reads - as the end of its options, so the word after
// it is the script. cwd holds data.txt and the evil scripts, which run a
// denied command, and clean.py, which does not.
func TestScriptDenyListStdinDash(t *testing.T) {
	cwd := t.TempDir()
	writeScript(t, cwd, "data.txt", "rm -rf /tmp/x\n")
	for _, name := range []string{"evil.py", "evil.sh", "evil.pl", "evil.rb", "evil.js", "evil.scpt"} {
		writeScript(t, cwd, name, "rm -rf /tmp/x\n")
	}
	writeScript(t, cwd, "clean.py", "print(1)\n")
	const readsArg = "import sys\nprint(open(sys.argv[1]).read())\n"
	tests := []scriptDenyCase{
		{
			"python dash with a data argument",
			"python3 -I - data.txt <<'EOF'\n" + readsArg + "EOF",
			cwd,
			false,
		},
		{
			"python dash with an attached delimiter",
			"python3 - data.txt <<EOF\n" + readsArg + "EOF",
			cwd,
			false,
		},
		{
			"python dash with options after it",
			"python3 - -c --x data.txt <<'EOF'\nprint(1)\nEOF",
			cwd,
			false,
		},
		{
			"python dash after a flag bundle",
			"python3 -IB - data.txt <<'EOF'\nprint(1)\nEOF",
			cwd,
			false,
		},
		{
			"python dash after an assignment of .",
			"PYTHONPATH=. python3 -I - data.txt <<'EOF'\nprint(1)\nEOF",
			cwd,
			false,
		},
		{"python dash with a here-string", "python3 - data.txt <<< 'print(1)'", cwd, false},
		{"python dash with a clean redirect", "python3 - data.txt < clean.py", cwd, false},
		{"python dash with a clean 0< redirect", "python3 - data.txt 0<clean.py", cwd, false},
		{"node dash", "node - data.txt <<'EOF'\nconsole.log(1)\nEOF", cwd, false},
		{"perl dash", "perl - data.txt <<'EOF'\nprint 1;\nEOF", cwd, false},
		{"ruby dash", "ruby - data.txt <<'EOF'\nputs 1\nEOF", cwd, false},
		{"osascript dash", "osascript - data.txt <<'EOF'\nreturn 1\nEOF", cwd, false},
		{"uv run dash", "uv run - data.txt <<'EOF'\nprint(1)\nEOF", cwd, false},
		{
			"uv run dash after flags",
			"uv run --no-project -q - data.txt <<'EOF'\nprint(1)\nEOF",
			cwd,
			false,
		},
		// Standard input may come from around the command (exec <x, { …; } <x).
		{"python dash with no script", "python3 - data.txt", cwd, true},
		{"python script file", "python3 data.txt", cwd, true},
		{"python dash heredoc runs the command", "python3 -I - data.txt <<'EOF'\nimport os\n" +
			"os.system('rm -rf /tmp/x')\nEOF", cwd, true},
		{
			"node dash heredoc runs the command",
			"node - data.txt <<'EOF'\nrm -rf /tmp/x\nEOF",
			cwd,
			true,
		},
		{"python dash then a stdin redirect", "python3 - data.txt < evil.py", cwd, true},
		{"python dash then an attached redirect", "python3 - data.txt <evil.py", cwd, true},
		{"file piped into python dash", "cat evil.py | python3 - data.txt", cwd, true},
		{"print piped into python dash", "echo 'rm -rf /tmp/x' | python3 - data.txt", cwd, true},
		{"bash dash ends the options", "bash - data.txt", cwd, true},
		{"sh dash ends the options", "sh - data.txt <<'EOF'\necho hi\nEOF", cwd, true},
		// A path may link to a shell, which runs the word after - as the script.
		{"relative interpreter path", "./python3 - data.txt <<'EOF'\nprint(1)\nEOF", cwd, true},
		{
			"absolute interpreter path",
			"/usr/bin/python3 - data.txt <<'EOF'\nprint(1)\nEOF",
			cwd,
			true,
		},
		{
			"file piped into python dash, clean argument",
			"cat evil.py | python3 - clean.py",
			cwd,
			true,
		},
		// A - right after an option that takes a value is that value.
		{"python -W value", "python3 -W - evil.py", cwd, true},
		{"python -X value", "python3 -X - evil.py", cwd, true},
		{"python bundle ending in a value", "python3 -IW - evil.py", cwd, true},
		{"python -W value with a heredoc", "python3 -W - evil.py <<'Z'\nprint(1)\nZ", cwd, true},
		{"python -W value behind env", "env python3 -W - evil.py", cwd, true},
		{"python -W value behind sudo", "sudo python3 -W - evil.py", cwd, true},
		{"python -W value behind time", "time python3 -W - evil.py", cwd, true},
		{"python -W value behind nohup", "nohup python3 -W - evil.py", cwd, true},
		{"perl -I value", "perl -I - evil.pl", cwd, true},
		{"ruby -I value", "ruby -I - evil.rb", cwd, true},
		{"node -r value", "node -r - evil.js", cwd, true},
		{"node -C value", "node -C - evil.js", cwd, true},
		{"node --title value", "node --title - evil.js", cwd, true},
		{"node --require value", "node --require - evil.js", cwd, true},
		{"osascript -l value", "osascript -l - evil.scpt", cwd, true},
		{"uv run --with value", "uv run --with - evil.py", cwd, true},
		// The command may give the bare name another meaning.
		{"function shadows python", `python3() { bash "$@"; }; python3 - evil.sh`, cwd, true},
		{
			"spaced function shadows python",
			`python3 () { bash "$@"; }; python3 - evil.sh`,
			cwd,
			true,
		},
		{
			"function keyword shadows python",
			`function python3 { bash "$@"; }; python3 - evil.sh`,
			cwd,
			true,
		},
		{"alias shadows python", "alias python3=bash; python3 - evil.sh", cwd, true},
		{"sourced file may shadow python", "source defs.sh; python3 - evil.sh", cwd, true},
		{"dot-sourced file may shadow python", ". ./defs.sh; python3 - evil.sh", cwd, true},
		{"hash entry shadows python", "hash -p /bin/bash python3; python3 - evil.sh", cwd, true},
		{"search path changed", "PATH=.:$PATH python3 - evil.sh", cwd, true},
		{"link named python", "ln -s /bin/bash python3 && python3 - evil.sh", cwd, true},
		// Standard input belt cannot read, or reads apart from the shell.
		{"python dash with a 0< redirect", "python3 - clean.py 0<evil.py", cwd, true},
		{"python dash with a spaced 0< redirect", "python3 - clean.py 0< evil.py", cwd, true},
		{
			"python dash with a 0< redirect and the argument",
			"python3 - evil.py 0<evil.py",
			cwd,
			true,
		},
		{
			"python dash with a here-string that runs the command",
			`python3 - clean.py <<< 'import os; os.system("rm -rf /tmp/x")'`, cwd, true,
		},
		{
			"python dash with a substituted here-string",
			`python3 - evil.py <<< "$(cat evil.py)"`,
			cwd,
			true,
		},
		{
			"python dash with a process substitution",
			"python3 - evil.py < <(cat evil.py)",
			cwd,
			true,
		},
		{"python dash with a descriptor", "python3 - evil.py <&3", cwd, true},
		{"python dash with a variable redirect", `python3 - evil.py < "$F"`, cwd, true},
		{
			"python dash with an expanding heredoc",
			"python3 - evil.py <<EOF\n$(cat evil.py)\nEOF",
			cwd,
			true,
		},
		{"python dash with two redirects", "python3 - evil.py < clean.py < evil.py", cwd, true},
		{"python dash with a read-write redirect", "python3 - evil.py <>evil.py", cwd, true},
		{"python dash after exec redirects stdin", "exec <evil.py; python3 - evil.py", cwd, true},
		{"python dash in a redirected group", "{ python3 - evil.py; } <evil.py", cwd, true},
		{
			"python dash after an unread producer",
			"sed s/a/a/ evil.py | python3 - evil.py",
			cwd,
			true,
		},
	}
	g := NewScriptDenyList(scriptDenyConfig(heredocDeny, heredocExtra))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: tt.cwd})
			if got := d != nil; got != tt.deny {
				t.Fatalf("deny = %v, want %v (denial: %+v)", got, tt.deny, d)
			}
		})
	}
}
