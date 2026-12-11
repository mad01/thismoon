package guard

import (
	"regexp"
	"slices"
	"strings"
)

// This file decides when a lone - after an interpreter names its script on
// standard input, so the words after it are the script's arguments and not
// a script file (parseInterpreterArgs): `python3 -I - data.txt <<'EOF'`
// runs the heredoc and only reads data.txt. A shell reads - as the end of
// its options instead (`bash - x.sh` runs x.sh). Every step fails toward the
// old reading, which scans the word after - as the script: a deny that was
// not needed costs less than a script that ran unread.

// stdinDashOptions holds, per interpreter that reads a lone - as its script
// from standard input, the options it takes with no value, as wrapperSpec
// letters and long names with no ':' marks. A - right after any other
// option may be that option's value (`python3 -W - x.py` runs x.py), so it
// reads as before. The lists come from each tool's own help: python3 -h
// (3.13), perl -h (5.34), ruby --help (4.0), node --help (24), man
// osascript, and uv run --help (0.13), keyed "uv" for uv run. Options that
// change what runs or how standard input is read are left out (python -m,
// ruby --verbose, uv run --module and --script).
var stdinDashOptions = map[string]wrapperSpec{
	"python": {short: "bBdEhiIOPqsSuvVx"},
	"perl":   {short: "acfhnpsStTuUvwWX"},
	"ruby": {
		short: "acdhlnpsSvwy",
		long:  "copyright debug help jit version yjit yydebug zjit",
	},
	"node":      {short: "chiv", long: "check help interactive version"},
	"osascript": {short: "i"},
	"uv": {
		short: "hnqUv",
		long: "active all-extras all-groups all-packages compile-bytecode exact frozen help isolated " +
			"locked managed-python no-binary no-build no-build-isolation no-cache no-config " +
			"no-default-groups no-dev no-editable no-env-file no-index no-managed-python no-progress " +
			"no-project no-python-downloads no-require-build-hashes no-sources no-sync offline " +
			"only-dev quiet refresh reinstall require-build-hashes system-certs upgrade verbose",
	},
}

// dashOptions returns the options an interpreter takes with no value
// (stdinDashOptions), or nil for one that does not read a lone - as its
// script, a shell among them. Python names count by prefix (python3.12).
func dashOptions(name string) *wrapperSpec {
	if pythonName.MatchString(name) {
		name = "python"
	}
	spec, ok := stdinDashOptions[name]
	if !ok {
		return nil
	}
	return &spec
}

// takesNoValue reports whether an option word leaves the word after it
// alone: every option it gives is one the spec lists. A long option with a
// value after =, a bundle with a letter the spec does not list, and any
// word that is not an option do not count.
func (w wrapperSpec) takesNoValue(word string) bool {
	opts, ok := w.options(word)
	return ok && len(opts) > 0
}

// stdinDash returns the options of the interpreter a segment's command word
// names, for parseInterpreterArgs, when belt may read a lone - in args as
// its script on standard input: the word is the interpreter's bare name and
// the command gives that name no other meaning (shadows). read says belt
// also reads what standard input holds (readsStdinScript); when it does
// not, the caller reads the words after - as before as well. dash is nil,
// and the old reading alone applies, for a path or a variable, which may
// name a link to a shell, and for args with no lone -.
func (s scan) stdinDash(i int, word, name string, args []string) (dash *wrapperSpec, read bool) {
	if word != name || !slices.Contains(args, "-") || s.shadows(name) {
		return nil, false
	}
	if dash = dashOptions(name); dash == nil {
		return nil, false
	}
	return dash, s.readsStdinScript(i, word)
}

// lookupChange matches text that may change what a command name runs where
// belt cannot follow: a sourced file or evaluated text (source, ., eval),
// zsh's autoload, the hash table, a function exported through the
// environment (BASH_FUNC_), a startup file a shell reads (BASH_ENV, ENV),
// the search path (PATH, zsh's path array) and env's own search path
// (env -P). It may match text that changes nothing, which only keeps the
// old reading.
var lookupChange = regexp.MustCompile(
	`(?:^|[^\w.-])(?:source|eval|autoload|hash)(?:\s|$)` +
		"|(?:^|[\\n;&|({`'\"]|\\b(?:then|do|else|builtin|command))\\s*\\.\\s" +
		`|BASH_FUNC_|BASH_ENV|(?:^|[^\w.])ENV=|(?:^|[^\w.])(?:PATH|path)(?:\+?=|\[)` +
		`|(?:^|[\s/])env\s(?:[^;&|\n]*\s)?-[A-Za-z]*P`,
)

// shadows reports whether the command may give an interpreter's bare name
// another meaning, such as a shell that runs the word after - as its
// script: an alias or function it defines (shellNames.hides), any other
// place it names the name (a link or copy, a hash entry, zsh's functions
// array, a definition the reader misses), or a lookupChange. It reads the
// raw command, heredoc bodies included, since a body may be a shell's code.
func (s scan) shadows(name string) bool {
	return s.names.hides(name) || lookupChange.MatchString(s.in.Command) ||
		wordCount(s.in.Command, name) > 1
}

// wordCount counts the places text holds word with no name character
// right before or after it: `python3()`, `/usr/bin/python3` and
// `alias python3=` count, `python3.12` and `xpython3` do not.
func wordCount(text, word string) int {
	n := 0
	for from := 0; from < len(text); {
		at := strings.Index(text[from:], word)
		if at < 0 {
			break
		}
		at += from
		end := at + len(word)
		if (at == 0 || !isCommandByte(text[at-1])) &&
			(end == len(text) || !isCommandByte(text[end])) {
			n++
		}
		from = end
	}
	return n
}

// isCommandByte reports whether c may be part of a command name next to
// another: a variable name's character, . or -.
func isCommandByte(c byte) bool {
	return isNameByte(c) || c == '.' || c == '-'
}

// readsStdinScript reports whether belt reads the script a lone - takes
// from standard input in segment i, whose command word is word: the
// command's one stdin redirection is a file named by a plain word, which
// scanTarget reads, or a heredoc or here-string with nothing in it the
// shell expands, which the inline scan reads. Standard input from anywhere
// else may hold anything: a pipe, a descriptor, an expansion (`<<<
// "$(cat x.py)"`, `< <(cat x.py)`), a redirection around the command
// (`exec <x.py`, `{ ...; } <x.py`), or none at all.
func (s scan) readsStdinScript(i int, word string) bool {
	text := s.in.Command[s.segs[i].off:]
	cmds, ok := readShell(text)
	if !ok || len(cmds) == 0 {
		return false
	}
	c := cmds[0]
	if !slices.ContainsFunc(c.words, func(w placedWord) bool { return w.raw == word }) {
		return false
	}
	at, docs := -1, 0
	for j, r := range c.redirs {
		stdin := strings.HasPrefix(r.op, "<") && (r.fd == "" || r.fd == "0")
		switch {
		case stdin && at >= 0:
			return false // the shell reads the last; belt scans the first
		case stdin:
			at = j
		case at < 0 && (r.op == "<<" || r.op == "<<-"):
			docs++ // a heredoc on another descriptor before it comes first in c.docs
		}
	}
	if at < 0 {
		return false
	}
	target := c.targets[at]
	switch c.redirs[at].op {
	case "<":
		v, ok := target.literal()
		return ok && v == target.raw && !strings.ContainsAny(v, unresolvableChars)
	case "<<<":
		_, ok := target.literal()
		return ok
	case "<<", "<<-":
		if docs >= len(c.docs) {
			return false
		}
		doc := c.docs[docs]
		body := text[doc.body.from:doc.body.to]
		return !doc.odd && (doc.quoted || !strings.ContainsAny(body, "$`"))
	}
	return false
}
