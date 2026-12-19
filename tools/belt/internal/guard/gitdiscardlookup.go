package guard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// commandRead is a step's command as the git call in it reads it
// (gitTokens).
type commandRead struct {
	// tokens are the step's tokens with the words env -S or sudo -s hand on
	// split again, and a command name the shell builds from an expansion
	// replaced by what it names.
	tokens []string
	// at is the index in tokens of the name of the command they run, and
	// word that name as the step wrote it.
	at   int
	word string
	// expanded says the name came from an expansion, and unknown that belt
	// could not tell what it names, so it reads as git (expandedName).
	expanded, unknown bool
	// moved says split text may run more than one command, so not in the
	// step's directory.
	moved bool
}

// gitTokens returns a step's tokens as the git call in them reads them, ok
// false when they stand as written. The words env -S or sudo -s hand on as
// text are split again, and the command found past xargs and the wrappers
// (commandTokens). A command name the shell builds from an expansion is
// replaced by what it names, git when belt cannot tell (expandedName):
// `$(command -v git) stash clear`, `"$GIT" reset --hard`, a backtick
// lookup, behind xargs or env too. A shell it names stays a shell only
// when the step hands it a -c script in words belt has not split again,
// which checkStep walks as a named shell's (shellText); one that reads a
// file or standard input reads as git. A name is left as it stands when a
// word of the command already names git (`$SUDO git reset --hard`), which
// the walk reads as it stands. command is the whole command text and env
// the guard's environment.
func gitTokens(tokens []string, command string, env func(string) (string, bool)) (
	commandRead, bool,
) {
	out, at, split, moved := commandTokens(tokens)
	read := commandRead{tokens: out, at: at, moved: moved}
	if at >= len(out) || !strings.ContainsAny(out[at], "$`") ||
		slices.ContainsFunc(out, isGitWord) {
		return read, split
	}
	name, known := expandedName(out[at], command, env)
	read.tokens = slices.Concat(out[:at], name, out[at+1:])
	if shellInterpreters[filepath.Base(name[0])] && (split || inlineScriptAt(read.tokens) < 0) {
		name, known = []string{"git"}, false
		read.tokens = slices.Concat(out[:at], name, out[at+1:])
	}
	read.word, read.expanded, read.unknown = out[at], true, !known
	return read, true
}

// runsShell reports whether read names a shell that an expansion built
// (gitTokens), which then runs the -c script it is handed.
func (read commandRead) runsShell() bool {
	return read.expanded && read.at < len(read.tokens) &&
		shellInterpreters[filepath.Base(read.tokens[read.at])]
}

// shellText returns the command of the step s, with the shell the
// expansion of its name runs written out by name (commandRead.runsShell),
// as text the walk reads as it reads a named shell's, -c script and all.
// The step's words keep their quotes; a step from the token walk, which has
// no words, keeps its tokens, split at spaces as that walk split them.
func shellText(s walkStep, read commandRead) string {
	words := s.tokens
	if len(s.words) == len(s.tokens) {
		words = make([]string, len(s.words))
		for k, w := range s.words {
			words[k] = w.raw
		}
	}
	name := read.tokens[read.at : read.at+len(read.tokens)-len(s.tokens)+1]
	return strings.Join(slices.Concat(words[:read.at], name, words[read.at+1:]), " ")
}

// handsText reports whether the program a step runs at read.at gets text
// it may run: words after its name, or standard input from a pipe, a
// heredoc, a here-string or a file. A name alone with neither runs nothing
// it is handed (`"$(echo ...)"` as a whole command).
func handsText(s walkStep, read commandRead) bool {
	return read.at+1 < len(read.tokens) || len(s.feeder) > 0 || s.pipeText != "" ||
		s.docText != "" || s.stdinRedirected
}

// setsVariables reports whether a step may set variables from text belt
// does not read: a . or source of a file, an eval, or a set -a (set -o
// allexport), which exports what the command sets after it. Every variable
// of a command with such a step anywhere in it may hold any value, so an
// expansion there names no program (expandedName).
func setsVariables(s walkStep) bool {
	at := runAt(s.tokens)
	if s.prose || at >= len(s.tokens) {
		return false
	}
	switch s.tokens[at] {
	case ".", "source", "eval":
		return true
	case "set":
		return slices.ContainsFunc(s.tokens[at+1:], func(w string) bool {
			return allexportFlag.MatchString(w) || w == "allexport"
		})
	}
	return false
}

// allexportFlag matches a set option word that turns on -a, alone or in a
// bundle (`set -ea`).
var allexportFlag = regexp.MustCompile(`^-[A-Za-z]*a[A-Za-z]*$`)

// noVariables is an environment that holds no variable.
func noVariables(string) (string, bool) { return "", false }

// shellTextOps are the characters with which text a wrapper hands a shell
// may run more than one command, or change directory first.
const shellTextOps = ";&|()<>\n`$"

// commandTokens returns tokens with the words a wrapper hands on as text
// (env -S, sudo -s) split again as commandRun splits them, and at, the
// index of the name of the command they run: past the wrappers in front of
// it (unwrapCommand) and past xargs, which runs the command after its
// options (readXargs). split says words were split again, and moved that
// such text holds a shellTextOps character or a cd, so a shell may run it
// elsewhere.
func commandTokens(tokens []string) (out []string, at int, split, moved bool) {
	out = tokens
	for range maxShellNesting {
		rest, kind := unwrapCommand(out[at:])
		at = len(out) - len(rest)
		if kind == runsAsText && len(rest) > 0 {
			text := strings.Join(
				slices.Concat([]string{heldText(out[:at], rest[0])}, rest[1:]),
				" ",
			)
			words := strings.Fields(text)
			moved = moved || strings.ContainsAny(text, shellTextOps) || slices.Contains(words, "cd")
			split = split || !slices.Equal(words, rest)
			out = slices.Concat(out[:at], words)
		}
		if at >= len(out) || !xargsNames[filepath.Base(out[at])] {
			return out, at, split, moved
		}
		at = len(out) - len(readXargs(out[at:]).command)
	}
	return out, at, split, moved
}

// heldText returns the text an option word holds when the nearest wrapper
// in before takes it in the same word (`-Sgit reset`, `--split-string=git
// reset`), and word itself for any other word.
func heldText(before []string, word string) string {
	if !strings.HasPrefix(word, "-") {
		return word
	}
	for _, w := range slices.Backward(before) {
		spec, ok := wrapperOptions[filepath.Base(w)]
		if !ok {
			continue
		}
		if opts, _ := spec.options(word); len(opts) > 0 && opts[len(opts)-1].attached {
			return opts[len(opts)-1].value
		}
		break
	}
	return word
}

// expandedName returns the words a command name the shell builds from an
// expansion runs as, and known false when belt cannot tell, so they are
// git. A lookup (`$(command -v go)`, `$(which go)`, `$(type -p go)`,
// `$(whence -p go)`, the backtick forms) names the program it looks up. A
// word whose last path part holds no expansion (`"$VIRTUAL_ENV/bin/python"`)
// names that part. A plain variable (`$GO`, `"${GO}"`) is its value in env
// when command assigns nothing to it (every mention of it is an expansion),
// as the fields an unquoted expansion splits into; a value that holds git
// past its first word names nothing. Each names a program only when
// namedProgram says so.
func expandedName(word, command string, env func(string) (string, bool)) ([]string, bool) {
	git := []string{"git"}
	if m := lookupWord.FindStringSubmatch(word); m != nil && namedProgram(m[1]) {
		return []string{m[1]}, true
	}
	if base, ok := literalBase(word); ok {
		if namedProgram(base) {
			return []string{base}, true
		}
		return git, false
	}
	m := variableWord.FindStringSubmatch(word)
	if m == nil || !onlyExpanded(command, m[2]) {
		return git, false
	}
	value, ok := env(m[2])
	words := strings.Fields(value)
	if m[1] == `"` {
		words = []string{value}
	}
	switch {
	case !ok || len(words) == 0:
		return git, false
	case isGitWord(words[0]):
		return words, true
	case strings.Contains(value, "git") || !namedProgram(words[0]):
		return git, false
	}
	return words, true
}

// literalBase returns the last path part of a command word that holds an
// expansion only before its last slash (`"$VIRTUAL_ENV/bin/python"`,
// `$(dirname "$0")/tool`), as the shell passes it.
func literalBase(word string) (string, bool) {
	text := unquoteWord(word)
	slash := strings.LastIndex(text, "/")
	if slash < 0 {
		return "", false
	}
	base := text[slash+1:]
	return base, base != "" && !strings.ContainsAny(base, "$`(){}")
}

// namedProgram reports whether a program name an expansion yields is one
// the guard reads by name: git itself, an interpreter (runsScript) or a
// shell, whose script it reads, or a plainProgram. Any other, a wrapper or
// a codeRunners program, may run git with words belt cannot see.
func namedProgram(name string) bool {
	return isGitWord(name) || runsScript(name) || shellInterpreters[filepath.Base(name)] ||
		plainProgram(name)
}

var (
	// variableWord matches a command word that is one plain expansion of a
	// variable, quoted or not; the first group holds the opening quote.
	variableWord = regexp.MustCompile(`^("?)\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?"?$`)
	// lookupWord matches a command word that is one substitution of a
	// lookup of a program by its plain name, which the first group holds.
	lookupWord = regexp.MustCompile("^\"?(?:\\$\\(|`)\\s*(?:command\\s+-v|which|type\\s+-[pP]|" +
		"whence\\s+-p)\\s+([A-Za-z0-9._+-]+)\\s*(?:\\)|`)\"?$")
)

// onlyExpanded reports whether every mention of the variable name in
// command is an expansion of it (`$name`, `${name`), so the command
// assigns it nothing: no `name=`, read, export, for or the like.
func onlyExpanded(command, name string) bool {
	for i := 0; ; {
		k := strings.Index(command[i:], name)
		if k < 0 {
			return true
		}
		k += i
		end := k + len(name)
		whole := (k == 0 || !identByte(command[k-1])) &&
			(end == len(command) || !identByte(command[end]))
		expanded := strings.HasSuffix(command[:k], "$") || strings.HasSuffix(command[:k], "${")
		if whole && !expanded {
			return false
		}
		i = end
	}
}

// identByte reports whether b may stand in a shell variable name.
func identByte(b byte) bool {
	return b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

// codeRunners are programs that run code or a command they are handed,
// beyond the shells, interpreters and wrappers commandTokens and
// runsScript know.
var codeRunners = wordSet("eval exec source . builtin command xargs gxargs")

// plainProgram reports whether a program an expansion names runs no git
// and no command or code it is handed: its name holds no git, and it is no
// shell, interpreter (scriptRunner, runsScript), wrapper (unwrapCommand) or
// codeRunners program.
func plainProgram(name string) bool {
	base := filepath.Base(name)
	if name == "" || strings.Contains(name, "git") || strings.ContainsAny(name, "$`'\"\\ \t") ||
		codeRunners[base] || runsScript(base) {
		return false
	}
	if _, ok := scriptRunner(base); ok {
		return false
	}
	rest, _ := unwrapCommand([]string{name, "x"})
	return len(rest) == 2
}

// lookupCommands print where the shell finds each name they are given and
// run none of them: `which git`, `type -a git`, zsh's `whence` and `where`.
var lookupCommands = wordSet("which type whence where")

// looksUp reports whether a step runs a lookupCommands command as its bare
// first word, so git in it is a name to look up, not a command.
func looksUp(s walkStep) bool {
	return !s.prose && !s.unread && len(s.tokens) > 0 && lookupCommands[s.tokens[0]]
}

// printsOnly reports whether what a lookupCommands call in text prints can
// run nowhere: every command in it is simple (no pipe, heredoc, subshell or
// group, and no redirection but a lookup's quietRedirects) and one that
// runs no text (printsNothingElse). A substitution may stand only in an
// argument of a lookup or a readOnlyCommands command, with text that
// prints only too. Anything else may hand the printed path to a command
// (`$(which git) stash clear`, `which git | xargs ...`, `which git > x.sh`),
// so a lookup there keeps the reading fedOperands gives it. Text deeper
// than maxShellNesting is not read.
func printsOnly(text string, depth int) bool {
	cmds, ok := readShell(text)
	if !ok || depth > maxShellNesting {
		return false
	}
	for _, c := range cmds {
		if !printsNothingElse(text, c, depth) {
			return false
		}
	}
	return true
}

// printsNothingElse reports whether one command of text, at depth, only
// prints: a lookup, a readOnlyCommand, `command -v` or `-V`, git (whose own
// steps the guard judges), cd or pwd, with nothing in front of it, standing
// alone in its pipeline, with no heredoc or subshell, no redirection but a
// lookup's quietRedirects, and substitutions only as printsOnly allows.
func printsNothingElse(text string, c shellCmd, depth int) bool {
	tokens := c.tokens()
	if len(tokens) == 0 || len(c.subshells) > 0 || len(c.docs) > 0 ||
		c.before == jointPipe || c.after == jointPipe {
		return false
	}
	lookup := lookupCommands[tokens[0]]
	if len(c.targets) > 0 && (!lookup || !quietRedirects(c)) {
		return false
	}
	printer := lookup || readOnlyCommand(tokens)
	switch {
	case printer, tokens[0] == "git", tokens[0] == "cd", tokens[0] == "pwd":
	case tokens[0] == "command" && len(tokens) > 1 && (tokens[1] == "-v" || tokens[1] == "-V"):
	default:
		return false
	}
	for k, w := range c.words {
		pieces := w.pieces()
		if len(pieces) > 0 && (k == 0 || !printer) {
			return false
		}
		for _, p := range pieces {
			if !printsOnly(p.code(text), depth+1) {
				return false
			}
		}
	}
	return true
}

// nullWrites are the redirections that send output to their target: >,
// >> and >| for one descriptor, &> and &>> for stdout and stderr both.
var nullWrites = wordSet("> >> >| &> &>>")

// quietRedirects reports whether every redirection of c sends output to
// the literal /dev/null (nullWrites) or copies stderr onto stdout (2>&1) or
// stdout onto stderr (1>&2, >&2), so what c prints reaches no file and no
// command. A file, a variable, a process substitution, a >& to a word and
// any input redirection do not count.
func quietRedirects(c shellCmd) bool {
	if len(c.redirs) != len(c.targets) {
		return false
	}
	for i, r := range c.redirs {
		target, ok := c.targets[i].literal()
		switch {
		case !ok:
			return false
		case nullWrites[r.op] && target == "/dev/null":
		case r.op == ">&" && r.fd == "2" && target == "1":
		case r.op == ">&" && (r.fd == "" || r.fd == "1") && target == "2":
		default:
			return false
		}
	}
	return true
}
