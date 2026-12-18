package repofind

import (
	"os"
	"os/exec"
	"slices"
)

// gitOverrides go in front of every git call GitCommand builds. A tree's
// own .git/config is written by whoever made the tree, and the scanner and
// the guard read trees the user did not make: a clone, a copied or
// extracted folder. Command-line config wins over every config file.
//
//   - core.fsmonitor=false: a command that reads the index (ls-files,
//     diff --cached) starts the hook command this key names.
//   - core.hooksPath=/dev/null: a read that refreshes the index runs the
//     post-index-change hook from the tree's hooks directory.
//   - hook.post-index-change.enabled=false: git 2.54 and later also run
//     hooks defined in config (hook.<name>.command with hook.<name>.event),
//     which core.hooksPath does not reach. The event switch turns off every
//     hook for the event; an older git ignores the key.
var gitOverrides = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "hook.post-index-change.enabled=false",
}

// gitNoLazyFetch keeps a partial clone from fetching a missing object from
// the tree's remote: the read fails instead of reaching the network.
const gitNoLazyFetch = "GIT_NO_LAZY_FETCH=1"

// GitCommand returns the git command that runs args in dir with
// gitOverrides in front of them and GIT_NO_LAZY_FETCH=1 added to the
// process environment. The rest of the environment passes through, so a
// hook's GIT_DIR and GIT_INDEX_FILE still reach git. The caller sets stdin,
// stdout and stderr and runs it.
func GitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", slices.Concat(gitOverrides, args)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitNoLazyFetch)
	return cmd
}
