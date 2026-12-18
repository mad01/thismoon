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
//   - hook.<event>.enabled=false for post-index-change, post-merge,
//     reference-transaction and pre-auto-gc: git 2.54 added hooks defined
//     in config (hook.<name>.command), which core.hooksPath does not
//     reach, and git 2.55 added this switch that shuts every hook of one
//     event. These are all the events the commands csl runs fire: a status
//     that writes the index, and a pull's ref updates, merge and auto gc.
//     A git before 2.55 ignores the switch, and git 2.54 runs those hooks.
var overrides = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "protocol.ext.allow=never",
	"-c", "hook.post-index-change.enabled=false",
	"-c", "hook.post-merge.enabled=false",
	"-c", "hook.reference-transaction.enabled=false",
	"-c", "hook.pre-auto-gc.enabled=false",
}

// env is what every git csl runs adds to csl's own environment. git passes
// it on to every git it starts.
//
//   - GIT_NO_LAZY_FETCH=1: in a checkout whose config marks a promisor
//     remote, a read that needs an object the checkout lacks fetches it,
//     and the fetch runs the upload-pack or ssh command the checkout's own
//     config names for that remote. With this set, the read fails instead.
var env = []string{"GIT_NO_LAZY_FETCH=1"}

// Command returns the git command that runs args in dir with the
// overrides in front of them and env added to the environment. ctx stops
// it as exec.CommandContext does; a caller sets its own process group,
// cancel and wait delay on the result, and keeps Env as it is.
func Command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(overrides, args)...)
	cmd.Dir = dir
	cmd.Env = slices.Concat(cmd.Environ(), env)
	return cmd
}
