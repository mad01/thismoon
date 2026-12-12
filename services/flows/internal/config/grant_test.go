package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/config/configtest"
)

// compareGolden fails when got differs from testdata/<name>, or rewrites
// the file when FLOWS_UPDATE_GOLDEN=1.
func compareGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("FLOWS_UPDATE_GOLDEN") == "1" {
		write(t, path, string(got))
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (FLOWS_UPDATE_GOLDEN=1 writes it): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("render differs from %s:\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

// TestRenderDefault pins the settings of a workflow with no grant: reads
// of ~/code/bin and the config dir, writes of the temp dirs, loopback, no
// host.
func TestRenderDefault(t *testing.T) {
	got, err := config.Render(config.RenderInput{
		Workflow:  "demo",
		Home:      "/Users/u",
		ConfigDir: "/Users/u/.config/flows",
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	compareGolden(t, "settings-default.json", got)
}

// TestRenderGranted pins the settings of a grant: hosts with TLS, reads,
// and writes that are read too; a path outside the home directory stays
// absolute, and a config dir outside it too.
func TestRenderGranted(t *testing.T) {
	got, err := config.Render(config.RenderInput{
		Workflow: "demo",
		Grant: config.Grant{
			Hosts:  []string{"api.example.com", "*.example.org", "example.net:8443"},
			Reads:  []string{"/Users/u/demo/in", "/opt/data"},
			Writes: []string{"/Users/u/demo/out"},
		},
		Home:      "/Users/u",
		ConfigDir: "/etc/flows",
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	compareGolden(t, "settings-granted.json", got)
}

func TestSandboxLabel(t *testing.T) {
	if got := (config.Workflow{Name: "demo"}).SandboxLabel(); got != "flows.demo" {
		t.Errorf("SandboxLabel = %q, want flows.demo", got)
	}
}

// grantFixture is a machine for grant tests: a home directory that holds
// each never-list entry, a config dir and a state dir outside ~/.config
// and ~/.local so their own rules show, a PATH whose first directory holds
// a link, with ~/code/bin (a GOPATH's bin) and two directories outside the
// home directory, $UP/sw/bin and an app's Contents/MacOS, and a workflow
// file kept in a repo and linked into the config dir, whose workflow runs
// ~/cmds/run.sh and ~/links/tool, a link to ~/src/tool/tool.sh. Dot
// entries link into ~/dots, as a dotfiles manager links them: ~/.gitconfig
// to a file, ~/.vim to a dir, ~/.claude/settings.json and
// ~/.config/tool/config to files one and two levels down; ~/.npmrc
// dangles into ~/dang/npm; ~/.profile leads to ~/profile, a file directly
// in the home directory. Some links lead to other links: ~/.hop through
// ~/mid/hop to ~/dots/hopreal/f, ~/.chain through ~/chain/one and
// ~/chain/two to ~/dots/chainreal, and ~/.loop into a loop of ~/loop/a and
// ~/loop/b. Inside ~/.vim, rc leads to ../other/rc and up leads out of the
// home directory and back in to ~/dots/upreal, both taken from ~/dots/vim.
// On PATH, ~/tools/bin/hop leads through ~/pmid/hop to ~/preal/bin, and
// ~/sdk/bin is a link to ~/pkgs/x/bin, whose tool leads to ../../y/bin/tool.
type grantFixture struct {
	home, config, state string
}

func newGrantFixture(t *testing.T) grantFixture {
	t.Helper()
	home := realTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("PATH", strings.Join([]string{
		filepath.Join(home, "tools", "bin"),
		filepath.Join(home, "code", "bin"),
		filepath.Join(filepath.Dir(home), "sw", "bin"),
		filepath.Join(filepath.Dir(home), "Tool.app", "Contents", "MacOS"),
		filepath.Join(home, "sdk", "bin"),
	}, string(os.PathListSeparator)))
	f := grantFixture{
		home:   home,
		config: filepath.Join(home, "etc", "flows"),
		state:  filepath.Join(home, "var", "flows"),
	}
	mkdirs(t, home, "demo/in/x", "demo/out", "abs", ".ssh", ".config/demo", ".local/share",
		"Library/LaunchAgents", "Library/Application Support/demo", "code/bin", "tools/bin",
		"cmds/out", "repo/flows", "src/tool", "opt/pt/bin", "links", "etc/flows/workflows",
		"var/flows", "dots/git", "dots/claude", "dots/tool", "dots/vim/plugin", "dots/notes",
		"dang/npm", ".claude", ".config/tool", "mid", "side", "dots/hopreal", "chain/one",
		"chain/two", "chain/three", "loop/a", "loop/b", "loop/c", "dots/other", "other",
		"dots/upreal", "pmid", "preal/bin", "sdk", "pkgs/x/bin", "pkgs/y/bin")
	write(t, filepath.Join(home, "src/tool/tool.sh"), "#!/bin/sh\n")
	for _, file := range []string{
		"dots/git/gitconfig", "dots/claude/settings.json",
		"dots/tool/config", "profile", "dots/hopreal/f", "dots/other/rc",
	} {
		write(t, filepath.Join(home, file), "")
	}
	for link, target := range map[string]string{
		".gitconfig":            "dots/git/gitconfig",
		".vim":                  "dots/vim",
		".claude/settings.json": "dots/claude/settings.json",
		".config/tool/config":   "dots/tool/config",
		".npmrc":                "dang/npm/npmrc",
		".profile":              "profile",
		".hop":                  "mid/hop",
		"mid/hop":               "dots/hopreal/f",
		".chain":                "chain/one/l",
		"chain/one/l":           "chain/two/l",
		"chain/two/l":           "dots/chainreal/f",
		".loop":                 "loop/a/l",
		"loop/a/l":              "loop/b/l",
		"loop/b/l":              "loop/a/l",
		"tools/bin/hop":         "pmid/hop",
		"pmid/hop":              "preal/bin/hop",
		"sdk/bin":               "pkgs/x/bin",
	} {
		symlink(t, filepath.Join(home, target), filepath.Join(home, link))
	}
	symlink(t, "../other/rc", filepath.Join(home, "dots/vim/rc"))
	symlink(t, filepath.Join("../../..", filepath.Base(home), "dots/upreal/f"),
		filepath.Join(home, "dots/vim/up"))
	symlink(t, "../../y/bin/tool", filepath.Join(home, "pkgs/x/bin/tool"))
	symlink(t, filepath.Join(home, "demo/in"), filepath.Join(home, "demo/link"))
	symlink(t, filepath.Join(home, "src/tool/tool.sh"), filepath.Join(home, "links/tool"))
	// A link whose target does not exist yet: a write that made it would
	// change what the PATH runs.
	symlink(t, "../../opt/pt/bin/pt", filepath.Join(home, "tools/bin/pt"))
	write(t, filepath.Join(home, "repo/flows/other.toml"), `
[workflow.other]
sandbox = "off"
[[workflow.other.step]]
name = "go"
run  = ["~/cmds/run.sh"]
[[workflow.other.step]]
name = "link"
run  = ["~/links/tool"]
`)
	symlink(t, filepath.Join(home, "repo/flows/other.toml"),
		filepath.Join(f.config, "workflows", "other.toml"))
	return f
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// load writes body as workflows/demo.toml and loads the fixture's config.
func (f grantFixture) load(t *testing.T, body string) (config.Config, error) {
	t.Helper()
	write(t, filepath.Join(f.config, "workflows", "demo.toml"), body)
	return config.Load(config.Dirs{Config: f.config, State: f.state})
}

// expand puts the fixture's directories in for $HOME, $UP (the parent of
// the home directory), $CONFIG and $STATE.
func (f grantFixture) expand(s string) string {
	return strings.NewReplacer(
		"$HOME", f.home, "$UP", filepath.Dir(f.home), "$CONFIG", f.config, "$STATE", f.state,
	).Replace(s)
}

// granted is workflow demo with the head lines, a grant table holding the
// grant lines, and one step that runs run.
func granted(head, grant, run string) string {
	return fmt.Sprintf("[workflow.demo]\n%s\n[workflow.demo.grant]\n%s\n"+
		"[[workflow.demo.step]]\nname = \"work\"\nrun = [%q]\n", head, grant, run)
}

// grantOf is a grant table with one entry under key.
func grantOf(key, entry string) string {
	return fmt.Sprintf("%s = [%q]", key, entry)
}

// TestLoadGrantAccepts loads each accepted form: paths with ~/, absolute,
// with a trailing slash or a "." segment, inside ~/.config, ~/.local and
// ~/Library for a read, outside the home directory; a write inside the
// directory of a step's command; each form of host; a command reached
// through a link with both ends granted; a command under ~/code/bin or the
// config dir with no grant.
func TestLoadGrantAccepts(t *testing.T) {
	f := newGrantFixture(t)
	body := `
[workflow.demo]
sandbox = "on"
[workflow.demo.grant]
hosts  = ["api.example.com", "*.example.org", "example.net:8443", "localhost",
          "*.example.co.uk"]
reads  = ["~/demo/in", "~/demo/in/", "~/./demo/in/x", "~/.config/demo", "~/.local/share",
          "~/Library/Application Support/demo", "$HOME/abs", "/usr/share", "~/links", "~/src/tool"]
writes = ["~/demo/out", "~/cmds/out/"]
[[workflow.demo.step]]
name = "link"
run  = ["~/links/tool"]
[[workflow.demo.step]]
name = "bin"
run  = ["~/code/bin/tool"]
[[workflow.demo.step]]
name = "conf"
run  = ["$CONFIG/bin/step.sh"]
[workflow.empty.grant]
[[workflow.empty.step]]
name = "s"
run  = ["/usr/bin/true"]
`
	cfg, err := f.load(t, f.expand(body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	demo := workflowNamed(t, cfg, "demo")
	h := func(rel string) string { return filepath.Join(f.home, rel) }
	want := config.Grant{
		Hosts: []string{
			"api.example.com", "*.example.org", "example.net:8443", "localhost", "*.example.co.uk",
		},
		Reads: []string{
			h("demo/in"), h("demo/in"), h("demo/in/x"), h(".config/demo"), h(".local/share"),
			h(
				"Library/Application Support/demo",
			), h("abs"), "/usr/share", h("links"), h("src/tool"),
		},
		Writes: []string{h("demo/out"), h("cmds/out")},
	}
	if !reflect.DeepEqual(demo.Grant, want) {
		t.Errorf("Grant =\n%+v\nwant\n%+v", demo.Grant, want)
	}
	if demo.SandboxOff {
		t.Error(`SandboxOff with sandbox = "on"`)
	}
	wantSettings(t, f, demo)
	settings := decodeSettings(t, demo.Settings)
	for _, p := range []string{"~/demo/out", "~/cmds/out"} {
		if !slices.Contains(settings.Filesystem.AllowWrite, p) ||
			!slices.Contains(settings.Filesystem.AllowRead, p) {
			t.Errorf("settings do not let a step read and write %s: %s", p, demo.Settings)
		}
	}
	if !settings.TLS {
		t.Errorf("settings with hosts have no TLS: %s", demo.Settings)
	}
	empty := workflowNamed(t, cfg, "empty")
	if !reflect.DeepEqual(empty.Grant, config.Grant{}) {
		t.Errorf("an empty grant table gave %+v, want the zero Grant", empty.Grant)
	}
	wantSettings(t, f, empty)
	if other := workflowNamed(t, cfg, "other"); other.Settings != nil {
		t.Errorf(`workflow with sandbox = "off" has settings %s`, other.Settings)
	}
}

func workflowNamed(t *testing.T, cfg config.Config, name string) config.Workflow {
	t.Helper()
	for _, wf := range cfg.Workflows {
		if wf.Name == name {
			return wf
		}
	}
	t.Fatalf("no workflow %q in %+v", name, cfg.Workflows)
	return config.Workflow{}
}

// wantSettings checks that Load gave wf the settings Render gives its grant
// on the fixture's machine.
func wantSettings(t *testing.T, f grantFixture, wf config.Workflow) {
	t.Helper()
	want, err := config.Render(config.RenderInput{
		Workflow: wf.Name, Grant: wf.Grant, Home: f.home, ConfigDir: f.config,
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !bytes.Equal(wf.Settings, want) {
		t.Errorf("workflow %s: Settings =\n%s\nwant\n%s", wf.Name, wf.Settings, want)
	}
}

type settingsDoc struct {
	Filesystem struct {
		AllowRead  []string `json:"allowRead"`
		AllowWrite []string `json:"allowWrite"`
	} `json:"filesystem"`
	TLS bool `json:"enableWeakerNetworkIsolation"`
}

func decodeSettings(t *testing.T, data []byte) settingsDoc {
	t.Helper()
	var doc settingsDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("settings do not decode: %v\n%s", err, data)
	}
	return doc
}

// grantRefusal is one config Load refuses. Its body is workflows/demo.toml;
// each want is in the error, after the fixture's directories are put in.
type grantRefusal struct {
	name string
	body string
	want []string
}

// sandboxRefusals are the refusals of the sandbox key and of the shape of
// a grant table.
func sandboxRefusals() []grantRefusal {
	noGrant := func(head string) string { return demo(head, `run = ["/usr/bin/true"]`) }
	return []grantRefusal{
		{
			"sandbox other word",
			noGrant(`sandbox = "maybe"`),
			[]string{`workflow "demo": sandbox must be "on" or "off", got "maybe"`},
		},
		{
			"sandbox upper case",
			noGrant(`sandbox = "OFF"`),
			[]string{`workflow "demo": sandbox must be "on" or "off", got "OFF"`},
		},
		{
			"sandbox empty",
			noGrant(`sandbox = ""`),
			[]string{`workflow "demo": sandbox must be "on" or "off", got ""`},
		},
		{
			"sandbox off with a grant",
			granted(`sandbox = "off"`, `hosts = ["example.com"]`, "/usr/bin/true"),
			[]string{`workflow "demo": sandbox = "off" with a grant table`},
		},
		{
			"sandbox off with an empty grant table",
			granted(`sandbox = "off"`, "", "/usr/bin/true"),
			[]string{`workflow "demo": sandbox = "off" with a grant table`},
		},
		{
			"grant unknown key",
			granted("", `hostz = ["example.com"]`, "/usr/bin/true"),
			[]string{`"workflow.demo.grant.hostz"`},
		},
	}
}

// hostRefusals are the refusals of grant.hosts.
func hostRefusals() []grantRefusal {
	cases := []struct{ host, want string }{
		{"*", "a bare * allows every host"},
		{"*:443", "a bare * allows every host"},
		{"via SRT_RUN_ALLOW_DOMAINS", "is for a service manifest"},
		{"a b", "want host, *.domain or host:port"},
		{"", "want host, *.domain or host:port"},
		{"*.*.example.com", "want host, *.domain or host:port"},
		{"example.com:0", "port must be 1-65535"},
		{"example.com:65536", "port must be 1-65535"},
		{"*.com", `every host in the top-level domain "com"`},
		{"*.co.uk", `every host under the public suffix "co.uk"`},
		{"*.CO.UK:443", `every host under the public suffix "CO.UK"`},
		{"*.github.io", `every host under the public suffix "github.io"`},
	}
	var out []grantRefusal
	for _, c := range cases {
		out = append(out, grantRefusal{
			"host " + c.host,
			granted("", grantOf("hosts", c.host), "/usr/bin/true"),
			[]string{fmt.Sprintf("workflow \"demo\": grant: hosts %q: ", c.host), c.want},
		})
	}
	return out
}

// pathRefusals are the refusals both grant.reads and grant.writes make:
// the form of a path, the read never-lists, the disk. Each runs as both.
func pathRefusals() []grantRefusal {
	cases := []struct{ path, want string }{
		{"~", "is at or above the home directory ($HOME)"},
		{"~/", "is at or above the home directory ($HOME)"},
		{"/", "is at or above the home directory ($HOME)"},
		{"$UP", "is at or above the home directory ($HOME)"},
		{"~/.config", "is at or above ~/.config ($HOME/.config)"},
		{"~/.config/", "is at or above ~/.config ($HOME/.config)"},
		{"~/.CONFIG", "is at or above ~/.config ($HOME/.config)"},
		{"~/.local", "is at or above ~/.local ($HOME/.local)"},
		{"~/Library", "is at or above ~/Library ($HOME/Library)"},
		{"~/library/", "is at or above ~/Library ($HOME/Library)"},
		{"~/.ssh", "is at, above or inside ~/.ssh ($HOME/.ssh)"},
		{"~/.ssh/", "is at, above or inside ~/.ssh ($HOME/.ssh)"},
		{"~/.SSH", "is at, above or inside ~/.ssh ($HOME/.ssh)"},
		{"~/.ssh/known_hosts", "is at, above or inside ~/.ssh ($HOME/.ssh)"},
		{"demo/in", "must start with / or ~/"},
		{"~other/demo", "must start with / or ~/"},
		{"", "must start with / or ~/"},
		{"~/demo/*", "holds a glob character"},
		{"~/demo/{in,out}", "holds a glob character"},
		{"~/demo/../.ssh", `holds a ".." segment`},
		{"~/demo/\"in", "holds a control character, a quote or a backslash"},
		{"~/demo/\tin", "holds a control character, a quote or a backslash"},
		{"~/missing", "does not exist"},
		{
			"~/demo/link",
			`is a link, or lies under one; grant the path it leads to, "$HOME/demo/in"`,
		},
		{
			"~/demo/link/x",
			`is a link, or lies under one; grant the path it leads to, "$HOME/demo/in/x"`,
		},
	}
	var out []grantRefusal
	for _, key := range []string{"reads", "writes"} {
		for _, c := range cases {
			out = append(out, grantRefusal{
				key + " " + c.path,
				granted("", grantOf(key, c.path), "/usr/bin/true"),
				[]string{fmt.Sprintf("workflow \"demo\": grant: %s %q: ", key, c.path), c.want},
			})
		}
	}
	return out
}

// writeRefusals are the refusals only grant.writes makes: each entry at,
// above and inside, or at and above for a command.
func writeRefusals() []grantRefusal {
	const (
		otherFile = "the real directory of config file $CONFIG/workflows/other.toml " +
			"($HOME/repo/flows)"
		dot = "an entry of the home directory whose name starts with a dot"
	)
	cases := []struct{ path, want string }{
		{"~/.config/demo", "is at, above or inside ~/.config ($HOME/.config)"},
		{"~/.Config/demo", "is at, above or inside ~/.config ($HOME/.config)"},
		{"~/.local/share", "is at, above or inside ~/.local ($HOME/.local)"},
		{"~/Library/LaunchAgents", "is at, above or inside ~/Library ($HOME/Library)"},
		{"~/code/bin", "is at, above or inside ~/code/bin ($HOME/code/bin)"},
		{"~/code", "is at, above or inside ~/code/bin ($HOME/code/bin)"},
		{"~/code/bin/x", "is at, above or inside ~/code/bin ($HOME/code/bin)"},
		{"$CONFIG", "is at, above or inside the config dir ($CONFIG)"},
		{"$CONFIG/", "is at, above or inside the config dir ($CONFIG)"},
		{"~/etc", "is at, above or inside the config dir ($CONFIG)"},
		{"$CONFIG/workflows", "is at, above or inside the config dir ($CONFIG)"},
		{"$STATE", "is at, above or inside the state dir ($STATE)"},
		{"~/var", "is at, above or inside the state dir ($STATE)"},
		{"$STATE/sandbox", "is at, above or inside the state dir ($STATE)"},
		{"~/repo/flows", otherFile},
		{"~/repo", otherFile},
		{"~/repo/flows/sub", otherFile},
		{"~/tools/bin", "is at, above or inside a directory on PATH ($HOME/tools/bin)"},
		{"~/tools", "is at, above or inside a directory on PATH ($HOME/tools/bin)"},
		{"~/Tools/Bin/sub", "is at, above or inside a directory on PATH ($HOME/tools/bin)"},
		{"/usr", "is at, above or inside a directory on PATH (/usr/bin)"},
		{"~/opt/pt/bin", "the real directory of $HOME/tools/bin/pt ($HOME/opt/pt/bin)"},
		{"~/opt", "the real directory of $HOME/tools/bin/pt ($HOME/opt/pt/bin)"},
		{"~/opt/pt/bin/sub", "the real directory of $HOME/tools/bin/pt ($HOME/opt/pt/bin)"},
		{"~/pmid", "is at, above or inside the directory of a link on the way from " +
			"$HOME/tools/bin/hop ($HOME/pmid)"},
		{"~/pkgs/y/bin", "the real directory of $HOME/sdk/bin/tool ($HOME/pkgs/y/bin)"},
		{
			"~/cmds/run.sh",
			`is at or above the command of step "go" of workflow "other" ($HOME/cmds/run.sh)`,
		},
		{
			"~/cmds",
			`is at or above the command of step "go" of workflow "other" ($HOME/cmds/run.sh)`,
		},
		{
			"~/links",
			`is at or above the command of step "link" of workflow "other" ($HOME/links/tool)`,
		},
		{
			"~/src/tool",
			`is at or above the command of step "link" of workflow "other" ` +
				`($HOME/src/tool/tool.sh)`,
		},
		{"~/.zshrc", "is at or inside $HOME/.zshrc, " + dot},
		{"~/.cargo/bin", "is at or inside $HOME/.cargo, " + dot},
		{"~/.Gitconfig", "is at or inside $HOME/.gitconfig, " + dot},
		{"/Applications", "is at, above or inside /Applications (/Applications)"},
		{"/Applications/Tool.app/Contents", "is at, above or inside /Applications (/Applications)"},
		{"~/Applications", "is at, above or inside ~/Applications ($HOME/Applications)"},
		{"~/Applications/x", "is at, above or inside ~/Applications ($HOME/Applications)"},
		{"/Users/Shared", "is at, above or inside /Users/Shared (/Users/Shared)"},
		{"/users/shared/x", "is at, above or inside /Users/Shared (/Users/Shared)"},
	}
	var out []grantRefusal
	for _, c := range cases {
		out = append(out, grantRefusal{
			"writes " + c.path,
			granted("", grantOf("writes", c.path), "/usr/bin/true"),
			[]string{fmt.Sprintf("workflow \"demo\": grant: writes %q: ", c.path), c.want},
		})
	}
	return out
}

// prefixRefusals are the refusals of grant.writes in the install prefix
// of a tool: Homebrew's and the system's, named whether or not they are on
// PATH, and the prefix of each directory on the fixture's PATH and of the
// link in one. What the system's dirs and their links lead to differs per
// machine, so for those only the refusal is wanted, not which rule made it.
func prefixRefusals() []grantRefusal {
	const (
		tools  = "the install prefix of $HOME/tools/bin"
		linked = "the install prefix of $HOME/opt/pt/bin"
	)
	machine := []string{
		"/opt/homebrew/lib/python3.15/site-packages", "/opt/homebrew/Cellar/python@3.15/3.15.0/lib",
		"/opt/homebrew/etc", "/opt/homebrew/Library/Homebrew", "/opt/homebrew", "/opt",
		"/usr/local/lib/node_modules", "/usr/local", "/usr/lib", "/usr/libexec",
		"/System/Library/Frameworks", "/Library/Python", "/etc/zshrc",
	}
	cases := []struct{ path, want string }{
		{"~/tools/lib/python3/site-packages", "lib in " + tools + " ($HOME/tools/lib)"},
		{"~/tools/etc", "etc in " + tools + " ($HOME/tools/etc)"},
		{"~/tools/libexec/x", "libexec in " + tools + " ($HOME/tools/libexec)"},
		{"~/tools/pkg/mod", "pkg in " + tools + " ($HOME/tools/pkg)"},
		{"~/tools/share", "share in " + tools + " ($HOME/tools/share)"},
		{
			"~/code/pkg/mod/example.com",
			"pkg in the install prefix of $HOME/code/bin ($HOME/code/pkg)",
		},
		{"~/opt/pt/lib", "lib in " + linked + " ($HOME/opt/pt/lib)"},
		{"$UP/sw/lib/x", "is at, above or inside the install prefix of $UP/sw/bin ($UP/sw)"},
		{"$UP/sw/etc", "is at, above or inside the install prefix of $UP/sw/bin ($UP/sw)"},
		{
			"$UP/Tool.app/Contents/Frameworks",
			"the install prefix of $UP/Tool.app/Contents/MacOS ($UP/Tool.app)",
		},
	}
	for _, p := range machine {
		cases = append(cases, struct{ path, want string }{p, "which no step writes"})
	}
	var out []grantRefusal
	for _, c := range cases {
		out = append(out, grantRefusal{
			"writes prefix " + c.path,
			granted("", grantOf("writes", c.path), "/usr/bin/true"),
			[]string{fmt.Sprintf("workflow \"demo\": grant: writes %q: ", c.path), c.want},
		})
	}
	return out
}

// dotLinkRefusals are the refusals of grant.writes where a link among the
// dot entries of the home directory leads: at, above or inside the
// directory of a linked file, at a dot entry or one or two levels below
// one, the dir a linked dot dir leads to, and the directory a dangling
// link would lead into. A link that leads to another link counts each
// link on the way, also in a loop, and a relative target counts from the
// real directory of its link.
func dotLinkRefusals() []grantRefusal {
	real := func(link, dir string) string {
		return fmt.Sprintf("is at, above or inside the real directory of $HOME/%s ($HOME/%s)",
			link, dir)
	}
	via := func(link, dir string) string {
		return fmt.Sprintf("is at, above or inside the directory of a link on the way from "+
			"$HOME/%s ($HOME/%s)", link, dir)
	}
	cases := []struct{ path, want string }{
		{"~/dots/git", real(".gitconfig", "dots/git")},
		{"~/dots/git/sub", real(".gitconfig", "dots/git")},
		{"~/dots/claude", real(".claude/settings.json", "dots/claude")},
		{"~/dots/tool", real(".config/tool/config", "dots/tool")},
		{"~/dots/vim", real(".vim", "dots/vim")},
		{"~/dots/vim/plugin", real(".vim", "dots/vim")},
		{"~/dang/npm", real(".npmrc", "dang/npm")},
		{"~/dang", real(".npmrc", "dang/npm")},
		{"~/dots", "is at, above or inside the real directory of $HOME/."},
		{"~/profile", "is at or above where $HOME/.profile leads ($HOME/profile)"},
		{"~/mid", via(".hop", "mid")},
		{"~/chain/one", via(".chain", "chain/one")},
		{"~/chain/two", via(".chain", "chain/two")},
		{"~/loop/a", "$HOME/.loop ($HOME/loop/a)"},
		{"~/loop/b", "$HOME/.loop ($HOME/loop/b)"},
		{"~/dots/other", real(".vim/rc", "dots/other")},
		{"~/dots/upreal", real(".vim/up", "dots/upreal")},
	}
	var out []grantRefusal
	for _, c := range cases {
		out = append(out, grantRefusal{
			"writes dot link " + c.path,
			granted("", grantOf("writes", c.path), "/usr/bin/true"),
			[]string{fmt.Sprintf("workflow \"demo\": grant: writes %q: ", c.path), c.want},
		})
	}
	return out
}

// TestLoadGrantWritesBesideTools: a write grant that holds no tool, nor
// what one loads or reads, still loads: a notes folder and a repo under a
// GOPATH whose bin is on PATH, a dir in the temp dirs, a dir beside those
// the dot entries link to, a dir beside each link on the way of a chain
// or a loop, and ~/other, where ~/.vim/rc would lead from ~/.vim rather
// than from the dir it really is; and one on another volume passes every
// never-list, to fail only as missing.
func TestLoadGrantWritesBesideTools(t *testing.T) {
	f := newGrantFixture(t)
	mkdirs(t, f.home, "notes", "code/src/repo")
	tmp, err := os.MkdirTemp("/tmp", "flows-grant-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
		t.Fatal(err)
	}
	cfg, err := f.load(t, granted("", fmt.Sprintf(
		`writes = ["~/notes", "~/code/src/repo", %q, "~/dots/notes", "~/side", "~/chain/three", `+
			`"~/loop/c", "~/other"]`, tmp), "/usr/bin/true"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{
		filepath.Join(f.home, "notes"), filepath.Join(f.home, "code/src/repo"), tmp,
		filepath.Join(f.home, "dots/notes"), filepath.Join(f.home, "side"),
		filepath.Join(f.home, "chain/three"), filepath.Join(f.home, "loop/c"),
		filepath.Join(f.home, "other"),
	}
	if got := workflowNamed(t, cfg, "demo").Grant.Writes; !reflect.DeepEqual(got, want) {
		t.Errorf("Writes = %q, want %q", got, want)
	}
	_, err = f.load(t, granted("", `writes = ["/Volumes/flows-absent/out"]`, "/usr/bin/true"))
	if err == nil || !strings.Contains(err.Error(), "does not exist") ||
		strings.Contains(err.Error(), "which no step writes") {
		t.Errorf("Load of a write on another volume = %v, want only that it does not exist", err)
	}
}

// commandRefusals are the refusals of a step whose command lies in the
// home directory where no read root of its workflow covers it.
func commandRefusals() []grantRefusal {
	return []grantRefusal{
		{
			"command in home, no read",
			granted("", "", "~/cmds/run.sh"),
			[]string{
				`workflow "demo": step "work": run: "$HOME/cmds/run.sh" is in the home directory`,
			},
		},
		{
			"command link, its target not read",
			granted("", `reads = ["~/links"]`, "~/links/tool"),
			[]string{
				`workflow "demo": step "work": run: "$HOME/links/tool" leads to ` +
					`"$HOME/src/tool/tool.sh", which is in the home directory`,
			},
		},
		{
			"command link, the link not read",
			granted("", `reads = ["~/src/tool"]`, "~/links/tool"),
			[]string{
				`workflow "demo": step "work": run: "$HOME/links/tool" is in the home directory`,
			},
		},
	}
}

// TestLoadRefusesGrant runs each refusal of the sandbox key, the grant
// table and a step's command. Each error names the file, the workflow and
// the key.
func TestLoadRefusesGrant(t *testing.T) {
	cases := slices.Concat(sandboxRefusals(), hostRefusals(), pathRefusals(), writeRefusals(),
		prefixRefusals(), dotLinkRefusals(), commandRefusals())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newGrantFixture(t)
			got, err := f.load(t, f.expand(tc.body))
			if err == nil {
				t.Fatalf("Load = %+v, nil, want an error", got)
			}
			for _, want := range append([]string{"demo.toml: "}, tc.want...) {
				if want = f.expand(want); !strings.Contains(err.Error(), want) {
					t.Errorf("Load error\n%s\ndoes not name\n%s", err, want)
				}
			}
			if !reflect.DeepEqual(got, config.Config{}) {
				t.Errorf("Load = %+v with an error, want the zero Config", got)
			}
		})
	}
}

// TestLoadGrantsNeedStateDir: with a sandboxed workflow and no state dir to
// check writes against, Load fails closed.
func TestLoadGrantsNeedStateDir(t *testing.T) {
	dir := writeConfig(t, "", map[string]string{"demo.toml": demo("", `run = ["/usr/bin/true"]`)})
	_, err := config.Load(config.Dirs{Config: dir})
	if err == nil || !strings.Contains(err.Error(), "state dir") {
		t.Errorf("Load with no state dir = %v, want an error naming the state dir", err)
	}
}

// stepTmp returns a new directory under /tmp, removed when the test ends,
// as written: /tmp is a link to /private/tmp on a Mac.
func stepTmp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "flows-own-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestLoadRefusesOwnDirsInStepTemp: with a sandboxed workflow, Load
// refuses a config dir, a state dir, the settings dir in it and a workflow
// file that lie, at their path or where their links lead, inside a temp
// dir every sandboxed step may write, in the /tmp and the /var form; with
// every workflow's sandbox off, the same dirs load.
func TestLoadRefusesOwnDirsInStepTemp(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the temp dirs every sandboxed step writes are paths on a Mac")
	}
	cases := []struct {
		name string
		// dirs makes the config dir, with workflows/demo.toml holding body,
		// and the state dir, and returns both and what the error names.
		dirs func(t *testing.T, body string) (cfg, state string, want []string)
	}{
		{"config dir in /tmp", func(t *testing.T, body string) (string, string, []string) {
			dir := stepTmp(t)
			write(t, filepath.Join(dir, "workflows", "demo.toml"), body)
			return dir, t.TempDir(), []string{
				"the config dir (" + dir + ") lies inside /private/tmp",
			}
		}},
		{"state dir in TMPDIR", func(t *testing.T, body string) (string, string, []string) {
			state := filepath.Join(configtest.StepTemp(t), "state")
			dir := writeConfig(t, "", map[string]string{"demo.toml": body})
			return dir, state, []string{"the state dir (" + state + ") lies inside /private/"}
		}},
		{
			"settings dir links into /tmp",
			func(t *testing.T, body string) (string, string, []string) {
				state := t.TempDir()
				settings := filepath.Join(state, "sandbox")
				symlink(t, stepTmp(t), settings)
				return writeConfig(t, "", map[string]string{"demo.toml": body}), state, []string{
					"the settings dir (" + settings + ") lies inside /private/tmp",
				}
			},
		},
		{"config dir links into /tmp", func(t *testing.T, body string) (string, string, []string) {
			real := stepTmp(t)
			write(t, filepath.Join(real, "workflows", "demo.toml"), body)
			dir := filepath.Join(t.TempDir(), "flows")
			symlink(t, real, dir)
			return dir, t.TempDir(), []string{
				"the config dir (" + dir + ") lies inside /private/tmp",
			}
		}},
		{
			"workflow file links into /tmp",
			func(t *testing.T, body string) (string, string, []string) {
				real := filepath.Join(stepTmp(t), "demo.toml")
				write(t, real, body)
				dir := t.TempDir()
				mkdirs(t, dir, "workflows")
				symlink(t, real, filepath.Join(dir, "workflows", "demo.toml"))
				return dir, t.TempDir(), []string{
					"the real directory of config file " + filepath.Join(
						dir,
						"workflows",
						"demo.toml",
					),
					"lies inside /private/tmp",
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", realTempDir(t))
			cfgDir, state, want := tc.dirs(t, demo("", `run = ["/usr/bin/true"]`))
			_, err := config.Load(config.Dirs{Config: cfgDir, State: state})
			for _, w := range append(want, "which every sandboxed step may write") {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Load = %v, want an error that names %q", err, w)
				}
			}
			cfgDir, state, _ = tc.dirs(t, demo(`sandbox = "off"`, `run = ["/usr/bin/true"]`))
			if _, err := config.Load(config.Dirs{Config: cfgDir, State: state}); err != nil {
				t.Errorf("Load with every sandbox off = %v, want no error", err)
			}
		})
	}
}

// TestLoadRefusesWriteOverStateInTemp: a write grant on a temp dir that
// holds the state dir is refused as reaching the state dir, at the path
// its links lead to; on a Mac, Load refuses the state dir there too.
func TestLoadRefusesWriteOverStateInTemp(t *testing.T) {
	t.Setenv("HOME", realTempDir(t))
	t.Setenv("PATH", "")
	tmp := configtest.StepTemp(t)
	real, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(tmp, "state")
	dir := writeConfig(t, "", map[string]string{
		"demo.toml": granted("", grantOf("writes", real), "/usr/bin/true"),
	})
	_, err = config.Load(config.Dirs{Config: dir, State: state})
	want := []string{fmt.Sprintf("grant: writes %q: is at, above or inside the state dir (%s)",
		real, filepath.Join(real, "state"))}
	if runtime.GOOS == "darwin" {
		want = append(want, "the state dir ("+state+") lies inside")
	}
	for _, w := range want {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("Load = %v, want an error that names %q", err, w)
		}
	}
}

// workflowRunning is a workflow name with the head lines and one step that
// runs cmd.
func workflowRunning(name, head, cmd string) string {
	return fmt.Sprintf("[workflow.%s]\n%s\n[[workflow.%s.step]]\nname = \"work\"\nrun = [%q]\n",
		name, head, name, cmd)
}

// TestLoadRefusesCommandInStepTemp: when a workflow is sandboxed, Load
// refuses a step command that lies, at its path or where its links lead,
// inside a temp dir every sandboxed step may write, in a sandboxed
// workflow and in one with sandbox = "off": a step of any workflow could
// rewrite it. With every workflow off, the same commands load.
func TestLoadRefusesCommandInStepTemp(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the temp dirs every sandboxed step writes are paths on a Mac")
	}
	t.Setenv("HOME", realTempDir(t))
	inFolders := filepath.Join(configtest.StepTemp(t), "b.sh")
	cases := []struct {
		name, head, cmd string
		want            []string
	}{
		{"sandboxed, in /tmp", "", "/tmp/flows-absent/a.sh", []string{
			`workflow "demo": step "work": run: "/tmp/flows-absent/a.sh" leads to ` +
				`"/private/tmp/flows-absent/a.sh", which lies inside /private/tmp`,
		}},
		{"off, in /var/folders", `sandbox = "off"`, inFolders, []string{
			fmt.Sprintf(`workflow "demo": step "work": run: %q leads to`, inFolders),
			"which lies inside /private/var/folders",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeConfig(t, "", map[string]string{
				"demo.toml":  workflowRunning("demo", tc.head, tc.cmd),
				"fence.toml": workflowRunning("fence", "", "/usr/bin/true"),
			})
			_, err := config.Load(config.Dirs{Config: dir, State: t.TempDir()})
			for _, w := range append(tc.want, "which every sandboxed step may write",
				"keep commands in the flows config dir or a tool dir") {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("Load = %v, want an error that names %q", err, w)
				}
			}
			off := `sandbox = "off"`
			dir = writeConfig(t, "", map[string]string{
				"demo.toml":  workflowRunning("demo", off, tc.cmd),
				"fence.toml": workflowRunning("fence", off, "/usr/bin/true"),
			})
			if _, err := config.Load(config.Dirs{Config: dir, State: t.TempDir()}); err != nil {
				t.Errorf("Load with every sandbox off = %v, want no error", err)
			}
		})
	}
}

// TestLoadRefusesWritesPastDotWalkCap: when a directory among the dot
// entries holds more entries than the walk for their links reads, Load
// refuses a config with a write grant and says why, rather than check
// fewer links; the same config with no write grant loads.
func TestLoadRefusesWritesPastDotWalkCap(t *testing.T) {
	f := newGrantFixture(t)
	big := filepath.Join(f.home, ".cache", "big")
	mkdirs(t, f.home, ".cache/big")
	for i := range 10001 { // one more than the walk reads in one directory
		if err := os.Mkdir(filepath.Join(big, strconv.Itoa(i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := f.load(t, granted("", grantOf("writes", "~/demo/out"), "/usr/bin/true"))
	want := big + " holds more than 10000 entries"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Load with a write grant = %v, want an error that says %q", err, want)
	}
	if _, err := f.load(t, granted("", grantOf("reads", "~/demo/in"), "/usr/bin/true")); err != nil {
		t.Errorf("Load with no write grant = %v, want no error", err)
	}
}

// TestLoadRefusesWritesPastLinkChainCap: when a dot link starts a chain of
// more links than Load follows, Load refuses a config with a write grant
// and says why, rather than check fewer places; the same config with no
// write grant loads.
func TestLoadRefusesWritesPastLinkChainCap(t *testing.T) {
	f := newGrantFixture(t)
	mkdirs(t, f.home, "long")
	symlink(t, filepath.Join(f.home, "long", "1"), filepath.Join(f.home, ".long"))
	for i := 1; i <= 32; i++ { // with ~/.long, one more link than Load follows
		symlink(t, filepath.Join(f.home, "long", strconv.Itoa(i+1)),
			filepath.Join(f.home, "long", strconv.Itoa(i)))
	}
	_, err := f.load(t, granted("", grantOf("writes", "~/demo/out"), "/usr/bin/true"))
	want := filepath.Join(f.home, ".long") + " starts a chain of more than 32 links"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Load with a write grant = %v, want an error that says %q", err, want)
	}
	if _, err := f.load(t, granted("", grantOf("reads", "~/demo/in"), "/usr/bin/true")); err != nil {
		t.Errorf("Load with no write grant = %v, want no error", err)
	}
}
