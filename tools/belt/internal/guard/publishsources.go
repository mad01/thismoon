package guard

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// The files a publishing call reads are read after the walk of its whole
// command line, since belt reads them before the line runs: another command
// of the line may write one first, or while the call runs (publishLine).

// callFiles are the files one publishing call reads text from, kept until
// the walk has reached every command of the line.
type callFiles struct {
	action string
	repo   string
	step   int    // the call's index in publishLine.steps
	dir    string // where its relative paths resolve; "" when only a shell can tell
	refs   []fileRef
	// prose marks a call in text no shell runs (a comment, a heredoc body):
	// its files are read as written, with nothing of the line around it.
	prose bool
	// stdin is where the call's standard input comes from, read for a file
	// it names as - (stdinOf).
	stdin stdinSource
	// fedBy names the command that runs the call with words of its own added
	// (xargs, find -exec; argumentFeeder), "" for none.
	fedBy string
	// line is the whole command and env its environment variables
	// (lineEnv), for the text a substitution gives standard input.
	line string
	env  map[string]string
}

// stdinKind is where a call's standard input comes from.
type stdinKind int

const (
	stdinOutside stdinKind = iota // the shell around the call: a group's or a loop's redirection
	stdinText                     // a heredoc or a herestring, in the command text
	stdinFile                     // a file redirected into the call
	stdinDup                      // one of the shell's descriptors (<&3)
	stdinPipe                     // the command in front of it in a pipe
)

// stdinSource is a call's standard input: its kind, the file a < names
// and the folder the shell opens it in, or the words of the command in
// front of it in a pipe.
type stdinSource struct {
	kind   stdinKind
	file   sourceWord
	dir    string
	feeder []placedWord
	vars   map[string]string // shellVars of the call's step
	// here is a herestring's word, and doc the heredoc bodies of the step
	// when the one on descriptor 0 has an unquoted delimiter, which the
	// shell expands (stdinText).
	here *placedWord
	doc  string
}

// stdinOf reads where a step's standard input comes from. The last
// redirection of descriptor 0 wins over a pipe, as in the shell. A step the
// token walk read has no redirections belt can place, so its input is
// outside.
func stdinOf(s walkStep, env map[string]string) stdinSource {
	src := stdinSource{dir: s.cwd, vars: shellVars(s, env)}
	if s.before == jointPipe {
		src.kind, src.feeder = stdinPipe, s.feeder
	}
	for i, r := range s.redirs {
		if !strings.HasPrefix(r.op, "<") || r.fd != "" && r.fd != "0" {
			continue
		}
		var target placedWord
		if i < len(s.targetWords) {
			target = s.targetWords[i]
		}
		src.here, src.doc = nil, ""
		switch r.op {
		case "<<<":
			src.kind, src.here = stdinText, &target
		case "<<", "<<-":
			src.kind = stdinText
			if !strings.ContainsAny(target.raw, `'"\`) {
				src.doc = s.docText
			}
		case "<&":
			src.kind = stdinDup
			if t, ok := target.literal(); ok && t == "-" {
				src.kind = stdinText
			}
		default:
			src.kind, src.file = stdinFile, placedSource(target, src.vars)
		}
	}
	return src
}

// argumentFeeders are the commands that run a command with words they add
// from their input or the files they find.
var argumentFeeders = wordSet("xargs gxargs parallel find gfind fd fdfind")

// argumentFeeder names the command among tokens that runs the command
// after it with words of its own, "" for none.
func argumentFeeder(tokens []string) string {
	for _, tok := range tokens {
		if name := filepath.Base(tok); argumentFeeders[name] {
			return name
		}
	}
	return ""
}

// readStdin reads the standard input of a call that names a file as -
// (readStdinSource), each text scanned with its NUL bytes and without them
// (withNULsDropped).
func (rd callReader) readStdin() []publication {
	return withNULsDropped(rd.readStdinSource())
}

// withNULsDropped returns pubs with, for each text that holds a NUL byte,
// the same text with its NUL bytes dropped added: a NUL inside a name
// hides it from the scan, and a reader on the way may drop it.
func withNULsDropped(pubs []publication) []publication {
	out := pubs
	for _, p := range pubs {
		if !p.unread && strings.Contains(p.text, "\x00") {
			p.text = strings.ReplaceAll(p.text, "\x00", "")
			out = append(out, p)
		}
	}
	return out
}

// readStdinSource reads the standard input of a call that names a file as
// -. A heredoc or a herestring is in the command text, which is read
// already. A redirected file is read as a file the call names, in the
// folder the shell opens it in. Of a pipe, belt reads the files a plain cat
// names, the words of a plain echo and the text a printf of literal words
// prints (printfText); any other source denies.
func (rd callReader) readStdinSource() []publication {
	src := rd.cf.stdin
	const where = "standard input"
	switch src.kind {
	case stdinText:
		return rd.readStdinText()
	case stdinFile:
		return rd.in(src.dir).readStdinFile(src.file)
	case stdinDup:
		return rd.unread(where, fileDescriptor, "")
	case stdinPipe:
		if files, ok := plainCat(src.feeder, src.vars); ok {
			var pubs []publication
			for _, f := range files {
				pubs = append(pubs, rd.in(src.dir).readStdinFile(f)...)
			}
			return pubs
		}
		if plainEcho(src.feeder) {
			return nil
		}
		if text, ok := printfText(src.feeder); ok {
			return []publication{{action: rd.cf.action, repo: rd.cf.repo, where: where, text: text}}
		}
		return rd.unread(where, fileStdin, "the command in front of it in the pipe")
	}
	return rd.unread(
		where,
		fileStdin,
		"the shell around the call (a group's or a loop's redirection)",
	)
}

// readStdinText reads the substitutions and variables in a herestring or
// an expanding heredoc the call reads (substReader), from the folder the
// shell runs them in. The rest of the text is in the command text.
func (rd callReader) readStdinText() []publication {
	src := rd.cf.stdin
	r := &substReader{
		action: rd.cf.action, repo: rd.cf.repo, cwd: src.dir, vars: src.vars, line: rd.cf.line,
		last: -1,
	}
	if src.here != nil {
		r.words([]placedWord{*src.here})
	}
	if src.doc != "" {
		r.heredoc(src.doc)
	}
	return append(r.all(), rd.readShellRefs(r.refs)...)
}

// readShellRefs reads the files substitutions print, each run of files in
// one word or body (fileRef.joins) as one text (readShellText).
func (rd callReader) readShellRefs(refs []fileRef) []publication {
	var pubs []publication
	for i := 0; i < len(refs); {
		n := 1
		for i+n < len(refs) && refs[i+n].joins {
			n++
		}
		pubs = append(pubs, rd.readShellText(refs[i:i+n])...)
		i += n
	}
	return pubs
}

// readShellText reads the files the substitutions of one word or body
// print, from the shell's folder, as the text the shell renders: each file
// as its substitution gives it (shellOutput), with the text before, between
// and after them put back (fileRef.before, after), all of it one text, so a
// name split across two files, or a file and the word, matches. A file the
// shell splits into words (fileRef.split) denies when its text holds white
// space or a glob character (fileSplit).
func (rd callReader) readShellText(refs []fileRef) []publication {
	var text strings.Builder
	where := make([]string, len(refs))
	for i, r := range refs {
		where[i] = r.label()
		pubs := rd.in(r.dir).readRef(r)
		if slices.ContainsFunc(pubs, func(p publication) bool { return p.unread }) {
			return pubs
		}
		var out strings.Builder
		for _, p := range pubs {
			out.WriteString(p.text)
		}
		printed := shellOutput(out.String())
		if r.split && splitsWords(printed) {
			return rd.unread(r.label(), fileSplit, "")
		}
		text.WriteString(r.before + printed)
	}
	text.WriteString(refs[len(refs)-1].after)
	return []publication{{
		action: rd.cf.action, repo: rd.cf.repo, where: strings.Join(where, " and "),
		text: text.String(),
	}}
}

// readStdinFile reads a file the shell hands the call as its input. A file
// named - is a file of that name here, not the input again.
func (rd callReader) readStdinFile(w sourceWord) []publication {
	if w.text == "-" {
		w.text = "./-"
	}
	return rd.readRef(fileRef{text: w.text, word: w, where: "standard input file"})
}

// in returns the reader with relative paths placed in dir.
func (rd callReader) in(dir string) callReader {
	cf := *rd.cf
	cf.dir = dir
	rd.cf = &cf
	return rd
}

// plainCat returns the files a cat with only literal file operands reads,
// ok false for any other command.
func plainCat(words []placedWord, vars map[string]string) ([]sourceWord, bool) {
	if len(words) < 2 {
		return nil, false
	}
	if name, ok := words[0].literal(); !ok || filepath.Base(name) != "cat" {
		return nil, false
	}
	files := make([]sourceWord, 0, len(words)-1)
	for _, w := range words[1:] {
		sw := placedSource(w, vars)
		if !sw.known || strings.HasPrefix(sw.text, "-") {
			return nil, false
		}
		files = append(files, sw)
	}
	return files, true
}

// plainEcho reports whether words are an echo of literal words with no
// backslash, whose output is those words, in the command text already.
func plainEcho(words []placedWord) bool {
	if len(words) == 0 {
		return false
	}
	for i, w := range words {
		v, ok := w.literal()
		if !ok || strings.Contains(v, `\`) || i == 0 && v != "echo" {
			return false
		}
	}
	return true
}

// stdinReason and fedReason are the deny reasons for a call whose standard
// input belt cannot read, and for one run by a command that adds words.
func stdinReason(p *publication) string {
	return fmt.Sprintf("%s would publish its %s, which %s gives it, and belt cannot read "+
		"that text. Name the file in the call (--body-file notes.md), or give the text in a "+
		"heredoc on the call itself, or let the user run it with ! <command> in the prompt.",
		p.action, p.where, p.detail)
}

func fedReason(p *publication) string {
	return fmt.Sprintf("%s runs under %s, which adds words belt never sees "+
		"(file names, a body, a message). Write the call out with its words, "+
		"one call per file, or let the user run it with ! <command> in the prompt.",
		p.action, p.detail)
}

// fileRef is one file a publishing call names: the text the call receives,
// the word that holds it, whether the call expands a pattern in it itself
// (glob), and what the call reads it as in a deny reason ("file" when where
// is empty).
type fileRef struct {
	text  string
	word  sourceWord
	glob  bool
	where string
	// inShell marks a file the shell opens for a substitution, in the folder
	// dir, which a git -C does not move.
	inShell bool
	dir     string
	// ghArg is the gh call's arg that names the file, counted from 1; 0
	// for a file no gh arg names.
	ghArg int
	// before and after are the text around a file a substitution prints,
	// in the word or body that holds it (substReader). joins marks one that
	// follows another file in the same word or body, read with it as one
	// text (readShellText), and split one in a substitution outside quotes,
	// which the shell splits into words.
	before, after string
	joins, split  bool
}

// label names the file in a deny reason: "message file msg.md".
func (r fileRef) label() string {
	if r.where == "" {
		return "file " + r.text
	}
	return r.where + " " + r.text
}

// refTexts returns the text of each ref.
func refTexts(refs []fileRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.text
	}
	return out
}

// wordTexts returns the text of each word.
func wordTexts(words []sourceWord) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w.text
	}
	return out
}

// sourceWord is one word of a command as the program it runs receives it,
// as far as belt can tell.
type sourceWord struct {
	// text is the word with its quotes and escapes taken off, or as written
	// when it is not known.
	text string
	// known marks a word with no expansion belt cannot make: a variable the
	// walk could not resolve, a $( ), a $(( )).
	known bool
	// pattern is the word as a filepath.Match pattern when the shell
	// expands it as one (an unquoted *, ? or [), its quoted characters
	// escaped; "" for none. odd marks unquoted shell syntax that
	// filepath.Match does not read the shell's way: a brace list, a **, a
	// [! class or a ( ).
	pattern string
	odd     bool
}

// stepWords returns a step's words as the program receives them, one per
// token: from the words the reader read, or from the tokens of a step the
// token walk read. env is the line's (lineEnv).
func stepWords(s walkStep, env map[string]string) []sourceWord {
	out := make([]sourceWord, len(s.tokens))
	vars := shellVars(s, env)
	for i, tok := range s.tokens {
		if len(s.words) == len(s.tokens) {
			out[i] = placedSource(s.words[i], vars)
		} else {
			out[i] = tokenSource(tok)
		}
	}
	return out
}

// shellVars are the variables belt expands in a step's words: PWD when the
// walk knows the folder, HOME when no assignment of the line may change it,
// read as a leading ~ is (ReferencedPath), and the line's env (lineEnv).
func shellVars(s walkStep, env map[string]string) map[string]string {
	vars := map[string]string{}
	maps.Copy(vars, env)
	if s.pwd != "" {
		vars["PWD"] = s.pwd
	}
	if home := config.ExpandHome("~"); !s.configEnv && home != "~" {
		vars["HOME"] = home
	}
	return vars
}

// envNames are the variables of belt's own environment a publishing call's
// words may name and belt expands, as the shell that runs the line inherits
// the same value.
var envNames = []string{"TMPDIR"}

// lineEnv returns the envNames variables set in belt's environment that the
// command names only in plain references ($TMPDIR, ${TMPDIR}). A line that
// names one any other way (lineSets) may give it another value, so belt
// leaves it unexpanded there.
func lineEnv(command string) map[string]string {
	env := map[string]string{}
	for _, name := range envNames {
		if v := os.Getenv(name); v != "" && !lineSets(command, name) {
			env[name] = v
		}
	}
	return env
}

// placedSource reads one word the reader read, with the variables of vars
// expanded. A leading ~ that is quoted stays a name in the folder, so it is
// kept from home expansion with a ./.
func placedSource(w placedWord, vars map[string]string) sourceWord {
	var text, pattern strings.Builder
	sw := sourceWord{known: true}
	glob := false
	for _, p := range w.parts {
		v := p.text
		switch {
		case p.kind == partVar && vars[p.text] != "":
			v = vars[p.text]
		case p.kind != partLit && p.kind != partANSIC:
			return sourceWord{text: w.raw}
		case p.kind == partLit && !p.quoted:
			glob = glob || strings.ContainsAny(v, "*?[")
			sw.odd = sw.odd || shellOnlyPattern(v)
			text.WriteString(v)
			pattern.WriteString(v)
			continue
		}
		text.WriteString(v)
		pattern.WriteString(escapeGlob(v))
	}
	sw.text = text.String()
	if len(w.parts) > 0 && w.parts[0].quoted && strings.HasPrefix(sw.text, "~") {
		sw.text = "./" + sw.text
	}
	if glob {
		sw.pattern = pattern.String()
	}
	return sw
}

// tokenSource reads a token of the token walk, whose quotes are still in it:
// a token with a quote, an escape or an expansion is not known.
func tokenSource(tok string) sourceWord {
	if strings.ContainsAny(tok, "$`'\"\\") {
		return sourceWord{text: tok}
	}
	sw := sourceWord{text: tok, known: true, odd: shellOnlyPattern(tok)}
	if strings.ContainsAny(tok, "*?[") {
		sw.pattern = tok
	}
	return sw
}

// shellOnlyPattern reports whether unquoted text holds shell syntax that
// filepath.Match does not read as the shell does: a brace list ({a,b},
// {1..3}), a ** (recursive in zsh), a [! class, or a ( ) (zsh's
// alternation).
func shellOnlyPattern(text string) bool {
	open, closed := strings.Index(text, "{"), strings.LastIndex(text, "}")
	braces := open >= 0 && closed > open &&
		(strings.Contains(text[open:closed], ",") || strings.Contains(text[open:closed], ".."))
	return braces || strings.Contains(text, "**") || strings.Contains(text, "[!") ||
		strings.ContainsAny(text, "()")
}

// escapeGlob escapes the characters filepath.Match reads as a pattern.
func escapeGlob(text string) string {
	return globEscaper.Replace(text)
}

var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// wordOf is how the word at index at of words names text: the word itself
// when text is all of it, else a value stuck to a flag or a key in it
// (-Fn.md, key=@n.md), read as the word is, with a pattern in the word read
// as one belt cannot place. With no word at at, text is read as a token.
func wordOf(words []sourceWord, at int, text string) sourceWord {
	if at < 0 || at >= len(words) {
		return tokenSource(text)
	}
	w := words[at]
	if w.text == text {
		return w
	}
	return sourceWord{text: text, known: w.known, odd: w.odd || w.pattern != ""}
}

// pendingPublication is what one git or gh call publishes: the texts known
// once the walk reaches the call, and the files it reads, which the check
// reads once the walk is done (readCallFiles).
type pendingPublication struct {
	pubs  []publication
	files *callFiles
}

// publishLine is what the check learns of the commands of one bash call, in
// the order the walk reaches them, to tell which of them may write a file a
// publishing call reads.
type publishLine struct {
	steps []lineStep
	// loose marks a line where a command may run before or beside any other:
	// a loop or a function runs its commands again or later, and a piped or
	// backgrounded subshell or group may hold a call that runs beside the
	// commands after it (runsLoose).
	loose bool
	// env are the variables of belt's environment the line's words expand
	// (lineEnv).
	env map[string]string
	// toolEnv marks a line that may set a variable git or gh reads
	// (stepSetsToolEnv, assignsToolEnv), and gitTouched one with a step that may change git's
	// settings (retargetsPush): no git or gh step of it vouches for itself.
	toolEnv, gitTouched bool
	// git runs one git command in a folder (PublishInternalNames.git), for
	// where a push goes (networkPush).
	git func(dir string, args ...string) string
	// vouched holds what a step's vouch answered, by its index.
	vouched map[int]bool
	// besides are the reads of the current branch in a call a pipe or a &
	// runs beside the commands after it (callSite.currentBranch), and
	// branchVars the variables the line sets to the current branch
	// (branchVar), nil until read.
	besides    []besideRead
	branchVars map[string]bool
}

// lineStep is one command of the line as the writer check sees it.
type lineStep struct {
	name  string // the command it runs, for a deny reason
	prose bool
	// inert marks a command that writes no file of its own (writesNoFile)
	// and whose writes belt can place: writes holds them. vouch, for a git
	// or gh step whose writes belt can place, reports once the line is
	// walked whether it writes no file of its own (toolVouch); git marks a
	// git one, which writes in the git folder.
	inert bool
	vouch func(*publishLine) bool
	git   bool
	// writes are the files the command's redirections and a tee's operands
	// write, by clean path with links followed (lineWrite), and for a file
	// that exists by its device and inode too (fileID), whatever the command
	// is.
	writes        map[string]lineWrite
	before, after joint
	// expands marks a command whose own heredoc the shell expands, running
	// the code in it before the command starts (heredocExpands). The walk
	// reaches that code after the command.
	expands bool
	written func(string) (script, bool)
	// keepsBranch marks a command that leaves the current branch and the
	// shell's folder as a later read of the branch finds them (keepsBranch).
	keepsBranch bool
}

// lineWrite is one file a command writes: the path the walk's memory knows
// it by, and whether that memory holds the text (a stdout redirection or a
// tee, walkMemory.write).
type lineWrite struct {
	key     string
	tracked bool
}

// writesNoFile are the commands that write no file of their own: the
// shell's reserved words and closers, the builtins that set only shell
// state, and plain readers and printers. A file one of them changes is a
// target of its redirections, or for tee one of its operands, and belt reads
// those (sideWrites). Every other command may write any file.
var writesNoFile = wordSet(
	"for case select in done fi esac } ) : true false test [ [[ echo printf " +
		"cd pushd popd pwd export unset local declare typeset readonly set shift wait sleep " +
		"cat head tail wc ls stat realpath readlink basename dirname date which type " +
		"grep egrep fgrep jq diff cmp md5 md5sum shasum sha1sum sha256sum mkdir touch tee",
)

// loopWords open a loop, whose body runs again after the commands that
// follow it in the text.
var loopWords = wordSet("for while until select")

// compoundClosers end a compound command, whose step carries the joint
// after the whole compound.
var compoundClosers = wordSet("done fi esac }")

// newPublishLine starts the line of command, whose git commands run
// through git.
func newPublishLine(command string, git func(dir string, args ...string) string) *publishLine {
	return &publishLine{
		loose: runsLoose(command, 0), toolEnv: assignsToolEnv(command), env: lineEnv(command),
		git: git, vouched: map[int]bool{},
	}
}

// add records one step of the walk and returns its index.
func (l *publishLine) add(s walkStep) int {
	at := runAt(s.tokens)
	st := lineStep{
		prose: s.prose, before: s.before, after: s.after, written: s.written,
		expands: heredocExpands(s), keepsBranch: keepsBranch(s, at),
	}
	if at < len(s.tokens) {
		st.name = filepath.Base(s.tokens[at])
	}
	words := stepWords(s, l.env)
	writes, placed := sideWrites(s, at, words, shellVars(s, l.env))
	st.writes = writes
	st.inert = placed && inertStep(s, st.name)
	if placed && !st.inert {
		st.vouch = toolVouch(s, at, words)
		st.git = st.name == "git"
	}
	if !s.prose && loopsOrDefines(s) {
		l.loose = true
	}
	if !s.prose && retargetsPush(s) {
		l.gitTouched = true
	}
	if !s.prose && stepSetsToolEnv(s, at) {
		l.toolEnv = true
	}
	l.steps = append(l.steps, st)
	return len(l.steps) - 1
}

// inertStep reports whether a step writes no file of its own: a command in
// writesNoFile, or a step of assignments alone, that defines no function and
// runs no text belt could not read.
func inertStep(s walkStep, name string) bool {
	switch {
	case name == "cd" || name == "pushd" || name == "popd":
		return true
	case s.unread || s.words == nil || s.defines || s.opaque.what != "" || len(s.scripts) > 0:
		return false
	}
	return name == "" || writesNoFile[name]
}

// loopsOrDefines reports whether a step opens a loop, defines a function, or
// closes a compound that a pipe or a & runs beside what follows.
func loopsOrDefines(s walkStep) bool {
	if s.defines {
		return true
	}
	for _, t := range s.tokens {
		switch {
		case loopWords[t]:
			return true
		case compoundClosers[t]:
			return s.after == jointPipe || s.after == jointBg
		case !shellReserved[t]:
			return false
		}
	}
	return false
}

// runsLoose reports whether a command text holds a loop, a function
// definition, or a ( ) subshell or compound command that a pipe or a & runs
// beside the commands after it, in its own text or a subshell's. Text the
// reader cannot follow counts.
func runsLoose(text string, depth int) bool {
	cmds, ok := readShell(text)
	if !ok || depth > maxShellNesting {
		return true
	}
	for _, c := range cmds {
		tokens := c.tokens()
		lead := ""
		if len(tokens) > 0 {
			lead = tokens[0]
		}
		beside := c.after == jointPipe || c.after == jointBg
		switch {
		case loopWords[lead] || definesFunction(text, c, tokens):
			return true
		case beside && (len(c.subshells) > 0 || compoundClosers[lead]):
			return true
		}
		for _, s := range c.subshells {
			if runsLoose(text[s.from:s.to], depth+1) {
				return true
			}
		}
	}
	return false
}

// heredocExpands reports whether the shell expands one of a step's heredocs:
// one with an unquoted delimiter whose body holds a $ or a backtick. The
// shell then runs the code in it before the command starts, and the text it
// hands the command is not the text written.
func heredocExpands(s walkStep) bool {
	if !strings.ContainsAny(s.docText, "$`") {
		return false
	}
	for i, r := range s.redirs {
		if (r.op == "<<" || r.op == "<<-") && i < len(s.targetWords) &&
			!strings.ContainsAny(s.targetWords[i].raw, `'"\`) {
			return true
		}
	}
	return false
}

// sideWrites returns the files a step writes with its redirections, and for
// tee with its operands (teeFiles), by clean path with links followed, and
// for a file that exists also by its device and inode (fileID), so a hard
// link to it counts too. A word is read as the command receives it, with
// vars expanded (shellVars). A duplicated descriptor (2>&1, >&-) and
// /dev/null write no file. placed is false when one of them names a path
// belt cannot place.
func sideWrites(
	s walkStep,
	at int,
	words []sourceWord,
	vars map[string]string,
) (writes map[string]lineWrite, placed bool) {
	writes = map[string]lineWrite{}
	placed = true
	note := func(w sourceWord, tracked bool) {
		key := ""
		if w.known && w.pattern == "" && !w.odd {
			key = resolveDir(s.dir, w.text)
		}
		if key == "" {
			placed = false
			return
		}
		wr := lineWrite{key: key, tracked: tracked}
		resolved := followLinks(key)
		writes[resolved] = wr
		if id := fileID(resolved); id != "" {
			writes[id] = wr
		}
	}
	for i, r := range s.redirs {
		if !strings.Contains(r.op, ">") || i >= len(s.targetWords) {
			continue
		}
		target := placedSource(s.targetWords[i], vars)
		switch {
		case strings.HasSuffix(r.op, "&") && (target.text == "-" || isDigits(target.text)),
			target.known && target.text == os.DevNull:
		default:
			note(target, stdoutWrites[r.fd+r.op])
		}
	}
	if at < len(words) && filepath.Base(words[at].text) == "tee" {
		files, same := teeFiles(words[at+1:])
		for _, f := range files {
			note(f, same)
		}
	}
	return writes, placed
}

// teeFiles returns the files a tee call writes, its words read as GNU and
// BSD tee read them: -- ends the options, a lone - is a file of that name
// (POSIX), and a word that starts with - and is no option tee knows (-a,
// -i, -p or a bundle of them, a long option of GNU tee by any unique
// prefix) is read as a file too, which may only add a file. same reports
// whether the walk's memory reads the words the same way
// (shellWalk.remember: every word not led by - is a file, and an exact -a
// appends), so the text it holds for them is what tee writes: no --, no
// lone -, and no option but an exact -a, -i or -p.
func teeFiles(words []sourceWord) (files []sourceWord, same bool) {
	same = true
	options := true
	for _, w := range words {
		switch {
		case !options || w.text == "-" || !strings.HasPrefix(w.text, "-"):
			files = append(files, w)
			same = same && w.text != "-"
		case w.text == "--":
			options, same = false, false
		case w.text == "-a" || w.text == "-i" || w.text == "-p":
		case teeOption(w.text):
			same = false
		default:
			files, same = append(files, w), false
		}
	}
	return files, same
}

// teeLongOptions are GNU tee's long options, which getopt takes by any
// unique prefix.
var teeLongOptions = []string{"append", "ignore-interrupts", "output-error", "help", "version"}

// teeOption reports whether word is an option tee knows: a bundle of a, i
// and p, or a unique prefix of a long option (with a value after = for
// --output-error alone).
func teeOption(word string) bool {
	if long, ok := strings.CutPrefix(word, "--"); ok {
		name, _, eq := strings.Cut(long, "=")
		var hits []string
		for _, o := range teeLongOptions {
			if name != "" && strings.HasPrefix(o, name) {
				hits = append(hits, o)
			}
		}
		return len(hits) == 1 && (!eq || hits[0] == "output-error")
	}
	return strings.Trim(word[1:], "aip") == "" && len(word) > 1
}

// fileID names the file at the clean path p by its device and inode, ""
// when p names no file, so two names of one file (a hard link) meet.
func fileID(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("inode:%d:%d", st.Dev, st.Ino)
}

// lineWriters is what the commands of a line that may run before or beside
// one call write, as the call's files are checked against it.
type lineWriters struct {
	// blind names a command that may write any file, "" for none.
	blind string
	// writes are the files the other commands write, by clean path with links
	// followed: unsure marks one a command may write beside the call, or in
	// a way the walk's memory does not hold, or that a command after the
	// call writes again, so the memory's text is not the call's.
	writes map[string]lineWrite
	unsure map[string]bool
	// gitDir names a git command that writes in the git folder (the index,
	// COMMIT_EDITMSG, refs), "" for none.
	gitDir string
	// folded are the paths of writes by their folded form (foldPath), each
	// path with the command that writes it: a file system that folds case
	// and Unicode form, as macOS does, opens one file for NEW.md and new.md.
	folded map[string]map[string]string
}

// inertAt reports whether the step at index j writes no file of its own:
// inert, or vouched for by its vouch, asked once.
func (l *publishLine) inertAt(j int) bool {
	s := l.steps[j]
	if s.inert || s.vouch == nil {
		return s.inert
	}
	if v, ok := l.vouched[j]; ok {
		return v
	}
	v := s.vouch(l)
	l.vouched[j] = v
	return v
}

// writersFor returns what the commands of the line may write before or
// beside the call at step k. A command reached before it may run before it.
// One reached after it runs beside it when the line is loose, when the call
// pipes into it or runs in the background, when it is piped into or put in
// the background, or when the call's own heredoc runs code (the walk reaches
// that code after the call).
func (l *publishLine) writersFor(k int) lineWriters {
	call := l.steps[k]
	w := lineWriters{
		writes: map[string]lineWrite{}, unsure: map[string]bool{},
		folded: map[string]map[string]string{},
	}
	callBeside := l.loose || call.expands || call.after == jointPipe || call.after == jointBg
	for j, s := range l.steps {
		if j == k || s.prose {
			continue
		}
		later := j > k
		beside := callBeside || s.before == jointPipe || s.before == jointBg
		if later && !beside {
			for p := range s.writes {
				w.unsure[p] = true
			}
			continue
		}
		if !l.inertAt(j) {
			if w.blind == "" {
				w.blind = s.name
			}
			continue
		}
		if s.git && w.gitDir == "" {
			w.gitDir = s.name
		}
		for p, wr := range s.writes {
			w.writes[p] = wr
			w.fold(p, s.name)
			if later || !wr.tracked {
				w.unsure[p] = true
			}
		}
	}
	return w
}

// fold records the write of the command by to p under p's folded form.
// A device and inode key (fileID) is no path and is left out.
func (w lineWriters) fold(p, by string) {
	if !filepath.IsAbs(p) {
		return
	}
	f := foldPath(p)
	if w.folded[f] == nil {
		w.folded[f] = map[string]string{}
	}
	w.folded[f][p] = by
}

// otherSpelling reports whether a command writes a file whose path differs
// from path only in case or Unicode form, and names that command ("" for
// a redirection with no command).
func (w lineWriters) otherSpelling(path string) (by string, ok bool) {
	for p, by := range w.folded[foldPath(path)] {
		if p != path {
			return by, true
		}
	}
	return "", false
}

// foldPath is p case-folded and in one Unicode form, so two names a file
// system that folds them opens as one file (NEW.md and new.md, café.md
// composed and decomposed) meet. belt folds on every system: a false match
// only costs a deny.
func foldPath(p string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFD.String(p)))
}

// followLinks returns the clean absolute path p with every link along it
// followed, as far as the path exists, and the rest joined on as written. A
// loop, or a link belt cannot read, leaves p as it is. Only a look at each
// link is taken, so a FIFO or a device on the way is never opened.
func followLinks(p string) string {
	resolved := "/"
	rest := strings.Split(p, "/")
	for hops := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, part)
		fi, err := os.Lstat(next)
		if err != nil {
			return filepath.Join(append([]string{next}, rest...)...)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		target, err := os.Readlink(next)
		if hops++; err != nil || hops > maxLinkHops {
			return p
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return resolved
}

// maxLinkHops is how many links followLinks follows before it reads the path
// as a loop, as Linux's open does.
const maxLinkHops = 40

// maxGlobEntries bounds the folder entries one check lists to expand the
// patterns its calls name.
const maxGlobEntries = 4096

// writtenReason is the deny reason for a file another command of the line
// may write first (fileWritten): p.detail names a command that may write any
// file, "" when one writes this file with text belt cannot read whole.
func writtenReason(p *publication) string {
	by := "another command in the same Bash call writes it with text belt cannot read whole " +
		"(an expanding heredoc, a command's output)"
	if p.detail != "" {
		by = fmt.Sprintf("another command in the same Bash call (%s) may write it "+
			"before or while it runs", p.detail)
	}
	return fmt.Sprintf("%s would publish the %s, and %s. "+
		"belt reads the file before the call runs, so it cannot tell what will be published. "+
		"Run the commands that write the file in a Bash call of their own first, "+
		"then the call that publishes it, or let the user run it with ! <command> in the prompt.",
		p.action, p.where, by)
}

// readCallFiles reads the files a publishing call names, in view of the
// whole line. A call in prose has its files read as written. A call run by
// a command that adds words to it (xargs, find -exec) is unread whole. Any
// other call has a file named - read as its standard input (readStdin),
// and each other file read as its word says (readRef), checked first
// against what the line writes (lineWriters): one a command may write blind
// is unread, and so is one the walk's memory holds no sure text of; one
// written only by text the walk read whole is that text. Every other file
// is read from disk (readReferenced).
func (g *PublishInternalNames) readCallFiles(
	cf *callFiles,
	line *publishLine,
	b *fileBudget,
) []publication {
	var pubs []publication
	if cf.prose {
		for _, r := range cf.refs {
			body, read := g.readReferenced(b, cf.dir, r.text)
			pubs = append(pubs, referencedPublication(cf.action, cf.repo, r.label(), body, read)...)
		}
		return pubs
	}
	rd := callReader{g: g, cf: cf, call: line.steps[cf.step], b: b}
	switch {
	case cf.fedBy != "":
		return rd.unread("arguments", fileFedArgs, cf.fedBy)
	case len(cf.refs) == 0:
		return nil
	}
	rd.writers = line.writersFor(cf.step)
	stdinRead := false
	for i := 0; i < len(cf.refs); i++ {
		r := cf.refs[i]
		switch {
		case r.text == "-":
			if !stdinRead {
				pubs = append(pubs, rd.readStdin()...)
			}
			stdinRead = true
		case r.inShell:
			n := 1
			for i+n < len(cf.refs) && cf.refs[i+n].inShell {
				n++
			}
			pubs = append(pubs, rd.readShellRefs(cf.refs[i:i+n])...)
			i += n - 1
		default:
			pubs = append(pubs, rd.readRef(r)...)
		}
	}
	return pubs
}

// callReader reads the files of one publishing call that is not prose.
type callReader struct {
	g       *PublishInternalNames
	cf      *callFiles
	writers lineWriters
	call    lineStep
	b       *fileBudget
}

// readRef reads one file the call names. A process substitution is a
// descriptor (readReferenced). A word belt cannot read as one file denies
// (fileUnknown), and so does a relative path in a folder belt cannot place
// (fileUnplaced). A pattern gh expands, or one the shell does, is read as
// every file it matches (readPattern); a shell pattern that matches none
// is passed as written, and read so. Any other file is read as one
// (readFile).
func (rd callReader) readRef(r fileRef) []publication {
	switch {
	case processSubstitution(r.text) || r.text == "":
		body, read := rd.g.readReferenced(rd.b, rd.cf.dir, r.text)
		return referencedPublication(rd.cf.action, rd.cf.repo, r.label(), body, read)
	case !r.word.known || r.word.odd:
		return rd.unread(r.label(), fileUnknown, "")
	case r.glob && hasGlobMeta(r.text):
		return rd.readPattern(r, r.text, true)
	case r.word.pattern != "":
		if pubs, matched := rd.readPatternMatches(r, r.word.pattern); matched {
			return pubs
		}
	}
	if _, placed := ReferencedPath(rd.cf.dir, r.text); !placed {
		return rd.unread(r.label(), fileUnplaced, "")
	}
	return rd.readFile(r.label(), r.text)
}

// readPatternMatches is readPattern for a pattern the shell expands, which
// hands the call the word as written when it matches nothing: matched is
// false then, and the word is read as a file.
func (rd callReader) readPatternMatches(r fileRef, pattern string) ([]publication, bool) {
	pubs := rd.readPattern(r, pattern, false)
	return pubs, len(pubs) > 0
}

// readPattern reads every file pattern matches, from the call's folder: the
// files on disk (fileBudget.glob) and the ones a command of the line writes.
// names adds the names of the matches as a text, for a call that publishes
// them (a gist's file names, a release's asset names). A pattern under /dev
// or /proc is a descriptor, one whose folders list past what is left of the
// listing budget denies (fileTooBroad), and with a command of the line that
// may write any file, the matches are unknown (fileWritten).
func (rd callReader) readPattern(r fileRef, pattern string, names bool) []publication {
	where := "pattern " + r.text
	abs, placed := ReferencedPath(rd.cf.dir, pattern)
	switch {
	case !placed:
		return rd.unread(where, fileUnplaced, "")
	case specialPath(filepath.Clean(abs)) != "":
		return rd.unread(where, fileDescriptor, "")
	case rd.writers.blind != "":
		return rd.unread(where, fileWritten, rd.writers.blind)
	}
	matches, ok := rd.b.glob(abs)
	if !ok {
		return rd.unread(where, fileTooBroad, "")
	}
	folded := foldPath(abs)
	for _, w := range rd.writers.writes {
		if m, _ := filepath.Match(folded, foldPath(w.key)); m && !slices.Contains(matches, w.key) {
			matches = append(matches, w.key)
		}
	}
	var pubs []publication
	if names && len(matches) > 0 {
		base := make([]string, len(matches))
		for i, m := range matches {
			base[i] = filepath.Base(m)
		}
		pubs = append(pubs, publication{
			action: rd.cf.action, repo: rd.cf.repo, where: "names " + where + " matches",
			text: strings.Join(base, "\n"),
		})
	}
	for _, m := range matches {
		pubs = append(pubs, rd.readFile("file "+m, m)...)
	}
	return pubs
}

// readFile reads the one file word names: from what the line writes to it
// when a command of the line may (writtenFile), else from disk.
func (rd callReader) readFile(where, word string) []publication {
	if pubs, ok := rd.writtenFile(where, word); ok {
		return pubs
	}
	body, read := rd.g.readReferenced(rd.b, rd.cf.dir, word)
	return referencedPublication(rd.cf.action, rd.cf.repo, where, body, read)
}

// writtenFile checks the file word names against what the commands around
// the call write. ok is false when none of them may write it, and the file
// is then read from disk. A file a command writes under a name that
// differs only in case or Unicode form (lineWriters.otherSpelling) denies,
// naming that command: belt cannot tell whether the two names are one
// file.
func (rd callReader) writtenFile(where, word string) ([]publication, bool) {
	p, placed := ReferencedPath(rd.cf.dir, word)
	if !placed || processSubstitution(word) {
		return nil, false
	}
	if rd.writers.blind != "" {
		return rd.unread(where, fileWritten, rd.writers.blind), true
	}
	key := followLinks(filepath.Clean(p))
	if rd.writers.gitDir != "" && underGitFolder(key) {
		return rd.unread(where, fileWritten, rd.writers.gitDir), true
	}
	if by, ok := rd.writers.otherSpelling(key); ok {
		return rd.unread(where, fileWritten, cmp.Or(by, "a redirection")), true
	}
	w, ok := rd.writers.writes[key]
	if id := fileID(key); !ok && id != "" {
		key = id
		w, ok = rd.writers.writes[key]
	}
	if !ok {
		return nil, false
	}
	text, known := script{}, false
	if rd.call.written != nil && !rd.writers.unsure[key] {
		text, known = rd.call.written(w.key)
	}
	if !known || !text.ok {
		return rd.unread(where, fileWritten, ""), true
	}
	return []publication{
		{action: rd.cf.action, repo: rd.cf.repo, where: where, text: text.text},
	}, true
}

// unread is the publication of a file belt does not read, and why.
func (rd callReader) unread(where string, read fileRead, detail string) []publication {
	return []publication{{
		action: rd.cf.action, repo: rd.cf.repo, where: where,
		unread: true, read: read, detail: detail,
	}}
}

// hasGlobMeta reports whether a path holds a character filepath.Match reads
// as a pattern.
func hasGlobMeta(p string) bool {
	return strings.ContainsAny(p, `*?[\`)
}

// glob expands pattern the way filepath.Glob does, which gh's
// cmdutil.GlobPaths calls, out of what is left of the check's listing
// budget: ok is false once the folders it lists hold more than
// maxGlobEntries entries together. A malformed pattern matches nothing:
// gh fails on it. Only folders are opened, after a look at each.
func (b *fileBudget) glob(pattern string) (matches []string, ok bool) {
	if _, err := filepath.Match(pattern, ""); err != nil {
		return nil, true
	}
	if !hasGlobMeta(pattern) {
		if _, err := os.Lstat(pattern); err != nil {
			return nil, true
		}
		return []string{pattern}, true
	}
	dir, file := filepath.Split(pattern)
	dir = cleanGlobDir(dir)
	dirs := []string{dir}
	if hasGlobMeta(dir) {
		if dir == pattern {
			return nil, true
		}
		if dirs, ok = b.glob(dir); !ok {
			return nil, false
		}
	}
	for _, d := range dirs {
		names, ok := b.list(d)
		if !ok {
			return nil, false
		}
		for _, n := range names {
			if m, _ := filepath.Match(file, n); m {
				matches = append(matches, filepath.Join(d, n))
			}
		}
	}
	return matches, true
}

// cleanGlobDir is filepath.Glob's cleaning of the folder part of a pattern.
func cleanGlobDir(dir string) string {
	switch dir {
	case "":
		return "."
	case "/":
		return dir
	}
	return dir[:len(dir)-1]
}

// list returns the sorted names in the folder dir, charging them to the
// listing budget; none for anything that is not a folder.
func (b *fileBudget) list(dir string) ([]string, bool) {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return nil, true
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, true
	}
	defer func() { _ = f.Close() }()
	var names []string
	for {
		batch, err := f.Readdirnames(256)
		if b.listed += len(batch); b.listed > maxGlobEntries {
			return nil, false
		}
		names = append(names, batch...)
		if err != nil {
			break
		}
	}
	slices.Sort(names)
	return names, true
}

// unknownReason, unplacedReason and tooBroadReason are the deny reasons for
// a file word belt cannot read as one file, a relative path it cannot
// place, and a pattern it cannot list in time.
func unknownReason(p *publication) string {
	return fmt.Sprintf("%s would publish the %s, a word belt cannot read as one file: "+
		"it holds an expansion only the shell can make ($VAR, $( ), a brace list, "+
		"a pattern the shell reads its own way). Name the file with a literal path, "+
		"or let the user run it with ! <command> in the prompt.",
		p.action, p.where)
}

func unplacedReason(p *publication) string {
	return fmt.Sprintf("%s would publish the %s, a relative path in a folder belt cannot "+
		"place (a cd only the shell can follow). Name the file with an absolute path, "+
		"or let the user run it with ! <command> in the prompt.",
		p.action, p.where)
}

func tooBroadReason(p *publication) string {
	return fmt.Sprintf("%s would publish the files the %s matches, and belt stops listing "+
		"folders past %d entries, so it cannot read them all. Name the files, or a narrower "+
		"pattern, or let the user run it with ! <command> in the prompt.",
		p.action, p.where, maxGlobEntries)
}
