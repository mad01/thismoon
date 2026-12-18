package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestScriptDenyListNestedScripts pins that a script file a scanned script
// runs is read too, in the forms the call's own commands are read, up to
// the nesting limits.
func TestScriptDenyListNestedScripts(t *testing.T) {
	dir := t.TempDir()
	inner := writeScript(t, dir, "inner.sh", "kubectl delete pod x\n")
	writeScript(t, dir, "clean.sh", "echo hello\n")
	writeScript(t, dir, "data", "kubectl delete pod x\n")
	viaBash := writeScript(t, dir, "via-bash.sh", "bash "+inner+"\n")
	writeScript(t, dir, "via-sh.sh", "#!/bin/sh\nset -e\nsh inner.sh\n")
	writeScript(t, dir, "via-path.sh", "./inner.sh\n")
	writeScript(t, dir, "via-source.sh", "source inner.sh\n")
	writeScript(t, dir, "via-dot.sh", ". ./inner.sh\n")
	writeScript(t, dir, "via-stdin.sh", "bash < inner.sh\n")
	writeScript(t, dir, "via-sudo.sh", "if true; then sudo bash inner.sh; fi\n")
	writeScript(t, dir, "via-clean.sh", "bash clean.sh\n")
	writeScript(t, dir, "via-missing.sh", "bash missing.sh\n")
	writeScript(t, dir, "via-data.sh", "./data\n")
	writeScript(t, dir, "via-comment.sh", "# bash inner.sh\necho hi\n")
	writeScript(t, dir, "two-deep.sh", "bash via-bash.sh\n")
	writeScript(t, dir, "loop-a.sh", "bash loop-b.sh\n")
	writeScript(t, dir, "loop-b.sh", "bash loop-a.sh\n")
	writeScript(t, dir, "via-cat.sh", "cat inner.sh | bash\n")
	writeScript(t, dir, "via-head.sh", "if true; then head -n 5 inner.sh | sudo sh; fi\n")
	writeScript(t, dir, "via-cat-or.sh", "cat inner.sh || bash\n")
	writeScript(t, dir, "via-cat-inline.sh", "cat inner.sh | bash -c 'echo hi'\n")
	writeScript(t, dir, "via-cat-grep.sh", "cat inner.sh | grep kubectl\n")
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writeScript(t, sub, "own.sh", "kubectl delete pod x\n")
	writeScript(t, dir, "via-cat-sub.sh", "cat sub/own.sh | bash\n")
	besideOwn := writeScript(t, sub, "beside.sh", "cd \"$(dirname \"$0\")\"\nbash own.sh\n")
	elsewhere := t.TempDir()

	tests := []scriptDenyCase{
		{"bash runs a script that runs a denied one", "bash " + viaBash, "", true},
		{"control: the inner script alone denies", "bash " + inner, "", true},
		{"sh by a relative path", "bash via-sh.sh", dir, true},
		{"run by its path", "bash via-path.sh", dir, true},
		{"source", "bash via-source.sh", dir, true},
		{"dot source", "bash via-dot.sh", dir, true},
		{"stdin redirect", "bash via-stdin.sh", dir, true},
		{"behind a reserved word and a wrapper", "bash via-sudo.sh", dir, true},
		{"the outer script run by its path", "./via-bash.sh", dir, true},
		{"the outer script sourced", "source via-source.sh", dir, true},
		{"two files deep", "bash two-deep.sh", dir, true},
		{"from the script's own folder", "bash " + besideOwn, elsewhere, true},
		{"a cat piped into an interpreter", "bash via-cat.sh", dir, true},
		{
			"a cat of a file in a subfolder piped into an interpreter",
			"bash via-cat-sub.sh",
			dir,
			true,
		},
		{"a head piped into an interpreter behind a wrapper", "bash via-head.sh", dir, true},
		{"a cat before || feeds nothing", "bash via-cat-or.sh", dir, false},
		{"a cat piped into an inline script", "bash via-cat-inline.sh", dir, false},
		{"a cat piped into a filter", "bash via-cat-grep.sh", dir, false},
		{"a clean nested script", "bash via-clean.sh", dir, false},
		{"a missing nested script", "bash via-missing.sh", dir, false},
		{"a nested file with no shebang run by its path", "bash via-data.sh", dir, false},
		{"a nested run named in a comment", "bash via-comment.sh", dir, false},
		{"a loop of scripts ends", "bash loop-a.sh", dir, false},
	}
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: tt.cwd})
			if got := d != nil; got != tt.deny {
				t.Fatalf("deny = %v, want %v (denial: %+v)", got, tt.deny, d)
			}
			if d != nil && !strings.Contains(d.Reason, "kubectl delete") {
				t.Errorf("reason = %q, want it to name the entry", d.Reason)
			}
		})
	}
}

// TestScriptDenyListNestedExcludePaths pins that exclude_paths skips a
// nested script as it skips one the call runs itself.
func TestScriptDenyListNestedExcludePaths(t *testing.T) {
	dir, skipped := t.TempDir(), t.TempDir()
	inner := writeScript(t, skipped, "inner.sh", "kubectl delete pod x\n")
	outer := writeScript(t, dir, "outer.sh", "bash "+inner+"\n")
	cfg := scriptDenyConfig([]string{"kubectl delete"}, nil)
	toggle := cfg.Guards[ScriptDenyListID]
	toggle.ExcludePaths = []string{skipped}
	cfg.Guards[ScriptDenyListID] = toggle
	if d := NewScriptDenyList(cfg).Check(Input{Event: EventBash, Command: "bash " + outer}); d != nil {
		t.Fatalf("expected exclude_paths to skip the nested file, got %+v", d)
	}
}

// limitReason is the part of a denial that names a check's limits
// (overLimit).
const limitReason = "more script text than belt can check in time"

// checkLimitCase is one call a limit test runs: whether it denies, and
// whether for a limit (limitReason) or for the deny entry.
type checkLimitCase struct {
	name, command, cwd string
	deny, limit        bool
}

// runLimitCases checks each case with g.
func runLimitCases(t *testing.T, g *ScriptDenyList, cases []checkLimitCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: tt.cwd})
			if got := d != nil; got != tt.deny {
				t.Fatalf("deny = %v, want %v (denial: %+v)", got, tt.deny, d)
			}
			want := "kubectl delete"
			if tt.limit {
				want = limitReason
			}
			if d != nil && !strings.Contains(d.Reason, want) {
				t.Errorf("reason = %q, want it to name %q", d.Reason, want)
			}
		})
	}
}

// TestScriptDenyListNestedDepth pins the depth limit: a chain of
// maxScriptDepth files is read to its end, and a file one level deeper
// denies unread, clean or not. A missing one runs nothing.
func TestScriptDenyListNestedDepth(t *testing.T) {
	chain := func(files int, last string) string {
		dir := t.TempDir()
		if last != "" {
			writeScript(t, dir, fmt.Sprint(files, ".sh"), last)
		}
		for i := files - 1; i >= 1; i-- {
			writeScript(t, dir, fmt.Sprint(i, ".sh"), fmt.Sprintf("bash %d.sh\n", i+1))
		}
		return dir
	}
	const entry, clean = "kubectl delete pod x\n", "echo hi\n"
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	runLimitCases(t, g, []checkLimitCase{
		{
			name:    "the last file in reach",
			command: "bash 1.sh",
			cwd:     chain(maxScriptDepth, entry),
			deny:    true,
		},
		{name: "a clean chain in reach", command: "bash 1.sh", cwd: chain(maxScriptDepth, clean)},
		{
			name: "one file too deep", command: "bash 1.sh", cwd: chain(maxScriptDepth+1, entry),
			deny: true, limit: true,
		},
		{
			name: "a clean file too deep", command: "bash 1.sh", cwd: chain(maxScriptDepth+1, clean),
			deny: true, limit: true,
		},
		{name: "a missing file too deep", command: "bash 1.sh", cwd: chain(maxScriptDepth+1, "")},
	})
}

// shellFill is size bytes or a little more of shell lines a script holds:
// commands, quotes, pipes and nested runs of files that do not exist, none
// of them a deny entry.
func shellFill(size int) string {
	const lines = `if [ -f "$cfg" ]; then grep -E 'name|value' "$cfg" | sort -u > "$out/n.txt"; fi
for f in src/*.go; do printf '%s\n' "$f" | tee -a files.log; done
echo "deploy ${ENV:-dev}" && make build TARGET="$target" || echo "failed" >&2
awk -F: '{print $1}' /etc/passwd | head -n 3 | xargs -n1 echo
cat lib/missing.sh | bash; bash ./missing.sh && source missing-env.sh
sed -e 's/foo/bar/g' -e "s|$HOME|~|" notes.txt | wc -l
`
	return strings.Repeat(lines, size/len(lines)+1)
}

// TestScriptDenyListCheckBytes pins the byte budget: one check reads
// maxCheckBytes of script text in all, whether the call runs the files
// itself or a script runs them, and whether they hold comments or shell
// lines. A file the budget stops belt from reading in full denies.
func TestScriptDenyListCheckBytes(t *testing.T) {
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	comments := func(size int) string {
		line := "# " + strings.Repeat("x", 64<<10) + "\n"
		return strings.Repeat(line, size/len(line)+1)
	}
	type fill struct {
		name string
		text func(size int) string
	}
	var cases []checkLimitCase
	for _, f := range []fill{{"comments", comments}, {"shell lines", shellFill}} {
		for _, top := range []bool{false, true} {
			for _, tt := range []struct {
				name        string
				size        int
				deny, limit bool
			}{
				{name: "small files", size: 1, deny: true},
				{name: "files inside the budget", size: maxCheckBytes/2 - 128<<10, deny: true},
				{name: "files past the budget", size: maxCheckBytes / 2, deny: true, limit: true},
			} {
				runner := "a script"
				if top {
					runner = "the call"
				}
				dir := t.TempDir()
				var runs []string
				for i := range 2 {
					file := fmt.Sprint("fill", i, ".sh")
					writeScript(t, dir, file, f.text(tt.size))
					runs = append(runs, "bash "+file)
				}
				writeScript(t, dir, "inner.sh", "kubectl delete pod x\n")
				runs = append(runs, "bash inner.sh")
				command := strings.Join(runs, "; ")
				if !top {
					writeScript(t, dir, "outer.sh", strings.Join(runs, "\n")+"\n")
					command = "bash outer.sh"
				}
				cases = append(cases, checkLimitCase{
					name:    fmt.Sprintf("%s of %s run by %s", tt.name, f.name, runner),
					command: command, cwd: dir, deny: tt.deny, limit: tt.limit,
				})
			}
		}
	}
	dir := t.TempDir()
	writeScript(t, dir, "whole.sh", strings.Repeat("#", maxScriptSize-1)+"\n")
	writeScript(t, dir, "long.sh", strings.Repeat("#", maxScriptSize)+"\n")
	cases = append(cases,
		checkLimitCase{name: "one script of the whole budget", command: "bash whole.sh", cwd: dir},
		checkLimitCase{
			name: "one script past the budget", command: "bash long.sh", cwd: dir, deny: true, limit: true,
		},
	)
	runLimitCases(t, g, cases)
}

// TestScriptDenyListBash5Budget pins that the scan again for bash 5
// (ScriptDenyList.check) reads inside the check's one budget: a file the
// first scan read is not read again, what the first scan read counts
// against the second, and a file the budget stops it from reading keeps
// the denial the first scan found, so belt does not call a denial bash
// 3.2's alone on a reading it did not finish.
func TestScriptDenyListBash5Budget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CDPATH", "")
	dir := t.TempDir()
	writeScript(t, dir, "fill0.sh", strings.Repeat("#", maxCheckBytes/2)+"\n")
	writeScript(t, dir, "fill1.sh", strings.Repeat("#", maxCheckBytes/2)+"\n")
	writeScript(t, dir, "small.sh", "echo hi\n")
	writeScript(t, dir, "outer.sh", "bash fill0.sh\nbash bad.sh\n")
	writeScript(t, dir, "bad.sh", "kubectl delete pod x\n")
	message := "git commit -m \"$(cat <<'EOF'\ndon't let kubectl delete through\nEOF\n)\" -m \"it's done)\""
	// Only bash 3.2 runs outer.sh here: the first scan spends half the
	// budget on fill0.sh inside it, and the scan for bash 5 never reads
	// that file, so only a shared budget stops it at fill1.sh.
	early := fmt.Sprintf(earlyClose, "git commit -m", "bash outer.sh")
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	for _, tt := range []struct {
		command string
		bash32  bool
	}{
		{"bash fill0.sh; " + message, true},
		{"bash fill0.sh; " + message + "; bash small.sh", true},
		{"bash fill0.sh; " + message + "; bash fill1.sh", false},
		{early, true},
		{early + "; bash small.sh", true},
		{early + "; bash fill1.sh", false},
	} {
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: dir})
		switch {
		case d == nil:
			t.Errorf("Check(%q) passed, want a deny", tt.command)
		case strings.HasSuffix(d.Reason, bash32Hint) != tt.bash32:
			t.Errorf("Check(%q) reason %q, want bash32Hint %v", tt.command, d.Reason, tt.bash32)
		}
	}
}

// TestScriptDenyListNestedRunsLimit pins the run limit: a repeated nested
// run is looked at once, so it never reaches the limit, and once the check
// has looked at maxNestedRuns targets, a new one denies without a look.
func TestScriptDenyListNestedRunsLimit(t *testing.T) {
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	var cases []checkLimitCase
	for _, tt := range []struct {
		name             string
		repeats, targets int
		deny, limit      bool
	}{
		{name: "repeats count once", repeats: 20_000, deny: true},
		{name: "under the limit", targets: maxNestedRuns - 1, deny: true},
		{name: "at the limit", targets: maxNestedRuns, deny: true, limit: true},
		{name: "far past the limit", repeats: 20_000, targets: 2 * maxNestedRuns, deny: true, limit: true},
	} {
		dir := t.TempDir()
		writeScript(t, dir, "x", "data\n")
		writeScript(t, dir, "inner.sh", "kubectl delete pod x\n")
		var body strings.Builder
		body.WriteString(strings.Repeat("./x\n", tt.repeats))
		for i := range tt.targets {
			fmt.Fprintf(&body, "./missing%d\n", i)
		}
		body.WriteString("bash inner.sh\n")
		writeScript(t, dir, "outer.sh", body.String())
		cases = append(cases, checkLimitCase{
			name: tt.name, command: "bash outer.sh", cwd: dir, deny: tt.deny, limit: tt.limit,
		})
	}
	runLimitCases(t, g, cases)
}

// TestScriptDenyListFIFO pins that a FIFO a call or a script runs is passed
// over like a missing file: opening one for reading waits for a writer,
// which would hold the hook past its timeout.
func TestScriptDenyListFIFO(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"fifo.sh", "fifo"} {
		if err := syscall.Mkfifo(filepath.Join(dir, name), 0o644); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
	}
	writeScript(t, dir, "via-fifo.sh", "bash fifo.sh\n./fifo\n")
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	for _, command := range []string{"bash fifo.sh", "./fifo", "source fifo.sh", "bash via-fifo.sh"} {
		done := make(chan *Denial, 1)
		go func() { done <- g.Check(Input{Event: EventBash, Command: command, Cwd: dir}) }()
		select {
		case d := <-done:
			if d != nil {
				t.Errorf("Check(%q) = %+v, want it to pass", command, d)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Check(%q) still runs after 5s: it waits on the FIFO", command)
		}
	}
}

// TestScriptDenyListUnreadableScript pins that a regular script file belt
// cannot open denies, run by a call or by a script it runs: belt cannot
// tell what it runs. A missing script still passes.
func TestScriptDenyListUnreadableScript(t *testing.T) {
	dir := t.TempDir()
	locked := writeScript(t, dir, "locked.sh", "echo hello\n")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("a file with no read permission still reads (root?)")
	}
	writeScript(t, dir, "via-locked.sh", "bash locked.sh\n")
	g := NewScriptDenyList(scriptDenyConfig([]string{"kubectl delete"}, nil))
	for _, tt := range []struct {
		command string
		deny    bool
	}{
		{"bash locked.sh", true},
		{"bash via-locked.sh", true},
		{"bash missing.sh", false},
	} {
		d := g.Check(Input{Event: EventBash, Command: tt.command, Cwd: dir})
		switch {
		case tt.deny && (d == nil || !strings.Contains(d.Reason, "which belt cannot read")):
			t.Errorf("Check(%q) = %v, want the unreadable-script deny", tt.command, d)
		case !tt.deny && d != nil:
			t.Errorf("Check(%q) = %q, want it to pass", tt.command, d.Reason)
		}
	}
}
