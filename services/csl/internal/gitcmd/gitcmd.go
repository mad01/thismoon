// Package gitcmd builds every git command csl runs in a checkout. A
// checkout's own .git/config can name programs for git to start, and csl
// runs git in every checkout it indexes, on every search, sync and refresh.
// Command puts config overrides on each git command line, where they beat
// the checkout's own config, so the read commands and pulls csl runs start
// no program a checkout names.
package gitcmd

import (
	"context"
	"os/exec"
	"slices"
)

// overrides are the config values every git csl runs takes on its command
// line. git reads command-line config last, so these win over the
// checkout's own config and any file it includes, and git passes them on
// to the git it starts in a submodule.
//
//   - core.fsmonitor=false: status and ls-files start the fsmonitor hook
//     command this key names on each call.
//   - core.hooksPath=/dev/null: a status that rewrites the index runs the
//     post-index-change hook, and a pull runs post-merge and
//     reference-transaction, from the checkout's hooks directory.
//   - protocol.ext.allow=never: a pull from an ext:: remote runs the
//     command in its URL. git refuses ext unless config allows it, and a
//     checkout's own config can.
var overrides = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "protocol.ext.allow=never",
}

// Command returns the git command that runs args in dir with the
// overrides in front of them. ctx stops it as exec.CommandContext does; a
// caller sets its own process group, cancel and wait delay on the result.
func Command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(overrides, args)...)
	cmd.Dir = dir
	return cmd
}
