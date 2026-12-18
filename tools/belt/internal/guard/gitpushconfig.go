package guard

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// This file reads the config git maps a push through when it runs:
// push.default, remote.<name>.push, remote.<name>.mirror and
// branch.<name>.merge, from every file git reads in the push's directory.
// With that config set before the command, a bare push or a refspec with no
// :dst may land on a branch the command text does not name.

// pushConfigKeys selects those keys for git config --get-regexp. git prints
// a key's section and name in lower case and its subsection as written.
const pushConfigKeys = `^(push\.default|remote\..+\.(push|mirror)|branch\..+\.merge)$`

// pushConfig is what git config printed for pushConfigKeys, in the order git
// reads its files, so a key's last entry is the value git uses. failed marks
// a read that did not finish.
type pushConfig struct {
	entries []pushConfigEntry
	failed  bool
}

// pushConfigEntry is one key: valued is false for a key written with no =.
type pushConfigEntry struct {
	key, value string
	valued     bool
}

// gitPushConfig reads pushConfig in dir, or in the nearest directory above
// it that exists, since a command may cd into one it creates first. Exit
// status 1 means no key is set. Any other failure, or no answer within
// branchLookupTimeout, fails the read, and the guard then denies a push the
// config may map. A config read runs no hook.
func gitPushConfig(dir string) pushConfig {
	ctx, cancel := context.WithTimeout(context.Background(), branchLookupTimeout)
	defer cancel()
	out, status, err := runProofGitCode(
		ctx, existingAncestor(dir), nil, "config", "--null", "--get-regexp", pushConfigKeys,
	)
	switch {
	case err != nil || status > 1:
		return pushConfig{failed: true}
	case status == 1:
		return pushConfig{}
	}
	var c pushConfig
	for _, field := range nulFields(out) {
		key, value, valued := strings.Cut(field, "\n")
		c.entries = append(c.entries, pushConfigEntry{key: key, value: value, valued: valued})
	}
	return c
}

// mapsToDefault says why git, reading c, may send push to a default branch
// the command does not name, or returns "" when it sends it nowhere else.
// current is the branch checked out, which a bare push sends and a refspec
// that reads as the current branch names (gitPush.targetBranch).
func (c pushConfig) mapsToDefault(push gitPush, current string) string {
	if c.failed {
		return "belt could not read the git config that may map this push"
	}
	if !push.explicit {
		return c.defaultPushMaps(push, current)
	}
	for _, spec := range push.refspecs {
		if why := c.refspecMaps(push, spec, current); why != "" {
			return why
		}
	}
	return ""
}

// defaultPushMaps reads a push with no refspec the way do_push in git's
// builtin/push.c picks what it sends: a remote's mirror flag pushes every
// ref, and a remote's push refspecs (pushRefspecLands) take the place of
// push.default. A bare push names no remote, so every remote's entries
// count.
func (c pushConfig) defaultPushMaps(push gitPush, current string) string {
	if current == "" {
		return "belt could not read the branch this push sends"
	}
	for _, e := range c.remoteValues(push.remote, "mirror") {
		if !e.valued || !gitFalse(e.value) {
			return e.key + " is set, which mirrors every branch"
		}
	}
	for _, e := range c.remoteValues(push.remote, "push") {
		if pushRefspecLands(e.value) {
			return fmt.Sprintf("%s is %q", e.key, e.value)
		}
	}
	switch def, known := c.pushDefault(); {
	case !known:
		return unreadPushDefault(def)
	case def == "matching":
		return "push.default is matching, which pushes every branch both sides have"
	case def == "upstream":
		return c.upstreamMaps(push, current)
	}
	return ""
}

// refspecMaps reads one refspec the way set_refspecs in git's
// builtin/push.c maps a refspec with no :dst: through the remote's push
// refspecs (pushMapDests), else to the branch's upstream under push.default
// upstream. A refspec with a :dst, HEAD and a delete map nothing.
func (c pushConfig) refspecMaps(push gitPush, spec, current string) string {
	if push.del || !mappedRefspec(spec) {
		return ""
	}
	name := strings.TrimPrefix(spec, "+")
	if !plainRefspec(name) {
		name = current
	}
	switch name {
	case "":
		return "belt could not read the branch this push sends"
	case "HEAD", "@":
		return ""
	}
	refs := refspecRefs(name)
	for _, e := range c.remoteValues(push.remote, "push") {
		if slices.ContainsFunc(pushMapDests(e.value, refs), pushDestMayLand) {
			return fmt.Sprintf("%s is %q and maps %s", e.key, e.value, name)
		}
	}
	switch def, known := c.pushDefault(); {
	case !known:
		return unreadPushDefault(def)
	case def == "upstream":
		return c.upstreamMaps(push, refBranches(refs)...)
	}
	return ""
}

// upstreamMaps says why a push git sends to the upstream of one of branches
// may land on a default branch: a step in the command may set an upstream
// belt cannot read before the command runs (gitPush.setsUpstream), or
// branch.<name>.merge already names one.
func (c pushConfig) upstreamMaps(push gitPush, branches ...string) string {
	if push.setsUpstream {
		return "push.default is upstream, and a git branch, checkout, switch or worktree " +
			"step in this command may set the upstream it pushes to"
	}
	for _, b := range branches {
		for _, e := range c.values("branch." + b + ".merge") {
			if !e.valued || defaultBranches[destBranch(e.value)] {
				return fmt.Sprintf("push.default is upstream and %s is %q", e.key, e.value)
			}
		}
	}
	return ""
}

// unreadPushDefault names a push.default value git refuses.
func unreadPushDefault(value string) string {
	return fmt.Sprintf("push.default is %q, a value belt cannot read", value)
}

// pushDefaults are the push.default values git knows, tracking aside.
var pushDefaults = wordSet("simple current nothing matching upstream")

// pushDefault returns the push.default git uses, its last value: simple
// when none is set, and upstream for its old name tracking. known is false
// for a value git refuses, which it compares case for case, and for a key
// with no value.
func (c pushConfig) pushDefault() (value string, known bool) {
	e, ok := c.last("push.default")
	switch {
	case !ok:
		return "simple", true
	case !e.valued:
		return "", false
	case e.value == "tracking":
		return "upstream", true
	}
	return e.value, pushDefaults[e.value]
}

// values returns every entry of key, in the order git reads them.
func (c pushConfig) values(key string) []pushConfigEntry {
	var out []pushConfigEntry
	for _, e := range c.entries {
		if e.key == key {
			out = append(out, e)
		}
	}
	return out
}

// last returns the entry git uses for a key that takes one value.
func (c pushConfig) last(key string) (pushConfigEntry, bool) {
	all := c.values(key)
	if len(all) == 0 {
		return pushConfigEntry{}, false
	}
	return all[len(all)-1], true
}

// remoteValues returns the entries of remote.<remote>.<name>; with remote
// "", those of every remote.
func (c pushConfig) remoteValues(remote, name string) []pushConfigEntry {
	var out []pushConfigEntry
	for _, e := range c.entries {
		mid, ok := strings.CutPrefix(e.key, "remote.")
		if !ok {
			continue
		}
		if mid, ok = strings.CutSuffix(mid, "."+name); ok && mid != "" &&
			(remote == "" || mid == remote) {
			out = append(out, e)
		}
	}
	return out
}

// pushRefspecLands reports whether a remote.<name>.push value, used as the
// refspecs of a push that names none, may send a default branch: : pushes
// every branch both sides have, a value with no :dst pushes its source to
// the same name (HEAD, the branch checked out, aside), and one with a
// destination goes there (pushDestMayLand). A negative refspec (^) sends
// nothing.
func pushRefspecLands(value string) bool {
	v := strings.TrimPrefix(value, "+")
	switch {
	case strings.HasPrefix(v, "^"):
		return false
	case v == ":":
		return true
	case v == "HEAD" || v == "@":
		return false
	}
	if i := strings.LastIndex(v, ":"); i >= 0 {
		return pushDestMayLand(v[i+1:])
	}
	return pushDestMayLand(v)
}

// pushMapDests returns where one remote.<name>.push value maps each of refs,
// the full names a refspec may stand for, as query_refspecs in git's
// refspec.c does: an exact source maps to its destination, and a source
// pattern with one * maps to its destination with the matched text put in.
// A value with no destination, and a negative one, map nothing.
func pushMapDests(value string, refs []string) []string {
	v := strings.TrimPrefix(value, "+")
	i := strings.LastIndex(v, ":")
	if i <= 0 || strings.HasPrefix(v, "^") {
		return nil
	}
	src, dst := v[:i], v[i+1:]
	pre, post, pattern := strings.Cut(src, "*")
	var dests []string
	for _, ref := range refs {
		switch {
		case !pattern:
			if ref == src {
				dests = append(dests, dst)
			}
		case len(ref) >= len(pre)+len(post) && strings.HasPrefix(ref, pre) && strings.HasSuffix(ref, post):
			dests = append(dests, strings.Replace(dst, "*", ref[len(pre):len(ref)-len(post)], 1))
		}
	}
	return dests
}

// pushDestMayLand reports whether a push destination may name a default
// branch: one by name, the remote's HEAD, an empty one, or a pattern that
// may expand to one, which is any pattern but one under refs/ outside
// refs/heads/.
func pushDestMayLand(dst string) bool {
	switch {
	case dst == "" || dst == "HEAD" || dst == "@":
		return true
	case strings.Contains(dst, "*"):
		return !strings.HasPrefix(dst, "refs/") || strings.HasPrefix(dst, "refs/heads/")
	}
	return defaultBranches[destBranch(dst)]
}

// refRules are the full names git tries for a short ref name
// (ref_rev_parse_rules in git's refs.c); a push refspec's source matches
// one of them.
var refRules = []string{
	"%s", "refs/%s", "refs/tags/%s", "refs/heads/%s", "refs/remotes/%s", "refs/remotes/%s/HEAD",
}

// refspecRefs returns every full name a refspec source may stand for.
func refspecRefs(name string) []string {
	refs := make([]string, 0, len(refRules))
	for _, rule := range refRules {
		refs = append(refs, strings.Replace(rule, "%s", name, 1))
	}
	return refs
}

// refBranches returns the branch names among refs, the ones under
// refs/heads/, which alone have an upstream.
func refBranches(refs []string) []string {
	var branches []string
	for _, ref := range refs {
		if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok && !slices.Contains(branches, b) {
			branches = append(branches, b)
		}
	}
	return branches
}

// mayTrackBranch reports whether one step may create a branch with an
// upstream, as branch.autoSetupMerge does for a start point on a remote,
// or move or set one: git checkout and git switch in any form, git branch
// in any form but a listing (branchListing), and git worktree but its list
// form. A comment or a text body runs nothing.
func mayTrackBranch(s walkStep) bool {
	if s.prose {
		return false
	}
	c, ok := segmentGitCommand(s.tokens, s.dir)
	switch {
	case !ok:
		return false
	case c.sub == "branch":
		return !branchListing(c.args)
	case c.sub == "worktree":
		return len(c.args) == 0 || c.args[0] != "list"
	}
	return c.sub == "checkout" || c.sub == "switch"
}
