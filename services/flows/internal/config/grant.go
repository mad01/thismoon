package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/mad01/thismoon/kit/access"
)

// Grant is what the steps of one sandboxed workflow reach beyond the
// default: every sandboxed step reads defaultRead and the config dir,
// writes the temp dirs, reaches loopback, and nothing else. A grant covers
// every step of its workflow and no other workflow.
type Grant struct {
	Hosts  []string // host, *.domain or host:port, as written; any host turns on TLS
	Reads  []string // absolute, clean paths, ~/ expanded
	Writes []string // absolute, clean paths, ~/ expanded; each is read too
}

// The values of a workflow's sandbox key. Left out, it is sandboxOn.
const (
	sandboxOn  = "on"
	sandboxOff = "off"
)

// defaultRead is the directory every sandboxed step reads besides the
// config dir: where the fleet's tools are installed.
const defaultRead = "~/code/bin"

// labelPrefix starts the srt-run label of a workflow's settings.
const labelPrefix = "flows."

// SandboxDir is the directory under the state dir that serve writes the
// settings of each sandboxed workflow to, as it starts.
const SandboxDir = "sandbox"

// localPeers are the loopback services a sandboxed step calls. Naming one
// turns on loopback, which every step keeps.
var localPeers = []string{"events"}

// The never-lists: what no grant may reach. They stop a step from changing
// what flows or the sandbox runs or trusts; they are not a list of
// secrets. An entry that starts with ~/ is under the home directory. Load
// adds this machine's own entries to them (grantRules), and checks each
// entry at its path and at the path its links lead to. Paths compare
// without case, as the Mac's file system does.
var (
	// neverReadAbove refuses a reads or writes path at or above an entry:
	// it would hand a step all that every tool keeps there.
	neverReadAbove = []string{"~/.config", "~/.local", "~/Library"}
	// neverReadReach refuses a reads or writes path at, above or inside an
	// entry.
	neverReadReach = []string{"~/.ssh"}
	// neverWriteReach refuses a writes path at, above or inside an entry:
	// besides the dirs of tools and their settings, the dirs that hold the
	// owner's apps, which run outside any sandbox, and /Users/Shared, which
	// every account of the Mac shares. Load adds the config dir, the
	// workflows dir, the state dir, the settings dir, the real directory of
	// each config file, each directory on PATH and the real directory of
	// each link in one, the install prefix of each of those directories
	// (installPrefix), installRoots, and the real directory of each link
	// among the dot entries of the home directory (dotLinks); and refuses a
	// writes path at or above the command of any step of any workflow, or
	// at or inside an entry of the home directory whose name starts with a
	// dot.
	neverWriteReach = []string{
		"~/.config", "~/.local", "~/Library", "~/.ssh", defaultRead,
		"~/Applications", "/Applications", "/Users/Shared",
	}
	// installRoots are where a Mac's tools are installed, with what they
	// load (libraries, a language's modules) and read (config) beside them:
	// Homebrew's two prefixes, named whether or not they are on PATH, and
	// the system's own roots. Every step's tools run from them, so a write
	// there would run in the steps of every workflow.
	installRoots = []string{"/opt/homebrew", "/usr/local", "/usr", "/System", "/Library", "/etc"}
	// prefixCodeDirs are the directories of an install prefix in the home
	// directory that its tools load or read: config (etc), libraries and a
	// language's modules (lib), helper programs (libexec), the module cache
	// of a GOPATH (pkg), and data and plugins (share). The rest of such a
	// prefix, such as the source trees beside a GOPATH's bin, is the
	// owner's own files and stays open to a grant.
	prefixCodeDirs = []string{"etc", "lib", "libexec", "pkg", "share"}
	// stepPath are the directories srt-run puts on every step's PATH ahead
	// of serve's own.
	stepPath = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}
)

// The bounds of the walk for links among the dot entries of the home
// directory (dotLinks), as Load runs it.
const (
	// dotDepth is how many levels below the home directory the walk reads:
	// a dot file (~/.gitconfig), a file in a dot dir
	// (~/.claude/settings.json) and a file in a tool's own dir in one
	// (~/.config/git/config). Tools read their settings by name there, and
	// a dotfiles manager links those paths into its repo.
	dotDepth = 3
	// dotDirCap is the most entries the walk reads in one directory, and
	// dotTotalCap the most in all; each is several times what a home
	// directory in daily use holds. Past either, Load takes no write grant
	// rather than check fewer links than it says.
	dotDirCap   = 10000
	dotTotalCap = 50000
)

// maxLinkHops is the most links in a row linkHops follows from one link:
// as many as macOS follows in one lookup (MAXSYMLINKS). The OS opens
// nothing through a longer chain, until a step that can write where it
// passes shortens it, so past the cap Load takes no write grant.
const maxLinkHops = 32

// globChars are the characters srt reads as a glob. A grant names paths,
// never patterns.
const globChars = "*?[]{}"

// Why a path on each never-list is refused, the end of its error.
const (
	whyHome      = "whose read deny it would lift; name the directories a step needs"
	whyReadAbove = "which no step reads as a whole; name a directory inside it"
	whyRead      = "which no step reads"
	whyWrite     = "which no step writes: it holds what flows or the sandbox runs or trusts"
)

// SandboxLabel returns the srt-run label of w's settings, which is also
// the name of the settings file: flows.<workflow>.
func (w Workflow) SandboxLabel() string {
	return labelPrefix + w.Name
}

// parseSandbox checks the sandbox key of a workflow and reports whether it
// turns the sandbox off. A grant table beside "off" is refused: a step
// without the sandbox reaches all its user can, so the grant would mean
// nothing and hide that.
func parseSandbox(raw *string, hasGrant bool) (bool, []error) {
	switch {
	case raw == nil || *raw == sandboxOn:
		return false, nil
	case *raw != sandboxOff:
		return false, []error{fmt.Errorf("sandbox must be %q or %q, got %q",
			sandboxOn, sandboxOff, *raw)}
	case hasGrant:
		return true, []error{fmt.Errorf("sandbox = %q with a grant table: a step "+
			"without the sandbox reaches all its user can, so drop one of the two", sandboxOff)}
	}
	return true, nil
}

// parseGrant checks the hosts of a grant table and keeps its paths as
// written; Load checks them against the machine (grantRules). A host that
// is refused is left out of the result. A grant left out is the zero
// Grant.
func parseGrant(raw *rawGrant) (Grant, []error) {
	if raw == nil {
		return Grant{}, nil
	}
	g := Grant{Reads: slices.Clone(raw.Reads), Writes: slices.Clone(raw.Writes)}
	var errs []error
	for _, h := range raw.Hosts {
		if err := checkHost(h); err != nil {
			errs = append(errs, fmt.Errorf("hosts %q: %w", h, err))
			continue
		}
		g.Hosts = append(g.Hosts, h)
	}
	return g, errs
}

// checkHost refuses a host that access.Validate refuses (a bare * or
// *:port, a port out of range, anything that is not host, *.domain or
// host:port), the per-machine placeholder access.EgressAtLaunch, and a
// wildcard over a whole top-level domain or another public suffix.
func checkHost(h string) error {
	if h == access.EgressAtLaunch {
		return errors.New("is for a service manifest, where the host differs per machine; " +
			"name the host")
	}
	probe := access.Manifest{Sandbox: access.SandboxSRT, Egress: []string{h}}
	if err := probe.Validate(); err != nil {
		return err
	}
	host, _, _ := strings.Cut(h, ":")
	domain, ok := strings.CutPrefix(host, "*.")
	switch {
	case !ok:
		return nil
	case !strings.Contains(domain, "."):
		return fmt.Errorf("allows every host in the top-level domain %q; name a domain in it",
			domain)
	case isPublicSuffix(domain):
		return fmt.Errorf("allows every host under the public suffix %q, where anyone may "+
			"register a domain; name a domain in it", domain)
	}
	return nil
}

// isPublicSuffix reports whether domain is on the public suffix list
// (co.uk, github.io), in its ICANN or its private part.
func isPublicSuffix(domain string) bool {
	domain = strings.ToLower(domain)
	suffix, _ := publicsuffix.PublicSuffix(domain)
	return suffix == domain
}

// RenderInput is what Render needs to build the settings of one sandboxed
// workflow.
type RenderInput struct {
	Workflow  string // the workflow's name
	Grant     Grant  // as Load returns it: absolute, clean paths
	Home      string // the home directory; a path under it renders as ~/...
	ConfigDir string // the config dir, absolute; every step reads it
}

// Render returns the srt settings JSON the steps of one sandboxed workflow
// run under, as access.Render gives it for the workflow's manifest: label
// flows.<workflow>, the events peer, the grant's hosts with TLS when there
// are any, reads of defaultRead, the config dir, the grant's reads and its
// writes, and writes of the temp dirs and the grant's writes. It is pure.
func Render(in RenderInput) ([]byte, error) {
	reads := []string{defaultRead, tilde(in.Home, in.ConfigDir)}
	writes := []string{access.SymbolTemp}
	for _, p := range in.Grant.Reads {
		reads = append(reads, tilde(in.Home, p))
	}
	for _, p := range in.Grant.Writes {
		reads = append(reads, tilde(in.Home, p))
		writes = append(writes, tilde(in.Home, p))
	}
	return access.Render(access.Manifest{
		Sandbox: access.SandboxSRT,
		Label:   labelPrefix + in.Workflow,
		Local:   localPeers,
		Egress:  in.Grant.Hosts,
		Reads:   reads,
		Writes:  writes,
		TLS:     len(in.Grant.Hosts) > 0,
	})
}

// tilde writes p, absolute, as ~/... when it lies under home, as the
// fleet's settings do; srt expands it back.
func tilde(home, p string) string {
	if home == "" || home == "/" {
		return p
	}
	if rest, ok := strings.CutPrefix(p, home+"/"); ok {
		return "~/" + rest
	}
	return p
}

// forbidden is one path a grant may not reach.
type forbidden struct {
	path   string // absolute and clean
	what   string // what it is, for the error
	inside bool   // a path inside it is refused too, not only one at or above it
	why    string // the end of the error
}

// reachedBy reports whether p is at or above f, or inside f when f says so.
func (f forbidden) reachedBy(p string) bool {
	return withinFold(f.path, p) || (f.inside && withinFold(p, f.path))
}

func (f forbidden) refusal() error {
	where := "at or above"
	if f.inside {
		where = "at, above or inside"
	}
	return fmt.Errorf("is %s %s (%s), %s", where, f.what, f.path, f.why)
}

// grantRules are what Load checks the grants of sandboxed workflows
// against, built for this machine.
type grantRules struct {
	home      string      // absolute and clean
	homes     []string    // home, and the path its links lead to when that differs
	configDir string      // absolute
	stateDir  string      // absolute
	reads     []forbidden // what no reads or writes path may reach
	writes    []forbidden // what no writes path may reach, beside reads
}

// checkGrants checks the grant of each sandboxed workflow in flows against
// this machine, puts its paths in their absolute, clean form, and renders
// its settings. It reads the disk: a grant path must exist and be no link.
// Each error names the workflow's file and the workflow. When any workflow
// is sandboxed, it also refuses flows' own dirs (checkOwnDirs) and the
// command of a step of any workflow (checkTempCommands) inside a
// directory every sandboxed step writes.
func checkGrants(flows []Workflow, dirs Dirs) []error {
	if !slices.ContainsFunc(flows, func(w Workflow) bool { return !w.SandboxOff }) {
		return nil
	}
	rules, err := newGrantRules(flows, dirs)
	if err != nil {
		return []error{err}
	}
	roots, err := rules.stepWrites()
	if err != nil {
		return []error{err}
	}
	errs := rules.checkOwnDirs(roots)
	for i := range flows {
		where := fmt.Sprintf("%s: workflow %q", flows[i].File, flows[i].Name)
		errs = append(errs, prefix(where, rules.checkTempCommands(flows[i], roots))...)
		if !flows[i].SandboxOff {
			errs = append(errs, prefix(where, rules.apply(&flows[i]))...)
		}
	}
	return errs
}

// newGrantRules builds the never-lists of this machine. The write list,
// which reads every directory on PATH and walks the dot entries of the
// home directory, is built only when a sandboxed workflow grants a write.
func newGrantRules(flows []Workflow, dirs Dirs) (*grantRules, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, fmt.Errorf("config: grants need an absolute home directory, got %q (%v)",
			home, err)
	}
	if dirs.State == "" {
		return nil, errors.New("config: grants need the state dir, and none was given")
	}
	configDir, err := filepath.Abs(dirs.Config)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	stateDir, err := filepath.Abs(dirs.State)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	home = filepath.Clean(home)
	r := &grantRules{
		home:      home,
		homes:     uniq(home, realPath(home)),
		configDir: configDir,
		stateDir:  stateDir,
	}
	r.reads = r.readNevers()
	if slices.ContainsFunc(
		flows,
		func(w Workflow) bool { return !w.SandboxOff && len(w.Grant.Writes) > 0 },
	) {
		if r.writes, err = r.writeNevers(flows); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// checkOwnDirs refuses the config dir, the workflows dir, the real
// directory of each config file, the state dir and the settings dir when
// one lies, at its path or at the path its links lead to, inside one of
// roots, the directories every sandboxed step may write (stepWrites). Any
// step could then rewrite a workflow, or the settings another workflow's
// steps launch under, which serve reads at each launch. A dir inside one
// already refused is not named again.
func (r *grantRules) checkOwnDirs(roots []string) []error {
	var (
		errs    []error
		refused []string
	)
	for _, own := range r.ownDirs() {
		paths := uniq(own.path, realPath(own.path))
		if _, done := insideAny(paths, refused); done {
			continue
		}
		if root, ok := insideAny(paths, roots); ok {
			refused = append(refused, paths...)
			errs = append(errs, fmt.Errorf("config: %s (%s) lies inside %s, which every "+
				"sandboxed step may write, so a step could change what flows runs or the sandbox "+
				"of another workflow; keep it outside the temp dirs", own.what, own.path, root))
		}
	}
	return errs
}

// ownDir is one directory of flows' own that no step may write.
type ownDir struct{ path, what string }

// ownDirs are the directories that hold what flows runs and the sandbox
// settings it launches steps under.
func (r *grantRules) ownDirs() []ownDir {
	out := []ownDir{
		{r.configDir, "the config dir"},
		{filepath.Join(r.configDir, workflowsDir), "the workflows dir"},
		{r.stateDir, "the state dir"},
		{filepath.Join(r.stateDir, SandboxDir), "the settings dir"},
	}
	for _, f := range configFiles(r.configDir) {
		what := "the real directory of config file " + f
		out = append(out, ownDir{filepath.Dir(realPath(f)), what})
	}
	return out
}

// stepWrites returns the directories every sandboxed step may write, as
// Render gives them for a workflow with no grant, with ~/ expanded, each
// also at the path its links lead to.
func (r *grantRules) stepWrites() ([]string, error) {
	data, err := Render(RenderInput{Workflow: "default", Home: r.home, ConfigDir: r.configDir})
	if err != nil {
		return nil, fmt.Errorf("config: render the default sandbox: %w", err)
	}
	var doc struct {
		Filesystem struct {
			AllowWrite []string `json:"allowWrite"`
		} `json:"filesystem"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("config: read the default sandbox: %w", err)
	}
	var out []string
	for _, p := range doc.Filesystem.AllowWrite {
		p = r.expand(p)
		out = append(out, uniq(p, realPath(p))...)
	}
	return out, nil
}

// insideAny returns the first of roots that one of paths is at or inside,
// compared without case.
func insideAny(paths, roots []string) (string, bool) {
	for _, root := range roots {
		if slices.ContainsFunc(paths, func(p string) bool { return withinFold(p, root) }) {
			return root, true
		}
	}
	return "", false
}

// readNevers is the list no reads or writes path may reach.
func (r *grantRules) readNevers() []forbidden {
	out := withReal(nil, forbidden{path: r.home, what: "the home directory", why: whyHome})
	for _, p := range neverReadAbove {
		out = withReal(out, forbidden{path: r.expand(p), what: p, why: whyReadAbove})
	}
	for _, p := range neverReadReach {
		out = withReal(out, forbidden{path: r.expand(p), what: p, inside: true, why: whyRead})
	}
	return out
}

// writeNevers is the list no writes path may reach, beside readNevers. It
// fails when the dot entries of the home directory hold more than the
// walk for their links reads (dotLinks), or when a link they or a
// directory on PATH hold starts a chain longer than linkHops follows.
func (r *grantRules) writeNevers(flows []Workflow) ([]forbidden, error) {
	var out []forbidden
	reach := func(path, what string) {
		out = withReal(out, forbidden{path: path, what: what, inside: true, why: whyWrite})
	}
	for _, p := range neverWriteReach {
		reach(r.expand(p), p)
	}
	for _, own := range r.ownDirs() {
		reach(own.path, own.what)
	}
	tools, err := r.pathNevers()
	if err != nil {
		return nil, err
	}
	out = append(out, tools...)
	for _, p := range installRoots {
		reach(p, "the install prefix "+p)
	}
	for _, wf := range flows {
		for _, s := range wf.Steps {
			if cmd, ok := r.command(s); ok {
				out = withReal(out, forbidden{
					path: cmd,
					what: fmt.Sprintf("the command of step %q of workflow %q", s.Name, wf.Name),
					why:  whyWrite,
				})
			}
		}
	}
	dots, err := r.dotNevers()
	if err != nil {
		return nil, err
	}
	return append(out, dots...), nil
}

// pathNevers is what no writes path may reach for a step's PATH: each
// directory on it, at, above or inside; each place a link in one leads
// (linkNevers); and the install prefix of each directory and of the
// directory each link ends in (prefixNevers).
func (r *grantRules) pathNevers() ([]forbidden, error) {
	var (
		out      []forbidden
		toolDirs []string
	)
	for _, dir := range r.pathDirs() {
		out = withReal(out, forbidden{
			path: dir, what: "a directory on PATH", inside: true, why: whyWrite,
		})
		toolDirs = append(toolDirs, dir)
		for _, link := range links(dir) {
			hops, err := linkHops(link)
			if err != nil {
				return nil, err
			}
			for _, f := range r.linkNevers(link, hops) {
				out = withReal(out, f)
			}
			if len(hops) > 0 {
				toolDirs = append(toolDirs, filepath.Dir(hops[len(hops)-1]))
			}
		}
	}
	slices.Sort(toolDirs)
	for _, dir := range slices.Compact(toolDirs) {
		out = append(out, r.prefixNevers(dir)...)
	}
	return out, nil
}

// dotNevers is what no writes path may reach where a link among the dot
// entries of the home directory leads (dotLinks), as linkNevers gives it.
// Two links that lead to one place give one entry.
func (r *grantRules) dotNevers() ([]forbidden, error) {
	found, err := dotLinks(
		r.home,
		dotLimits{depth: dotDepth, perDir: dotDirCap, total: dotTotalCap},
	)
	if err != nil {
		return nil, err
	}
	type place struct {
		path   string
		inside bool
	}
	var out []forbidden
	seen := make(map[place]bool)
	for _, link := range found {
		hops, err := linkHops(link)
		if err != nil {
			return nil, err
		}
		for _, f := range r.linkNevers(link, hops) {
			if p := (place{f.path, f.inside}); !seen[p] {
				seen[p] = true
				out = withReal(out, f)
			}
		}
	}
	return out, nil
}

// linkNevers is what no writes path may reach at hops, the places the link
// at link leads to one link at a time (linkHops): at, above or inside the
// directory of each (hopDir). A step that can write there could point a
// link on the way elsewhere. When that directory is the home directory or
// a parent of it, it is the place alone, at or above: no grant holds the
// home directory whole (readNevers), and a link to a file directly in it
// would otherwise refuse every path in it.
func (r *grantRules) linkNevers(link string, hops []string) []forbidden {
	var out []forbidden
	for i, hop := range hops {
		place, dirOf := "where "+link+" leads", "the real directory of "+link
		if i < len(hops)-1 {
			place = "a link on the way from " + link
			dirOf = "the directory of " + place
		}
		dir := hopDir(hop)
		if slices.ContainsFunc(r.homes, func(home string) bool { return withinFold(home, dir) }) {
			out = append(out, forbidden{path: hop, what: place, why: whyWrite})
			continue
		}
		out = append(out, forbidden{path: dir, what: dirOf, inside: true, why: whyWrite})
	}
	return out
}

// dotLimits bounds the walk of dotLinks: how many levels below the home
// directory it reads, and how many entries it reads in one directory and
// in all.
type dotLimits struct{ depth, perDir, total int }

// dotLinks returns the links among the entries of home whose name starts
// with a dot, and among the entries below those down to lim.depth levels,
// in name order. A file of these that is a link is what a tool reads as
// its settings, from wherever the link leads, and runs as the owner in
// the steps of every workflow. The walk reads a linked dir as the dir it
// leads to. A dir it cannot open gives no links. It fails when one
// directory, or the walk in all, holds more entries than lim allows.
func dotLinks(home string, lim dotLimits) ([]string, error) {
	w := dotWalk{lim: lim}
	if err := w.dir(home, 1); err != nil {
		return nil, err
	}
	return w.links, nil
}

// dotWalk is the state of one walk of dotLinks.
type dotWalk struct {
	lim   dotLimits
	read  int      // entries read so far
	links []string // links found so far
}

// dir reads the entries of dir, which lie level levels below the home
// directory, keeps each link, and walks on into each entry that is a
// directory or leads to one, while level is less than the depth. At level
// 1 it takes only the entries whose name starts with a dot.
func (w *dotWalk) dir(dir string, level int) error {
	entries, err := w.list(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if level == 1 && !strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		isDir := e.IsDir()
		if e.Type()&fs.ModeSymlink != 0 {
			w.links = append(w.links, path)
			info, err := os.Stat(path)
			isDir = err == nil && info.IsDir()
		}
		if isDir && level < w.lim.depth {
			if err := w.dir(path, level+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// list returns the entries of dir in name order and counts them against
// the caps, reading no more than one past the cap of one directory. A dir
// that cannot be read gives none.
func (w *dotWalk) list(dir string) ([]fs.DirEntry, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = f.Close() }()
	entries, _ := f.ReadDir(w.lim.perDir + 1) // an error comes only with no entries
	if len(entries) > w.lim.perDir {
		return nil, fmt.Errorf("config: %s holds more than %d entries, more than flows reads in "+
			"one directory as it looks for links among the dot entries of the home directory; it "+
			"takes no write grant while it cannot check them all: empty that directory, or drop "+
			"the write grants", dir, w.lim.perDir)
	}
	w.read += len(entries)
	if w.read > w.lim.total {
		return nil, fmt.Errorf("config: the dot entries of the home directory hold more than %d "+
			"entries in their first %d levels, more than flows reads as it looks for links among "+
			"them; it takes no write grant while it cannot check them all: empty the largest of "+
			"them, or drop the write grants", w.lim.total, w.lim.depth)
	}
	slices.SortFunc(
		entries,
		func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) },
	)
	return entries, nil
}

// hopDir returns the directory of hop, a place a link leads to: hop itself
// when it is a directory or leads to one, else the directory that holds
// it, also when it is missing.
func hopDir(hop string) string {
	if info, err := os.Stat(hop); err == nil && info.IsDir() {
		return hop
	}
	return filepath.Dir(hop)
}

// pathDirs returns the directories a step's PATH holds: stepPath, then
// serve's PATH, as the process that calls Load sees it. An entry with ~
// is expanded, and a relative one is taken from the home directory, where
// a step runs.
func (r *grantRules) pathDirs() []string {
	var out []string
	for _, e := range append(slices.Clone(stepPath), filepath.SplitList(os.Getenv("PATH"))...) {
		switch {
		case e == "":
			continue
		case e == "~" || strings.HasPrefix(e, "~/"):
			e = r.expand(e)
		case !filepath.IsAbs(e):
			e = filepath.Join(r.home, e)
		}
		out = append(out, filepath.Clean(e))
	}
	return slices.Compact(out)
}

// prefixNevers is what no writes path may reach in the install prefix of
// dir, a directory tools run from, at its path and at the path its links
// lead to: the whole prefix outside the home directory, or its
// prefixCodeDirs when the prefix is the home directory, lies in it or
// holds it, where the rest is the owner's own files.
func (r *grantRules) prefixNevers(dir string) []forbidden {
	var out []forbidden
	for _, d := range uniq(dir, realPath(dir)) {
		prefix, what := r.installPrefix(d), "the install prefix of "+d
		if !r.inHome(prefix) && !slices.ContainsFunc(r.homes, func(home string) bool {
			return withinFold(home, prefix)
		}) {
			out = withReal(out, forbidden{path: prefix, what: what, inside: true, why: whyWrite})
			continue
		}
		for _, name := range prefixCodeDirs {
			out = withReal(out, forbidden{
				path: filepath.Join(prefix, name), what: name + " in " + what,
				inside: true, why: whyWrite,
			})
		}
	}
	return out
}

// installPrefix returns the directory the tools in dir are installed
// under, whose lib, etc and share hold what they load and read: the
// parent of a bin or sbin dir, and two levels up from any other, as for
// libexec/gnubin or Contents/MacOS. It goes no higher than the home
// directory for a dir inside it, or than the top-level directory, such as
// /opt, for one outside it.
func (r *grantRules) installPrefix(dir string) string {
	up := 2
	base := filepath.Base(dir)
	if strings.EqualFold(base, "bin") || strings.EqualFold(base, "sbin") {
		up = 1
	}
	floor := topDir(dir)
	for _, home := range r.homes {
		if _, ok := cutWithinFold(dir, home); ok {
			floor = home
		}
	}
	prefix := dir
	for range up {
		if strings.EqualFold(prefix, floor) {
			break
		}
		prefix = filepath.Dir(prefix)
	}
	return prefix
}

// topDir returns the directory directly under / that p, absolute and
// clean, is at or inside; / for / itself.
func topDir(p string) string {
	first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	return "/" + first
}

// apply checks the grant of one sandboxed workflow and the commands of
// its steps, puts the grant's paths in their absolute, clean form, and
// renders its settings when nothing is refused.
func (r *grantRules) apply(wf *Workflow) []error {
	reads, errs := r.paths("reads", wf.Grant.Reads, r.reads, false)
	writes, writeErrs := r.paths("writes", wf.Grant.Writes, slices.Concat(r.reads, r.writes), true)
	wf.Grant.Reads, wf.Grant.Writes = reads, writes
	errs = append(errs, writeErrs...)
	errs = append(errs, r.checkCommands(*wf)...)
	if len(errs) > 0 {
		return errs
	}
	settings, err := Render(RenderInput{
		Workflow:  wf.Name,
		Grant:     wf.Grant,
		Home:      r.home,
		ConfigDir: r.configDir,
	})
	if err != nil {
		return []error{fmt.Errorf("grant: %w", err)}
	}
	wf.Settings = settings
	return nil
}

// paths checks each entry of the grant list key and returns the entries
// it takes, absolute and clean.
func (r *grantRules) paths(
	key string,
	raws []string,
	nevers []forbidden,
	write bool,
) ([]string, []error) {
	var (
		out  []string
		errs []error
	)
	for _, raw := range raws {
		p, err := r.path(raw, nevers, write)
		if err != nil {
			errs = append(errs, fmt.Errorf("grant: %s %q: %w", key, raw, err))
			continue
		}
		out = append(out, p)
	}
	return out, errs
}

// path checks one grant path: its form, the never-lists, then the disk.
func (r *grantRules) path(raw string, nevers []forbidden, write bool) (string, error) {
	p, err := r.parsePath(raw)
	if err != nil {
		return "", err
	}
	for _, f := range nevers {
		if f.reachedBy(p) {
			return "", f.refusal()
		}
	}
	if write {
		if entry, ok := r.dotEntry(p); ok {
			return "", fmt.Errorf("is at or inside %s, an entry of the home directory whose name "+
				"starts with a dot, %s", entry, whyWrite)
		}
	}
	return p, onDisk(p)
}

// parsePath checks the form of a grant path and returns it absolute and
// clean, with ~ expanded. It reads no file.
func (r *grantRules) parsePath(raw string) (string, error) {
	switch {
	case strings.ContainsAny(raw, globChars):
		return "", fmt.Errorf("holds a glob character, one of %s; a grant names a path", globChars)
	case strings.ContainsFunc(raw, unsafeRune):
		return "", errors.New("holds a control character, a quote or a backslash")
	case slices.Contains(strings.Split(raw, "/"), ".."):
		return "", errors.New(`holds a ".." segment; write the path it means`)
	case raw == "~" || strings.HasPrefix(raw, "~/"):
		return r.expand(raw), nil
	case strings.HasPrefix(raw, "/"):
		return filepath.Clean(raw), nil
	}
	return "", errors.New("must start with / or ~/")
}

// unsafeRune reports a rune no grant path holds: one that could end the
// quoted string a path becomes in the sandbox profile.
func unsafeRune(c rune) bool {
	return c < 0x20 || c == 0x7f || c == '"' || c == '\\'
}

// onDisk refuses a path that does not exist, and one that is a link or
// lies under one: the sandbox checks the path a link leads to, so the
// error names that path for the grant.
func onDisk(p string) error {
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return errors.New("does not exist; create it, then restart serve")
	} else if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	if real != p {
		return fmt.Errorf("is a link, or lies under one; grant the path it leads to, %q", real)
	}
	return nil
}

// dotEntry returns the entry of the home directory p is at or inside when
// that entry's name starts with a dot, such as ~/.zshrc, ~/.gitconfig or
// ~/.cargo: what shells, git and other tools read there runs as the owner,
// in the steps of every workflow.
func (r *grantRules) dotEntry(p string) (string, bool) {
	for _, home := range r.homes {
		rest, ok := cutWithinFold(p, home)
		if !ok {
			continue
		}
		if name, _, _ := strings.Cut(rest, "/"); strings.HasPrefix(name, ".") {
			return filepath.Join(home, name), true
		}
	}
	return "", false
}

// checkCommands refuses a run step of wf whose command lies in the home
// directory, at its path or at the path its links lead to, where no read
// root of wf covers it: the sandbox denies reads in the home directory, so
// the step could not start.
func (r *grantRules) checkCommands(wf Workflow) []error {
	roots := slices.Concat(
		[]string{r.expand(defaultRead), r.configDir},
		wf.Grant.Reads,
		wf.Grant.Writes,
	)
	var errs []error
	for _, s := range wf.Steps {
		cmd, ok := r.command(s)
		if !ok {
			continue
		}
		for _, p := range uniq(cmd, realPath(cmd)) {
			if !r.inHome(p) ||
				slices.ContainsFunc(roots, func(root string) bool { return within(p, root) }) {
				continue
			}
			what := fmt.Sprintf("%q", cmd)
			if p != cmd {
				what = fmt.Sprintf("%q leads to %q, which", cmd, p)
			}
			errs = append(errs, fmt.Errorf("step %q: run: %s is in the home directory, where "+
				"a sandboxed step reads only what its grant names; add its directory to "+
				"grant.reads", s.Name, what))
		}
	}
	return errs
}

// checkTempCommands refuses a run step of wf, sandboxed or not, whose
// command lies, at its path or at the path its links lead to, inside one
// of roots, the directories every sandboxed step may write (stepWrites): a
// step of any workflow could rewrite it, and it would then run under wf's
// grant, or with no sandbox when wf has none.
func (r *grantRules) checkTempCommands(wf Workflow, roots []string) []error {
	var errs []error
	for _, s := range wf.Steps {
		cmd, ok := r.command(s)
		if !ok {
			continue
		}
		for _, p := range uniq(cmd, realPath(cmd)) {
			root, inside := insideAny([]string{p}, roots)
			if !inside {
				continue
			}
			what := fmt.Sprintf("%q", cmd)
			if p != cmd {
				what = fmt.Sprintf("%q leads to %q, which", cmd, p)
			}
			errs = append(errs, fmt.Errorf("step %q: run: %s lies inside %s, which every "+
				"sandboxed step may write, so a step of any workflow could change what this step "+
				"runs; keep commands in the flows config dir or a tool dir", s.Name, what, root))
			break
		}
	}
	return errs
}

// command returns the command of a run step, absolute and clean with ~/
// expanded, or false when s has none Load resolved.
func (r *grantRules) command(s Step) (string, bool) {
	if s.Kind != StepRun || len(s.Run) == 0 {
		return "", false
	}
	cmd := s.Run[0]
	if strings.HasPrefix(cmd, "~/") {
		cmd = r.expand(cmd)
	}
	if !filepath.IsAbs(cmd) {
		return "", false
	}
	return filepath.Clean(cmd), true
}

// inHome reports whether p lies inside the home directory.
func (r *grantRules) inHome(p string) bool {
	return slices.ContainsFunc(r.homes, func(home string) bool {
		_, ok := cutWithinFold(p, home)
		return ok
	})
}

// expand turns ~ and a leading ~/ into the home directory, and cleans.
func (r *grantRules) expand(p string) string {
	if p == "~" {
		return r.home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(r.home, rest)
	}
	return filepath.Clean(p)
}

// withReal appends f to list, and f at the path its links lead to when
// that differs.
func withReal(list []forbidden, f forbidden) []forbidden {
	list = append(list, f)
	if real := realPath(f.path); real != f.path {
		f.path = real
		list = append(list, f)
	}
	return list
}

// realPath returns p with its links resolved as far as p exists; the part
// that does not exist stays as written.
func realPath(p string) string {
	rest := ""
	for cur := p; ; cur = filepath.Dir(cur) {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest)
		}
		if cur == filepath.Dir(cur) {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
	}
}

// linkHops returns each place the link at path leads to, one link at a
// time: where path leads, then where that leads while it is a link. It
// stops at a place that is no link or is missing, as a dangling link's
// target is (a write that creates it changes what the link runs), and at
// a place it has seen, where the chain loops. A relative target counts
// from the real directory of its link, as the OS reads it. Each place
// stays as the link names it; withReal adds the path its links lead to.
// It fails past maxLinkHops links in a row.
func linkHops(path string) ([]string, error) {
	var hops []string
	for cur := path; ; {
		target, err := os.Readlink(cur)
		if err != nil {
			return hops, nil
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(realPath(filepath.Dir(cur)), target)
		}
		if cur = filepath.Clean(target); cur == path || slices.Contains(hops, cur) {
			return hops, nil
		}
		if len(hops) == maxLinkHops {
			return nil, fmt.Errorf("config: %s starts a chain of more than %d links, more than "+
				"flows follows as it looks for where links lead; it takes no write grant while it "+
				"cannot check where the chain ends: shorten the chain, or drop the write grants",
				path, maxLinkHops)
		}
		hops = append(hops, cur)
	}
}

// links returns the links directly in dir. A dir that cannot be read
// gives none.
func links(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// configFiles returns the files Load reads in configDir that exist.
func configFiles(configDir string) []string {
	files := []string{filepath.Join(configDir, serviceFile)}
	dir := filepath.Join(configDir, workflowsDir)
	entries, _ := os.ReadDir(dir) // a missing dir declares nothing
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), workflowExt) {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return slices.DeleteFunc(files, func(f string) bool {
		_, err := os.Lstat(f)
		return err != nil
	})
}

// within reports whether path is dir or lies inside it.
func within(path, dir string) bool {
	return path == dir || dir == "/" || strings.HasPrefix(path, dir+"/")
}

// withinFold is within without case.
func withinFold(path, dir string) bool {
	return within(strings.ToLower(path), strings.ToLower(dir))
}

// cutWithinFold returns the part of path below dir, compared without case
// and given in lower case, when path lies inside dir.
func cutWithinFold(path, dir string) (string, bool) {
	path, dir = strings.ToLower(path), strings.ToLower(dir)
	if dir == "/" {
		return strings.TrimPrefix(path, "/"), path != "/"
	}
	return strings.CutPrefix(path, dir+"/")
}

// uniq returns a and b, or a alone when they are equal.
func uniq(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}
