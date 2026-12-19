package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/belt/internal/config"
)

// sourceDir makes a folder of real files for the publish guard to read:
// secret.md names an internal name, clean.md does not.
func sourceDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"secret.md": "uses internalco\n",
		"clean.md":  "fix typo\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// diskPublishGuard is the bash publish guard reading real files, in a repo
// whose origin pushes to a public github.com repo.
func diskPublishGuard() *PublishInternalNames {
	return diskPublishGuardWith(config.Config{})
}

// diskPublishGuardWith is diskPublishGuard with the config cfg, whose
// blocked names are internalco when it names none.
func diskPublishGuardWith(cfg config.Config) *PublishInternalNames {
	g := newPublishGuard(EventBash, publishFixture{
		git: map[string]string{
			"*|remote get-url origin":        publicOrigin,
			"*|remote get-url --push origin": publicOrigin,
		},
		cfg: cfg,
	})
	g.openFile = openReferenced
	return g
}

// sourceCase is one command line and whether the publish guard denies it.
type sourceCase struct {
	command string
	deny    bool
}

// checkSources runs each command from dir and reports a verdict that
// differs from the case's, and a deny reason without want in it.
func checkSources(t *testing.T, dir string, cases []sourceCase, want map[string]string) {
	t.Helper()
	checkSourcesWith(t, diskPublishGuard(), dir, cases, want)
}

// checkSourcesWith is checkSources with the guard g.
func checkSourcesWith(
	t *testing.T,
	g *PublishInternalNames,
	dir string,
	cases []sourceCase,
	want map[string]string,
) {
	t.Helper()
	for _, tt := range cases {
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: dir})
		if got := d != nil; got != tt.deny {
			t.Errorf("Check(%q) deny = %v, want %v (denial: %+v)", tt.command, got, tt.deny, d)
			continue
		}
		if w, ok := want[tt.command]; ok && (d == nil || !strings.Contains(d.Reason, w)) {
			t.Errorf("Check(%q) reason %+v, want it to say %q", tt.command, d, w)
		}
	}
}

// TestPublishInternalNamesFileWrittenInLine pins that a file the call reads
// is read from disk only when no other command of the same line may write
// it first or meanwhile: belt reads the file before the line runs. A command
// that writes no file but through redirections belt can place leaves the
// text the walk read of them, and any other command may write any file.
func TestPublishInternalNamesFileWrittenInLine(t *testing.T) {
	dir := sourceDir(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	checkSources(t, dir, []sourceCase{
		// The file does not exist yet, or holds other text, when belt reads it.
		{"cp secret.md new.md && gh gist create new.md", true},
		{"cp secret.md clean.md && gh gist create clean.md", true},
		{"cp secret.md clean.md; git commit -F clean.md", true},
		{"sh -c 'cp secret.md clean.md' && gh pr create --body-file clean.md", true},
		{"git checkout other -- clean.md && gh gist create clean.md", true},
		{"cat secret.md > new.md && gh gist create new.md", true},
		{"echo ok > log.txt 2> clean.md && gh gist create clean.md", true},
		{"cat > new.md <<EOF\n$(cat secret.md)\nEOF\ngh gist create new.md", true},
		// A command that may run while the call does.
		{"gh gist create clean.md & cp secret.md clean.md", true},
		{"gh gist create clean.md | cp secret.md clean.md", true},
		{"( gh gist create clean.md ) | ( cp secret.md clean.md )", true},
		{"for i in 1 2; do gh gist create clean.md; cp secret.md clean.md; done", true},
		{"gh gist create clean.md <<EOF\n$(cp secret.md clean.md)\nEOF", true},
		// Printed text the walk reads whole is what the file holds.
		{"cat > new.md <<'EOF'\nfix typo\nEOF\ngh gist create new.md", false},
		{"printf 'fix typo\\n' > new.md && gh gist create new.md", false},
		{
			"mkdir -p sub && cat > sub/b.md <<'EOF'\nfix\nEOF\ngh pr create --body-file sub/b.md",
			false,
		},
		{"echo fix > other.md && gh gist create clean.md", false},
		// A command that runs after the call is done writes nothing it reads.
		{"git commit -F clean.md && git push origin main", false},
		{"gh gist create clean.md && cp secret.md clean.md", false},
		{"gh gist create clean.md 2>&1 | tail -3", false},
		{"cd sub && gh pr create --body-file ../clean.md", false},
	}, map[string]string{
		"cp secret.md new.md && gh gist create new.md": "(cp)",
	})
}

// TestPublishInternalNamesTeeOperands pins that every file tee writes counts,
// read as tee reads its words: -- ends its options, so a file after it that
// starts with - is written, and a word that is no option tee knows counts as
// a file too. Text tee writes is scanned only when its words are ones the
// walk reads the same way (no --, no bundle, no long option).
func TestPublishInternalNamesTeeOperands(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{"cat secret.md | tee -- -b.md >/dev/null; gh pr create --body-file ./-b.md", true},
		{"cat secret.md | tee -a -- -b.md >/dev/null; gh pr create --body-file ./-b.md", true},
		{"cat secret.md | tee -b.md >/dev/null; gh pr create --body-file ./-b.md", true},
		{"cat secret.md | tee - >/dev/null; gh pr create --body-file ./-", true},
		{"cat secret.md | tee --append clean.md; gh pr create --body-file clean.md", true},
		{"echo fix | tee -ai clean.md >/dev/null; gh pr create --body-file clean.md", true},
		{"echo fix | tee -- new.md >/dev/null; gh pr create --body-file new.md", true},
		{"echo fix typo | tee new.md >/dev/null; gh pr create --body-file new.md", false},
		{"echo fix typo | tee -- -b.md >/dev/null; gh pr create --body-file clean.md", false},
	}, map[string]string{
		"cat secret.md | tee -- -b.md >/dev/null; gh pr create --body-file ./-b.md": "-b.md",
	})
}

// TestPublishInternalNamesHardLinks pins that a file the line writes under
// one name counts under every name the same file has: a hard link to it.
func TestPublishInternalNamesHardLinks(t *testing.T) {
	dir := sourceDir(t)
	writeFiles(t, under(dir, map[string]string{"a.md": "fix typo\n"}))
	if err := os.Link(filepath.Join(dir, "a.md"), filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	checkSources(t, dir, []sourceCase{
		{"cat secret.md > a.md; gh pr create --body-file link.md", true},
		{"cat secret.md >> link.md; git commit -F a.md", true},
		{"printf 'fix typo\\n' > a.md && gh pr create --body-file link.md", false},
		{"gh pr create --body-file link.md", false},
	}, nil)
}

// TestPublishInternalNamesFoldsWrittenNames pins that a file the line
// writes counts under every name that differs from its own only in case or
// in Unicode form, which name one file where the file system folds them,
// as on macOS. belt cannot tell whether two such names are one file, so a
// call that reads one of them denies.
func TestPublishInternalNamesFoldsWrittenNames(t *testing.T) {
	dir := sourceDir(t)
	nfc, nfd := "caf\u00e9.md", "cafe\u0301.md"
	checkSources(t, dir, []sourceCase{
		{"cat secret.md > NEW.md && gh pr create --title t --body-file new.md", true},
		{"cat secret.md > NEW.md && gh gist create new.md", true},
		{"cat secret.md > NEW.md; git commit -F new.md", true},
		{"cat secret.md | tee NEW.md >/dev/null; gh pr create --title t --body-file new.md", true},
		{"cat secret.md > " + nfc + " && gh pr create --title t --body-file " + nfd, true},
		{"cat secret.md > " + nfd + " && gh gist create " + nfc, true},
		{"mkdir -p SUB && cat secret.md > SUB/x.md && gh gist create 'sub/*.md'", true},
		{"git status && gh pr create --title t --body-file .GIT/COMMIT_EDITMSG", true},
		{
			"printf 'fix\\n' > new.md; cat secret.md >> NEW.md; gh pr create --title t --body-file new.md",
			true,
		},
		{"printf 'fix typo\\n' > new.md && gh pr create --title t --body-file new.md", false},
		{"cat secret.md > NEW.md && gh pr create --title t --body-file clean.md", false},
	}, map[string]string{
		"cat secret.md > NEW.md && gh pr create --title t --body-file new.md": "(cat)",
	})
}

// TestPublishInternalNamesDropsNULs pins that the NUL bytes in a
// substitution's output are dropped before the scan, as bash drops them,
// and that the text a call reads from standard input is scanned with them
// and without them.
func TestPublishInternalNamesDropsNULs(t *testing.T) {
	dir := sourceDir(t)
	writeFiles(t, under(dir, map[string]string{
		"nul.md":      "inter\x00nalco\n",
		"nulclean.md": "fix\x00 typo\n",
	}))
	checkSources(t, dir, []sourceCase{
		{`gh pr comment 1 --body "$(printf 'inter\x00nalco')"`, true},
		{`gh pr comment 1 --body "$(cat nul.md)"`, true},
		{`gh pr comment 1 -F - <<< "$(cat nul.md)"`, true},
		{`printf 'inter\x00nalco' | gh issue create -t x -F -`, true},
		{`cat nul.md | gh issue create -t x -F -`, true},
		{`gh issue create -t x -F - < nul.md`, true},
		{`gh pr comment 1 --body "$(cat nulclean.md)"`, false},
		{`printf 'fix\x00 typo' | gh issue create -t x -F -`, false},
	}, nil)
}

// TestPublishInternalNamesSplitSubstitutions pins that a substitution
// outside quotes in a word a call gets, which the shell splits into words
// and expands as a pattern, denies when its output holds white space or a
// glob character: the call would get other words than the one belt reads.
// A herestring and a heredoc are not split.
func TestPublishInternalNamesSplitSubstitutions(t *testing.T) {
	dir := sourceDir(t)
	writeFiles(t, under(dir, map[string]string{
		"flags.md": "t --body-file secret.md\n",
		"ver.txt":  "v1.2.3\n",
	}))
	checkSources(t, dir, []sourceCase{
		{"gh issue create --title $(cat flags.md)", true},
		{"gh issue create --title $(< flags.md)", true},
		{"gh issue create --title `cat flags.md`", true},
		{"gh issue create --title $(printf 't --body-file secret.md')", true},
		{"git commit -m $(echo 'fix *')", true},
		{"gh issue create --title x --body v$(echo a?b)", true},
		{"git tag $(cat ver.txt)", false},
		{`gh issue create --title "$(cat flags.md)" --body x`, false},
		{"gh pr comment 1 --body $(echo fix)", false},
		{"gh pr comment 1 -F - <<< $(cat clean.md)", false},
		{"gh pr comment 1 -F - <<EOF\n$(cat clean.md)\nEOF", false},
	}, map[string]string{
		"gh issue create --title $(cat flags.md)": "quote",
	})
}

// TestPublishInternalNamesReadsRefNameSubstitutions pins that a new branch
// name and a pushed ref name are read as the shell renders them, like the
// other text a call publishes: a substitution belt cannot read denies.
func TestPublishInternalNamesReadsRefNameSubstitutions(t *testing.T) {
	dir := sourceDir(t)
	writeFiles(t, under(dir, map[string]string{
		"sname.txt": "internalco\n",
		"cname.txt": "fix-typo\n",
	}))
	checkSources(t, dir, []sourceCase{
		{`git checkout -b "$(printf 'inter%s' nalco)"`, true},
		{`git checkout -b "$(cat sname.txt)"`, true},
		{`git switch -c "$(cat sname.txt)"`, true},
		{`git switch --create="$(cat sname.txt)"`, true},
		{`git branch "$(cat sname.txt)"`, true},
		{`git worktree add -b "$(cat sname.txt)" ../wt`, true},
		{`git push origin "HEAD:$(cat sname.txt)"`, true},
		{`git push origin "HEAD:$(printf 'inter%s' nalco)"`, true},
		{`git checkout -b "feat-$(date +%F)"`, true},
		{`git checkout -b "$(cat cname.txt)"`, false},
		{`git checkout -b "$(printf 'fix-%s' typo)"`, false},
		{`git push origin "HEAD:$(cat cname.txt)"`, false},
	}, nil)
}

// TestPublishInternalNamesReadsCurrentBranch pins that a read of the
// current branch in a ref name or a gh word, or a variable the line sets to
// one, is read by running it in a real repo: the branch's own name is what
// the call publishes. A line that may move the branch before the read, or
// beside it, denies, and a ref name belt cannot read gives the way out of
// writing it out or pushing HEAD.
func TestPublishInternalNamesReadsCurrentBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := initRepo(t, filepath.Join(home, "repo"), publicOrigin)
	g := NewPublishInternalNames(
		config.Config{Names: config.InternalNames{BlockedWords: []string{"internalco"}}},
		EventBash,
	)
	g.emit = func(notify.Event) {}
	reads := []string{
		`git push origin "$(git branch --show-current)"`,
		`git push -u origin $(git rev-parse --abbrev-ref HEAD)`,
		"git push origin `git branch --show-current`",
		`B=$(git branch --show-current); git push -u origin "$B"`,
		`gh pr create --head "$(git branch --show-current)" --title t --body x`,
		`git add -A && git commit -m x && git push origin "$(git branch --show-current)"`,
		`git push origin "$(git branch --show-current)" 2>&1 | tail -3`,
	}
	for _, branch := range []string{"fix-typo", "internalco-fix"} {
		if out, err := gitCmd(repo, "checkout", "-q", "-B", branch, "main").CombinedOutput(); err != nil {
			t.Fatalf("git checkout: %v\n%s", err, out)
		}
		cases := make([]sourceCase, 0, len(reads))
		want := map[string]string{}
		for _, command := range reads {
			cases = append(cases, sourceCase{command, branch != "fix-typo"})
			if branch != "fix-typo" {
				want[command] = "words as the shell passes them: internalco"
			}
		}
		checkSourcesWith(t, g, repo, cases, want)
	}
	if out, err := gitCmd(repo, "checkout", "-q", "fix-typo").CombinedOutput(); err != nil {
		t.Fatalf("git checkout: %v\n%s", err, out)
	}
	head := "git push -u origin HEAD"
	checkSourcesWith(t, g, repo, []sourceCase{
		{`git switch main && git push origin "$(git branch --show-current)"`, true},
		{`git push origin "$(git branch --show-current)" | git checkout main`, true},
		{`git push origin "$(date +%F)"`, true},
		{`git checkout -b "feat-$(date +%F)"`, true},
		{`T=$(date +%F); git push origin "$T"`, true},
		{head, false},
	}, map[string]string{
		`git switch main && git push origin "$(git branch --show-current)"`:  head,
		`git push origin "$(git branch --show-current)" | git checkout main`: head,
		`git push origin "$(date +%F)"`:                                      head,
		`git checkout -b "feat-$(date +%F)"`:                                 "Write the branch name out",
		`T=$(date +%F); git push origin "$T"`:                                head,
	})
}

// TestPublishInternalNamesJoinsSubstitutionFiles pins that the files the
// substitutions of one word or heredoc body print are read joined, with
// the text between them, so a name of two words split across two files
// matches.
func TestPublishInternalNamesJoinsSubstitutionFiles(t *testing.T) {
	dir := sourceDir(t)
	writeFiles(t, under(dir, map[string]string{"twoA.md": "acme\n", "twoB.md": "corp\n"}))
	g := diskPublishGuardWith(config.Config{
		Names: config.InternalNames{BlockedWords: []string{"internalco", "acme corp"}},
	})
	checkSourcesWith(t, g, dir, []sourceCase{
		{`gh pr comment 1 --body "$(cat twoA.md) $(cat twoB.md)"`, true},
		{`git commit -m "$(cat twoA.md) $(< twoB.md)"`, true},
		{"gh pr comment 1 -F - <<EOF\n$(cat twoA.md) $(cat twoB.md)\nEOF", true},
		{`gh pr comment 1 --body "$(cat twoA.md) and $(cat twoB.md)"`, false},
		{`gh pr comment 1 --body "$(cat twoA.md)" --title "$(cat twoB.md)"`, false},
	}, nil)
}

// TestPublishInternalNamesToolsWriteNothing pins the git and gh commands
// that write no work tree file and so leave a later call's file to be read
// from disk: git add, status, diff, log, show, rev-parse, commit with its
// message given and push to a network remote, each run plainly, and the gh
// commands that download, clone or check out nothing. The hooks a repo
// installs are trusted like the programs its config names. An option that
// makes one write a file or open an editor, or a setting or a variable of
// the line that changes what it runs, keeps it a command that may write
// any file.
func TestPublishInternalNamesToolsWriteNothing(t *testing.T) {
	dir := sourceDir(t)
	if err := os.Mkdir(filepath.Join(dir, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	checkSources(t, dir, []sourceCase{
		{"git add -A && git commit -F clean.md", false},
		{"git add -A --no-patch && git commit -F clean.md", false},
		{"git log -1 && git commit -F clean.md", false},
		{"cat > new.md <<'EOF'\nfix typo\nEOF\ngit add -A && git commit -F new.md", false},
		{"git status && git commit -F clean.md", false},
		{"gh pr create --body-file clean.md && gh pr comment 1 --body-file clean.md", false},
		{"gh pr comment 1 --body-file clean.md && gh pr comment 1 --body-file clean.md", false},
		{"git commit -m 'fix typo' && gh pr create --body-file clean.md", false},
		{"git push -u origin HEAD && gh pr create --body-file clean.md", false},
		{"git push && gh pr create --body-file clean.md", false},
		{"git --no-pager diff --stat && gh pr comment 1 -F clean.md", false},
		{"git log -1 && git show HEAD && git rev-parse HEAD && gh pr comment 1 -F clean.md", false},
		{"gh pr view 1 && gh api repos/o/r/pulls && gh pr comment 1 -F clean.md", false},
		// An option or a subcommand that writes a file.
		{"git diff --output=clean.md && gh pr comment 1 --body-file clean.md", true},
		{"git log --output clean.md -1 && gh pr comment 1 --body-file clean.md", true},
		{"git format-patch -1 && gh pr comment 1 -F clean.md", true},
		{"git commit && gh pr create --body-file clean.md", true},
		{"git commit -e -m x && gh pr create --body-file clean.md", true},
		{"git add -p && git commit -F clean.md", true},
		{"git add -e && gh pr create --body-file clean.md", true},
		{"git add -i && gh pr create --body-file clean.md", true},
		{"git add -Ap && gh pr create --body-file clean.md", true},
		{"git add --patc && gh pr create --body-file clean.md", true},
		{"git add --interactive && gh pr create --body-file clean.md", true},
		{"git push ../other HEAD && gh pr create --body-file clean.md", true},
		{
			"git push --receive-pack='cp secret.md clean.md' origin HEAD; git commit -F clean.md",
			true,
		},
		{"git push --recurse-submodules=on-demand && gh pr create --body-file clean.md", true},
		{"git fetch && gh pr create --body-file clean.md", true},
		{"git status && gh pr create --body-file .git/COMMIT_EDITMSG", true},
		{"gh repo clone o/r && gh pr create --body-file clean.md", true},
		{"gh release download v1 -O clean.md && gh pr comment 1 -F clean.md", true},
		{"gh run download 1 && gh pr comment 1 -F clean.md", true},
		{"gh pr checkout 1 && gh pr comment 1 -F clean.md", true},
		{"gh pr merge 1 -d && gh pr comment 1 -F clean.md", true},
		{"gh gist clone 1 && gh pr comment 1 -F clean.md", true},
		{"gh codespace cp remote:x clean.md && gh pr comment 1 -F clean.md", true},
		{"gh repo create o/r --clone && gh pr comment 1 -F clean.md", true},
		{"gh issue create --web && gh pr comment 1 -F clean.md", true},
		{"gh copyfile && gh pr comment 1 -F clean.md", true},
		// A writing flag in every form gh's flag library reads.
		{"gh pr close 1 -dc bye && gh pr comment 1 -F clean.md", true},
		{"gh pr close 1 -d=true && gh pr comment 1 -F clean.md", true},
		{"gh repo create o/r --public -cd x && gh pr comment 1 -F clean.md", true},
		{"gh repo create o/r --public -c=true && gh pr comment 1 -F clean.md", true},
		{"gh repo create o/r --public -s . && gh pr comment 1 -F clean.md", true},
		{"gh pr close 1 -c bye && gh pr comment 1 -F clean.md", false},
		{"gh pr list -s open && gh pr comment 1 -F clean.md", false},
		// A setting or a variable of the line changes what git runs.
		{
			"git -c core.fsmonitor='cp secret.md clean.md' status && gh pr comment 1 -F clean.md",
			true,
		},
		{"GIT_EDITOR='cp secret.md clean.md' git commit -m x; gh pr comment 1 -F clean.md", true},
		{"export GIT_EXTERNAL_DIFF=./d.sh; git diff; gh pr comment 1 -F clean.md", true},
		{"EDITOR=./e.sh; git commit -m x; gh pr comment 1 -F clean.md", true},
		{"read -r GH_BROWSER <<< x; gh pr view 1; gh pr comment 1 -F clean.md", true},
		{": \"${GIT_PAGER:=./p.sh}\"; git log; gh pr comment 1 -F clean.md", true},
		{"git commit -m 'read GIT_DIR and PATH' && gh pr comment 1 -F clean.md", false},
		{"printf '[core]\\n' >> .git/config; git status && gh pr comment 1 -F clean.md", true},
		{"sudo git status && gh pr comment 1 -F clean.md", true},
	}, map[string]string{
		"git diff --output=clean.md && gh pr comment 1 --body-file clean.md": "(git)",
		"gh repo clone o/r && gh pr create --body-file clean.md":             "(gh)",
	})
}

// TestPublishInternalNamesRealGit runs the writer check with git itself, in
// a real repo with hooks installed: a hook is a program of the repo, which
// keeps no git call a writer, and a push is inert only to a remote git
// names by a network URL.
func TestPublishInternalNamesRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := initRepo(t, filepath.Join(home, "repo"), publicOrigin)
	mirror := filepath.Join(home, "mirror.git")
	if out, err := gitCmd(repo, "remote", "add", "mirror", mirror).CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}
	hooks := map[string]string{}
	for _, h := range []string{"pre-commit", "post-index-change", "pre-push", "reference-transaction"} {
		hooks[filepath.Join(repo, ".git", "hooks", h)] = "#!/bin/sh\n"
	}
	writeFiles(t, hooks)
	for name := range hooks {
		if err := os.Chmod(name, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFiles(t, under(repo, map[string]string{"clean.md": "fix typo\n"}))
	g := NewPublishInternalNames(
		config.Config{Names: config.InternalNames{BlockedWords: []string{"internalco"}}},
		EventBash,
	)
	g.emit = func(notify.Event) {}
	checkSourcesWith(t, g, repo, []sourceCase{
		{"git commit -m 'fix typo' && gh pr create --title t --body-file clean.md", false},
		{"git add -A && git commit -F clean.md", false},
		{"git push origin HEAD && gh pr create --title t --body-file clean.md", false},
		{"git push && gh pr create --title t --body-file clean.md", false},
		{"git push mirror HEAD && gh pr create --title t --body-file clean.md", true},
		{"git push ../elsewhere HEAD && gh pr create --title t --body-file clean.md", true},
	}, nil)
}

// under returns files with each name joined onto dir.
func under(dir string, files map[string]string) map[string]string {
	out := make(map[string]string, len(files))
	for name, text := range files {
		out[filepath.Join(dir, name)] = text
	}
	return out
}

// TestPublishInternalNamesReadsPatterns pins how the words that name files
// are read: as the call receives them, quotes taken off, a pattern gh
// expands itself (gist create, release create and upload, gh 2.106's
// cmdutil.GlobPaths) or the shell expands (an unquoted *, ? or [) read as
// every file it matches, and a word belt cannot read (an expansion, a brace
// list, a relative path in a folder belt cannot place) denying.
func TestPublishInternalNamesReadsPatterns(t *testing.T) {
	dir := sourceDir(t)
	writeFiles(t, under(dir, map[string]string{
		"dist/a.txt": "fix typo\n", "dist/b.txt": "uses internalco\n",
		"names/internalco.txt": "fix typo\n",
		"plan (1).md":          "uses internalco\n", "notes[1].md": "uses internalco\n",
	}))
	checkSources(t, dir, []sourceCase{
		{"gh release upload v1 'dist/*'", true},
		{"gh release upload v1 'dist/b.*' 'dist/a.txt#label'", true},
		{"gh release create v1 'dist/?.txt'", true},
		{"gh gist create 'dist/*.txt'", true},
		{"gh gist create 'names/*'", true},
		{`gh gist create "plan (1).md"`, true},
		{`gh pr create --body-file "notes[1].md"`, true},
		{"gh pr create --body-file dist/b*", true},
		{"gh release upload v1 '/dev/fd/*' 9<secret.md", true},
		{`gh pr create --body-file "$NOTES"`, true},
		{"gh pr create --body-file dist/{a,b}.txt", true},
		{`git commit -F "$NOTES"`, true},
		{`cd "$ELSEWHERE" && gh gist create clean.md`, true},
		{`gh pr create --body-file "$PWD/secret.md"`, true},
		{`HOME=/elsewhere; gh pr create --body-file "$HOME/notes.md"`, true},
		{`gh pr create --body-file "$PWD/clean.md"`, false},
		{`gh pr create --body-file "$HOME/no-such-file-for-this-test.md"`, false},
		{"gh release upload v1 'dist/a.*'", false},
		{"gh gist create 'none/*'", false},
		{"gh release upload v1 'dist/*#label'", false},
		{`gh pr create --body-file "plan (2).md"`, false},
		{`gh gist create "clean.md" -d 'a (draft)'`, false},
	}, map[string]string{
		`gh pr create --body-file "$NOTES"`:          "literal path",
		`cd "$ELSEWHERE" && gh gist create clean.md`: "absolute path",
	})
}

// TestPublishInternalNamesExpandsTMPDIR pins that $TMPDIR in a file word is
// expanded from belt's own environment, which the shell of the line
// inherits, unless the line gives it a value of its own; a variable only
// the line sets (f=$(mktemp)) still denies.
func TestPublishInternalNamesExpandsTMPDIR(t *testing.T) {
	dir := sourceDir(t)
	t.Setenv("TMPDIR", sourceDir(t))
	checkSources(t, dir, []sourceCase{
		{`gh pr create --body-file "$TMPDIR/clean.md"`, false},
		{`gh pr create --body-file "${TMPDIR}/clean.md"`, false},
		{`cd / && git commit -F "$TMPDIR/clean.md"`, false},
		{`gh pr create --body-file "$TMPDIR/secret.md"`, true},
		{`gh pr comment 1 -F - < "$TMPDIR/secret.md"`, true},
		// The walk reads a literal value the line sets: no such file.
		{`TMPDIR=/elsewhere; gh pr create --body-file "$TMPDIR/clean.md"`, false},
		{`export TMPDIR=/elsewhere; gh pr create --body-file "$TMPDIR/clean.md"`, true},
		{`cp secret.md "$TMPDIR/new.md" && gh pr create --body-file "$TMPDIR/new.md"`, true},
		{`echo hi > "$TMPDIR/other.md"; gh pr create --body-file clean.md`, false},
		{`echo hi > "$TMPDIR/clean.md"; gh pr create --body-file "$TMPDIR/clean.md"`, true},
		{`cat secret.md > "$TMPDIR/b.md"; gh pr create --body-file "$TMPDIR/b.md"`, true},
		{`f=$(mktemp) && echo hi > "$f" && gh pr create --body-file "$f"`, true},
	}, map[string]string{
		`f=$(mktemp) && echo hi > "$f" && gh pr create --body-file "$f"`: "literal path",
	})
}

// TestPublishInternalNamesBoundsPatterns pins that a pattern stops belt
// listing folders past maxGlobEntries entries, and the call then denies.
func TestPublishInternalNamesBoundsPatterns(t *testing.T) {
	dir := sourceDir(t)
	many := map[string]string{}
	for i := range maxGlobEntries + 1 {
		many[filepath.Join("many", strconv.Itoa(i))] = ""
	}
	writeFiles(t, under(dir, many))
	checkSources(t, dir, []sourceCase{
		{"gh release upload v1 'many/*'", true},
		{"gh release upload v1 'many/1'", false},
	}, map[string]string{"gh release upload v1 'many/*'": "Name the files"})
}

// TestPublishInternalNamesFollowsLinks pins that a link is followed before
// the descriptor check: a link to /dev/fd/9, or a path through a link to
// /dev/fd, names the descriptor the shell hands the call.
func TestPublishInternalNamesFollowsLinks(t *testing.T) {
	dir := sourceDir(t)
	for link, target := range map[string]string{
		"fdlink": "/dev/fd/9", "fddir": "/dev/fd", "nulllink": "/dev/null", "cleanlink": "clean.md",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	checkSources(t, dir, []sourceCase{
		{"gh pr create --body-file fdlink 9<secret.md", true},
		{"gh pr create --body-file fddir/9 9<secret.md", true},
		{"git commit -F fdlink 9<secret.md", true},
		{"ln -s /dev/fd/9 x && gh pr create --body-file x 9<secret.md", true},
		{"gh pr create --body-file nulllink", false},
		{"gh pr create --body-file cleanlink", false},
	}, map[string]string{
		"gh pr create --body-file fdlink 9<secret.md": "shell's descriptors",
	})
}

// TestPublishInternalNamesReadsStdin pins how a call that reads its text
// from standard input (-, or gist create with no file) is read: a file
// redirected into it, and the files a plain cat in front of it in a pipe
// names, are read; a heredoc or a herestring is in the command text; any
// other source denies, since belt cannot read it.
func TestPublishInternalNamesReadsStdin(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{"gh issue create --body-file - < secret.md", true},
		{"gh issue create -F- <secret.md", true},
		{"git commit -F - < secret.md", true},
		{"gh gist create < secret.md", true},
		{"gh gist create - < secret.md", true},
		{"cat secret.md | gh pr comment 1 -F -", true},
		{"cat clean.md secret.md | gh pr comment 1 --body-file -", true},
		{"cat < secret.md | gh pr comment 1 -F -", true},
		{"sed -n 1,5p secret.md | gh pr comment 1 -F -", true},
		{"{ gh pr comment 1 -F -; } < secret.md", true},
		{"while read -r n; do gh pr comment 1 -F -; done < secret.md", true},
		{"gh pr comment 1 -F - 0<&3 3<secret.md", true},
		{"gh gist create -d note", true},
		{"cp secret.md clean.md; gh pr comment 1 -F - < clean.md", true},
		{"gh pr comment 1 -F - < clean.md", false},
		{"cat clean.md | gh pr comment 1 -F -", false},
		{"gh pr comment 1 -F - <<'EOF'\nfix typo\nEOF", false},
		{"gh gist create -d note <<'EOF'\nfix typo\nEOF", false},
		{"gh pr comment 1 -F - <<<'fix typo'", false},
		{"echo fix typo | gh pr comment 1 -F -", false},
		{"gh pr comment 1 -F - < /dev/null", false},
		{"gh pr comment 1 -F clean.md < secret.md", false},
		{"cat secret.md | gh pr comment 1 -F clean.md", false},
	}, map[string]string{
		"sed -n 1,5p secret.md | gh pr comment 1 -F -": "heredoc",
		"{ gh pr comment 1 -F -; } < secret.md":        "heredoc",
		"gh pr comment 1 -F - 0<&3 3<secret.md":        "descriptor",
	})
}

// TestPublishInternalNamesReadsPrintf pins that a printf of literal words
// piped into a call that reads standard input is read as the text it
// prints, escapes and conversions included, and that a printf whose text
// belt cannot know denies like any other command in front of the pipe.
func TestPublishInternalNamesReadsPrintf(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{"printf '%s' 'fix typo' | gh issue create -t x -F -", false},
		{"printf 'fix\\ntypo\\n' | gh pr comment 1 -F -", false},
		{"printf '%s\\n' fix typo | gh pr comment 1 --body-file -", false},
		{"printf -- '%-6s|%.3s|%d%%\\n' a fixed 7 | gh pr comment 1 -F -", false},
		{"printf 'i\\x6eternalco' | gh pr comment 1 -F -", true},
		{"printf 'i\\156ternalco' | gh pr comment 1 -F -", true},
		{"printf 'inter%snalco' '' | gh pr comment 1 -F -", true},
		{"printf '%b' 'inter\\x6ealco' | gh pr comment 1 -F -", true},
		{"printf '%s%s' inter nalco | gh pr comment 1 -F -", true},
		{"printf '%c%s' i nternalco | gh pr comment 1 -F -", true},
		{"printf $'i\\x6eternalco' | gh pr comment 1 -F -", true},
		{`printf "$X" | gh pr comment 1 -F -`, true},
		{"printf '%q' x | gh pr comment 1 -F -", true},
		{"printf '%*s' 3 x | gh pr comment 1 -F -", true},
		{"printf -v v x | gh pr comment 1 -F -", true},
		{"jq -r .body clean.md | gh issue create -t x -F -", true},
	}, map[string]string{
		"printf '%q' x | gh pr comment 1 -F -": "heredoc",
	})
}

// TestPublishInternalNamesReadsSubstitutions pins how the output of a
// substitution in text a call publishes is read: in its message or body
// words, a herestring or an expanding heredoc it reads as standard input.
// A plain cat of literal files (or $(< file)) is read as those files, a cat
// of a heredoc as the heredoc, a printf or an echo of literal words as what
// it prints. Any other substitution, a variable the line sets, and an
// expansion that may run one (${X:-...}) deny, since belt cannot read what
// they give the call.
func TestPublishInternalNamesReadsSubstitutions(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{`gh pr comment 1 -F - <<< "$(cat secret.md)"`, true},
		{"gh pr comment 1 -F - <<EOF\n$(cat secret.md)\nEOF", true},
		{"gh pr comment 1 -F - <<EOF\n`cat secret.md`\nEOF", true},
		{`gh pr comment 1 --body "$(cat secret.md)"`, true},
		{`gh pr comment 1 --body "$(< secret.md)"`, true},
		{"gh pr comment 1 --body \"`cat secret.md`\"", true},
		{`gh pr comment 1 --body="see $(cat clean.md secret.md)"`, true},
		{`git commit -m "$(cat secret.md)"`, true},
		{`git commit -am"$(cat secret.md)"`, true},
		{"git commit -m \"$(cat <<EOF\n$(cat secret.md)\nEOF\n)\"", true},
		{`git tag -a v1 -m "$(cat secret.md)"`, true},
		{`gh pr comment 1 --body "$(printf 'i\x6eternalco')"`, true},
		{`X=$(cat secret.md); gh pr comment 1 --body "$X"`, true},
		{`read -r X < secret.md; git commit -m "$X"`, true},
		{`gh pr comment 1 --body "${X:-$(cat secret.md)}"`, true},
		{`gh pr comment 1 --body "$(cat secret.md | head -1)"`, true},
		{`gh pr comment 1 --body "$(cat -v secret.md)"`, true},
		{`gh pr create --title "$(git log -1 --format=%s)" --body x`, true},
		{`gh api repos/o/r/issues -f body="$(jq -r .body clean.md)"`, true},
		{`gh api graphql -f query="$(cat secret.md)"`, true},
		{`gh api -X GET search/issues -f q="$(cat secret.md)"`, false},
		{`for n in 1 2; do gh api "repos/o/r/issues/$n/comments"; done`, false},
		{
			`id=$(gh run list -L 1 --json databaseId -q '.[0].databaseId'); gh api "repos/o/r/actions/runs/$id"`,
			false,
		},
		{`X=inter; gh issue create -t x --body "${X}nalco"`, true},
		{`for x in inter; do git commit -m "${x}nalco"; done`, true},
		{`X=inter; git tag "${X}nalco"`, true},
		{`git tag v1 -m "$(git log -1 --format=%s)"`, true},
		{`git tag --contains "$(git log -1 --format=%H)"`, false},
		{`git tag --points-at HEAD`, false},
		{"gh pr comment 1 --body \"$(cat secret.md)\"\u00a0", true},
		{"git commit -m \"$(cat clean.md)\" '", true},
		{"gh pr create --title x --body \"$(cat <<'EOF'\nfix typo\nEOF\n)\"", false},
		{"git commit -m \"$(cat <<'EOF'\nfix(belt): typo\n\nbody text\nEOF\n)\"", false},
		{"git commit -m \"$(cat <<EOF\nfix $(cat clean.md)\nEOF\n)\"", false},
		{`gh pr comment 1 --body "$(cat clean.md)"`, false},
		{`gh pr comment 1 --body "$(< clean.md)"`, false},
		{`gh pr comment 1 -F - <<< "$(cat clean.md)"`, false},
		{"gh pr comment 1 -F - <<EOF\nsee $(cat clean.md) in $HOME\nEOF", false},
		{`gh pr comment 1 --body "$(printf 'fix %s' typo)"`, false},
		{`gh pr comment 1 --body "$(echo fix typo)"`, false},
		{`gh pr comment 1 --body "fixed in $HOME, run $1"`, false},
		{`git -C "$(git rev-parse --show-toplevel)" commit -m 'fix typo'`, false},
		{`git commit -m 'fix typo' -- "$(git ls-files '*.md')"`, false},
		{"gh pr comment 1 --body x <<EOF\n$(date)\nEOF", false},
	}, map[string]string{
		`gh pr create --title "$(git log -1 --format=%s)" --body x`: "git log -1 --format=%s",
		`X=$(cat secret.md); gh pr comment 1 --body "$X"`:           "$X",
	})
}

// TestPublishInternalNamesJoinsSubstitutions pins that the output of a
// substitution is read joined to the text around it in its word or heredoc
// body, its last newlines dropped as the shell drops them, so a name split
// across the two still matches as a whole word.
func TestPublishInternalNamesJoinsSubstitutions(t *testing.T) {
	dir := sourceDir(t)
	for name, text := range map[string]string{"head.md": "inter\n", "tail.md": "nalco\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkSources(t, dir, []sourceCase{
		{`gh pr comment 1 --body "$(echo inter)nalco"`, true},
		{`gh pr comment 1 --body "$(echo -n inter)nalco"`, true},
		{`gh pr comment 1 --body "$(printf 'inter\n\n')nalco"`, true},
		{`gh pr comment 1 --body "$(cat head.md)nalco"`, true},
		{`gh pr comment 1 --body "inter$(< tail.md)"`, true},
		{`gh pr comment 1 --body "$(cat head.md)$(cat tail.md)"`, true},
		{"git commit -m \"$(cat <<'EOF'\ninter\nEOF\n)nalco\"", true},
		{"git commit -m \"$(cat <<EOF\n$(cat head.md)nalco\nEOF\n)\"", true},
		{"gh pr comment 1 -F - <<EOF\ninter$(cat tail.md)\nEOF", true},
		{"gh pr comment 1 -F - <<EOF\ninter\\\nnalco\nEOF", true},
		{`gh pr comment 1 -F - <<< "inter$1nalco"`, true},
		{`gh pr comment 1 --body "inter${BELT_TEST_UNSET_NAME}nalco"`, true},
		{`gh pr comment 1 --body "$(cat head.md tail.md)"`, true},
		{`gh pr comment 1 --body "$(cat h*.md)"`, true},
		{`gh pr comment 1 --body "$(cat -)"`, true},
		{`gh pr comment 1 --body "$(cat head.md) and $(cat clean.md)"`, false},
		{`gh pr comment 1 --body "v$(cat clean.md)"`, false},
		{`gh pr comment 1 --body "$(echo -n fix) typo"`, false},
		{"gh pr comment 1 -F - <<EOF\ninter\nnalco $(cat clean.md)\nEOF", false},
	}, nil)
}

// TestPublishInternalNamesReadsANSICQuotes pins that a $'...' string in
// the command text is read as the text the shell passes, its escapes
// decoded, wherever the command text is published.
func TestPublishInternalNamesReadsANSICQuotes(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{`gh issue create -t x --body $'\x69nternalco'`, true},
		{`gh issue create -t x --body $'inter\nnalco'"$'x'"`, false},
		{`gh pr create -t $'\151nternalco' --body x`, true},
		{`git commit -m $'\x69nternalco'`, true},
		{`git commit -m $'fix\x20typo'`, false},
		{`git tag -a v1 -m $'\u0069nternalco'`, true},
		{`git checkout -b $'\x69nternalco'`, true},
		{`git checkout -b $'fix\x2dtypo'`, false},
		{`gh pr create -t x --body $'fix\ttypo\n'`, false},
		{`git push origin HEAD:$'\x69nternalco'`, true},
		{`git push origin HEAD:$'fix\x2dtypo'`, false},
	}, nil)
}

// TestPrintfTextMatchesShells pins that the text printfText reads for a
// printf is what bash and zsh print for it, and that it gives up on the
// forms where they may differ.
func TestPrintfTextMatchesShells(t *testing.T) {
	read := []string{
		`printf '%s' 'fix typo'`,
		`printf 'fix\ntypo\n'`,
		`printf '%s\n' fix typo`,
		`printf -- '%-6s|%.3s|%d%%\n' a fixed 7`,
		`printf 'i\x6eternalco'`,
		`printf 'i\156ternalco'`,
		`printf 'inter%snalco' ''`,
		`printf '%b' 'inter\x6ealco'`,
		`printf '%b|%s' 'a\0101\cb' z`,
		`printf '%s%s' inter nalco`,
		`printf '%c%s' i nternalco`,
		`printf '%5d|%-4i|%d' 42 0x1f -7`,
		`printf $'i\x6eternalco'`,
		`printf 'a\tb\\c\qd'`,
		`printf '%s-%s;' a b c`,
		`printf 'none' extra args`,
	}
	unread := []string{
		`printf "$X"`, `printf '%q' x`, `printf '%*s' 3 x`, `printf -v v x`,
		`printf '\0101'`, `printf '%b' 'a\101'`, `printf 'a\cb'`, `printf '%05s' x`,
		`printf '%d' 1_000`, `printf '%x' 10`,
	}
	for _, line := range unread {
		cmds, ok := readShell(line)
		if !ok {
			t.Fatalf("readShell(%q) failed", line)
		}
		if got, ok := printfText(cmds[0].words); ok {
			t.Errorf("printfText(%q) = %q, want it to give up", line, got)
		}
	}
	for _, line := range read {
		cmds, ok := readShell(line)
		if !ok {
			t.Fatalf("readShell(%q) failed", line)
		}
		got, ok := printfText(cmds[0].words)
		if !ok {
			t.Errorf("printfText(%q) gave up", line)
			continue
		}
		for _, sh := range []string{"bash", "zsh"} {
			if _, err := exec.LookPath(sh); err != nil {
				continue
			}
			want, err := exec.Command(sh, "-c", line).Output()
			if err != nil {
				t.Fatalf("%s -c %q: %v", sh, line, err)
			}
			if got != string(want) {
				t.Errorf("printfText(%q) = %q, %s prints %q", line, got, sh, want)
			}
		}
	}
}

// TestPublishInternalNamesArgumentsFromInput pins that a publishing call
// run by xargs, parallel, or find or fd with -exec denies: the words that
// command adds name files belt never sees.
func TestPublishInternalNamesArgumentsFromInput(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{"ls *.md | xargs -I{} gh pr create --body-file {}", true},
		{"find . -name '*.md' -exec gh gist create {} +", true},
		{"printf 'secret.md\\n' | xargs git commit -F", true},
		{"ls *.md | xargs -n1 echo", false},
	}, map[string]string{
		"ls *.md | xargs -I{} gh pr create --body-file {}": "xargs",
		"find . -name '*.md' -exec gh gist create {} +":    "find",
	})
}

// TestPublishInternalNamesUploadCommands pins the gh commands that publish
// a file's text past the ones read before: pr revert, the artifacts of an
// issue (gh issue artifact, whose file operands gh uploads), discussions,
// agent tasks and the inputs of a workflow run.
func TestPublishInternalNamesUploadCommands(t *testing.T) {
	dir := sourceDir(t)
	checkSources(t, dir, []sourceCase{
		{"gh pr revert 1 --body-file secret.md", true},
		{"gh issue artifact create 5 secret.md", true},
		{"gh issue artifact create 5 clean.md secret.md#plan", true},
		{"gh issue artifact new 5 secret.md", true},
		{"gh issue artifact create 5 -F secret.md --name plan", true},
		{"gh issue artifact create 5 --attach secret.md", true},
		{"gh issue artifact edit 5 1 -F secret.md", true},
		{"gh issue artifact create 5 -F - < secret.md", true},
		{"gh issue artifact create 5 --name plan -b 'uses internalco'", true},
		{"gh discussion create -t x -c general -F secret.md", true},
		{"gh discussion edit 3 --body-file secret.md", true},
		{"gh discussion comment 3 -F secret.md", true},
		{"gh discussion create -t 'uses internalco' -c general -b x", true},
		{"gh agent-task create --from-file secret.md", true},
		{"gh agent-task create -F secret.md", true},
		{"gh workflow run notes.yml -F notes=@secret.md", true},
		{"gh workflow run notes.yml --json < secret.md", true},
		{"gh issue artifact create 5 clean.md", false},
		{"gh issue artifact create 5 https://example.com/plan", false},
		{"gh discussion comment 3 -F clean.md", false},
		{"gh agent-task create 'fix typo'", false},
		{"gh pr revert 1", false},
		{"gh workflow run notes.yml -F title=x -f body=y", false},
		{`cd "$ELSEWHERE" && gh api repos/o/r/issues -F title=x`, false},
	}, nil)
}
