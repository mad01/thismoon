package syncer

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/gitcmd"
)

// A checkout's own git config can name a program for a pull to start: the
// ssh command, a credential helper, a filter driver. A -c override would
// shut the same key in the user's global config too, so a pull reads the
// checkout's own config first and refuses the repo when it sets one of
// them; a sync reads it before the status that comes ahead of its pull.
// Global and system config are the user's own and never refuse.

// configReadTimeout bounds the read of a checkout's config before a pull.
// A var so tests can shrink it.
var configReadTimeout = 10 * time.Second

// errPullRefused marks a pull stopped before git fetched anything, because
// the repo's own config names a program for the pull to start or could not
// be read. It is never retried.
var errPullRefused = errors.New("pull refused")

// configEntry is one setting git config --list prints, with the scope git
// read it from: system, global, local, worktree or command.
type configEntry struct {
	scope, key, value string
}

// The core keys a pull runs as a program: the ssh command, the git://
// proxy, the password prompt, and the lister of an alternate's refs.
var coreProgramKeys = []string{"sshcommand", "gitproxy", "askpass", "alternaterefscommand"}

// The filter driver keys: a pull's checkout runs smudge or process, and a
// status runs clean or process on a file whose stat data changed. The
// refusal keeps them from the status and the pull of a sync; the status
// csl runs to index a repo has no such check and still runs them.
var filterProgramKeys = []string{"smudge", "clean", "process"}

// ownConfigRefusal reads the config git sees in dir and returns an
// errPullRefused that names the first setting of the repo's own that makes
// a pull start a program, or says why the config could not be read. It
// returns errPullCancelled when ctx stopped the read, and nil when the
// pull may run.
func ownConfigRefusal(ctx context.Context, dir string) error {
	entries, err := readConfig(ctx, dir)
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", errPullCancelled, ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errPullRefused, err)
	}
	if e, ok := refusedSetting(entries); ok {
		return fmt.Errorf(
			"%w: this repo's own git config sets %s; move it to the global git config",
			errPullRefused,
			e.key,
		)
	}
	return nil
}

// readConfig lists every setting git reads in dir with its scope. git runs
// through gitcmd, bounded by configReadTimeout.
func readConfig(ctx context.Context, dir string) ([]configEntry, error) {
	readCtx, cancel := context.WithTimeout(ctx, configReadTimeout)
	defer cancel()
	cmd := gitcmd.Command(readCtx, dir, "config", "--show-scope", "--null", "--list")
	cmd.WaitDelay = pullWaitDelay
	out, err := cmd.Output()
	if errors.Is(readCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf(
			"reading this repo's git config timed out after %s",
			configReadTimeout,
		)
	}
	if err != nil {
		detail := err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && strings.TrimSpace(string(exitErr.Stderr)) != "" {
			detail = firstFatalLine(string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("cannot read this repo's git config: %s", detail)
	}
	return parseConfigList(out), nil
}

// parseConfigList splits the output of git config --show-scope --null
// --list. Each setting is its scope and a NUL, then the key, a newline,
// the value and a NUL; a key with no value has no newline.
func parseConfigList(out []byte) []configEntry {
	fields := strings.Split(string(out), "\x00")
	var entries []configEntry
	for i := 0; i+1 < len(fields); i += 2 {
		key, value, _ := strings.Cut(fields[i+1], "\n")
		entries = append(entries, configEntry{scope: fields[i], key: key, value: value})
	}
	return entries
}

// refusedSetting returns the first of entries that the repo's own config
// sets (local or worktree scope, which takes in the files they include)
// and that names a program a pull starts. It returns false when none does.
func refusedSetting(entries []configEntry) (configEntry, bool) {
	for _, e := range entries {
		if (e.scope == "local" || e.scope == "worktree") && namesPullProgram(e.key, e.value) {
			return e, true
		}
	}
	return configEntry{}, false
}

// namesPullProgram reports whether key, set to value, names a program a
// pull starts. A key is section.name or section.subsection.name, and the
// subsection may hold dots, as a URL does.
func namesPullProgram(key, value string) bool {
	section, rest, _ := strings.Cut(strings.ToLower(key), ".")
	sub, name := "", rest
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		sub, name = rest[:i], rest[i+1:]
	}
	switch section {
	case "core":
		return sub == "" && slices.Contains(coreProgramKeys, name)
	case "credential":
		// A name runs git credential-<name>, a path runs that file and a
		// leading ! runs a shell; only an empty value, which clears the
		// list, runs nothing.
		return name == "helper" && value != ""
	case "remote":
		return sub != "" && name == "uploadpack"
	case "filter":
		return sub != "" && slices.Contains(filterProgramKeys, name)
	case "gpg":
		// gpg.program and gpg.<format>.program check a signed merge.
		return name == "program"
	case "submodule":
		return sub != "" && name == "update" && strings.HasPrefix(value, "!")
	case "alias":
		return isHelperAlias(sub, name)
	}
	return false
}

// isHelperAlias reports whether an alias key, alias.<name> or
// alias.<name>.command, defines git remote-<x> or git credential-<x>. A
// pull runs those for a remote helper and a credential helper, and git
// falls back to an alias when no such program is installed.
func isHelperAlias(sub, name string) bool {
	alias := name
	if sub != "" {
		if name != "command" {
			return false
		}
		alias = sub
	}
	return strings.HasPrefix(alias, "remote-") || strings.HasPrefix(alias, "credential-")
}
