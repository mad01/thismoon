package guard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// The limits of one check, which keep it well inside the hook's timeout.
// Each fails closed: a file one of them stops belt from reading in full
// denies (overLimit), since belt cannot tell what its text runs.
const (
	// maxScriptDepth is how many script files deep one call is read,
	// counting the one the call runs itself.
	maxScriptDepth = 8
	// maxCheckBytes is how much script text one check reads in all, the
	// files the call runs itself and the files they run together, read
	// again for bash 5 included (ScriptDenyList.check). Matching shell
	// lines against a full settings deny list costs seconds per MiB, so a
	// check reads no more than one file's cap.
	maxCheckBytes = maxScriptSize
	// maxNestedRuns is how many nested run targets one call looks at, a
	// repeat counted once. Each costs at most two opens: the shebang peek
	// and the read.
	maxNestedRuns = 1024
)

// scriptFiles is what one check has read of the script files a call runs,
// shared by every scan of that check, the one again for bash 5 included
// (ScriptDenyList.check): the files read, so a loop of scripts ends and a
// file is read once, with the denial each gave (none for a clean one), the
// nested run targets looked at, so a repeated run costs nothing, and the
// script text read.
type scriptFiles struct {
	read   map[string]bool
	denied map[string]*Denial
	looked map[nestedRun]bool
	bytes  int
}

func newScriptFiles() *scriptFiles {
	return &scriptFiles{
		read: map[string]bool{}, denied: map[string]*Denial{}, looked: map[nestedRun]bool{},
	}
}

// opens reports whether the check is to read the file at resolved, and
// marks it read: once per check, whether the call runs the file itself or
// a script does.
func (f *scriptFiles) opens(resolved string) bool {
	if f.read[resolved] {
		return false
	}
	f.read[resolved] = true
	return true
}

// left is how much more of one file the check may read: maxScriptSize, cut
// to what is left of maxCheckBytes.
func (f *scriptFiles) left() int64 {
	return int64(max(0, min(maxScriptSize, maxCheckBytes-f.bytes)))
}

// lookFor is what the check does with a nested run target
// (scriptFiles.looks).
type lookFor int

const (
	lookNew    lookFor = iota // a target the check has not looked at
	lookRepeat                // one it has looked at already
	lookSpent                 // a new one past maxNestedRuns
)

// looks reports whether the check is to look at a nested run target on
// disk, and marks it looked at: once per target, and no new one once the
// check has looked at maxNestedRuns.
func (f *scriptFiles) looks(target nestedRun) lookFor {
	switch {
	case f.looked[target]:
		return lookRepeat
	case len(f.looked) >= maxNestedRuns:
		return lookSpent
	}
	f.looked[target] = true
	return lookNew
}

// overLimit is the denial for a script file the check's limits stop belt
// from reading in full: limit names the one that did.
func overLimit(path, limit string) *Denial {
	return Reasonf(ScriptDenyListID,
		"the command runs more script text than belt can check in time: it stops at %s, past %s. "+
			"Split the command so each part runs less, or let the user run it with ! <command> in the prompt.",
		path, limit)
}

// openRegular opens the regular file at path, following a link as the shell
// does. It looks at the file before it opens it, opens it without waiting on
// a FIFO, and looks again at what it opened, so a FIFO, a socket or a
// device, which may never end a read, is treated like a missing file.
func openRegular(path string) (*os.File, bool) {
	file, err := openRegularFile(path)
	return file, err == nil
}

// errNotRegular is openRegularFile's error for a path that holds no regular
// file: a missing one, a folder, a FIFO, a socket or a device.
var errNotRegular = errors.New("not a regular file")

// openRegularFile is openRegular that says why it opened nothing:
// errNotRegular, or the error of a regular file it failed to open, which
// script-deny-list and publish-internal-names deny on, since belt cannot
// tell what the file holds.
func openRegularFile(path string) (*os.File, error) {
	if notRegular(os.Stat(path)) != "" {
		return nil, errNotRegular
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if notRegular(file.Stat()) != "" {
		_ = file.Close()
		return nil, errNotRegular
	}
	return file, nil
}

// unreadableScript is the denial for a regular script file belt fails to
// open or read.
func unreadableScript(path string, err error) *Denial {
	return Reasonf(
		ScriptDenyListID,
		"the command runs the script %s, which belt cannot read (%v), so it cannot tell what it runs. "+
			"Let the user run it with ! <command> in the prompt.",
		path,
		err,
	)
}

// nestedRun is a script file a command runs: the path as written, and
// whether the command runs it by that path (./b.sh). A file run by its path
// counts only when it is a script (scannableScript), where an interpreter
// or source reads any file.
type nestedRun struct {
	path   string
	direct bool
}

// nestedRuns lists the script files a script's text runs, in the forms
// checkSegment reads in the call itself: an interpreter's file operand or
// stdin redirect (`bash b.sh`, `bash < b.sh`, `python x.py`, `uv run
// x.py`), the files a cat, head or tail pipes into an interpreter with
// neither (producerRuns), `source b.sh` and `. b.sh`, and a command word
// with a slash (`./b.sh`), each read past its wrappers and reserved words.
// A comment line runs nothing, and a path only the shell can expand names
// no file belt can open, so it is passed over like a missing one.
func nestedRuns(text string) []nestedRun {
	var runs []nestedRun
	segs := splitSegments(text)
	for i, seg := range segs {
		tokens, _ := unwrapCommand(strings.Fields(seg.text))
		if len(tokens) == 0 {
			continue
		}
		head := filepath.Base(ansiCWord(tokens[0]))
		flags, interpreter := isInterpreter(head)
		var run nestedRun
		switch {
		case interpreter:
			var inline bool
			inline, run.path = parseInterpreterArgs(tokens[1:], flags, nil)
			if !inline && run.path == "" {
				runs = append(runs, producerRuns(text, segs, i)...)
			}
		case head == "uv" && len(tokens) > 1 && tokens[1] == "run":
			_, run.path = parseInterpreterArgs(tokens[2:], inlineC, nil)
		case (head == "source" || tokens[0] == ".") && len(tokens) > 1:
			run.path = tokens[1]
		case strings.ContainsRune(tokens[0], '/'):
			run = nestedRun{path: tokens[0], direct: true}
		}
		if run.path != "" {
			runs = append(runs, run)
		}
	}
	return runs
}

// producerRuns lists the files the segment before segs[i] pipes into it
// with a single |, when that segment is a cat, head or tail
// (fileProducers): every word that is not an option, as checkProducer
// reads the call itself.
func producerRuns(text string, segs []segment, i int) []nestedRun {
	if i == 0 || !pipeBefore(text, segs[i].off) {
		return nil
	}
	tokens, _ := unwrapCommand(strings.Fields(segs[i-1].text))
	if len(tokens) == 0 || !fileProducers[filepath.Base(tokens[0])] {
		return nil
	}
	var runs []nestedRun
	for _, arg := range tokens[1:] {
		if !strings.HasPrefix(arg, "-") {
			runs = append(runs, nestedRun{path: arg})
		}
	}
	return runs
}

// scanNested scans the script files that the text of the script at
// script runs (nestedRuns), one level deeper. A relative path is read from
// the payload's cwd, where the script runs, and from the script's own
// folder, where a script that changes into it runs. Each target is looked
// at once per check (scriptFiles.looks). A new target past maxNestedRuns
// denies, and so does a file to scan one level past maxScriptDepth.
func (g *ScriptDenyList) scanNested(s scan, script, text string) *Denial {
	s.depth++
	dirs := []string{s.in.Cwd}
	if own := filepath.Dir(script); own != s.in.Cwd {
		dirs = append(dirs, own)
	}
	for _, run := range nestedRuns(text) {
		for _, dir := range dirs {
			target := nestedRun{path: resolvePath(run.path, dir), direct: run.direct}
			switch s.files.looks(target) {
			case lookRepeat:
				if d := s.files.denied[target.path]; d != nil {
					return d // read in an earlier scan of the check
				}
				continue
			case lookSpent:
				return overLimit(
					target.path,
					fmt.Sprint("the ", maxNestedRuns, " files one check looks at"),
				)
			}
			if g.cfg.Guards[ScriptDenyListID].ExcludesPath(target.path) ||
				target.direct && !scannableScript(target.path) {
				continue
			}
			if s.depth < maxScriptDepth {
				if d := g.scanFile(s, target.path); d != nil {
					return d
				}
			} else if s.files.unread(target.path) {
				return overLimit(target.path, fmt.Sprint(maxScriptDepth, " scripts deep"))
			}
		}
	}
	return nil
}

// unread reports whether the scan would read the file at resolved: a
// regular file it has not read yet.
func (f *scriptFiles) unread(resolved string) bool {
	if f.read[resolved] {
		return false
	}
	info, err := os.Stat(resolved)
	return err == nil && info.Mode().IsRegular()
}
