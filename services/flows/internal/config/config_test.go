package config_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/services/flows/internal/config"
	"github.com/mad01/thismoon/services/flows/internal/config/configtest"
)

// TestMain moves the temp dir out of the temp dirs a sandboxed step may
// write, where Load refuses the config and state dirs of a config with a
// sandboxed workflow.
func TestMain(m *testing.M) {
	os.Exit(configtest.Main(m))
}

// writeConfig writes a config dir: config.toml when service is not empty,
// and each of workflows as workflows/<name>.
func writeConfig(t *testing.T, service string, workflows map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if service != "" {
		write(t, filepath.Join(dir, "config.toml"), service)
	}
	for name, body := range workflows {
		write(t, filepath.Join(dir, "workflows", name), body)
	}
	return dir
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// dirsOf is the Dirs of a test config in dir, with a state dir of its own.
func dirsOf(dir string) config.Dirs {
	return config.Dirs{Config: dir, State: filepath.Join(dir, "state")}
}

// relFiles makes each workflow's File relative to dir, so a want can name it.
func relFiles(t *testing.T, dir string, cfg config.Config) config.Config {
	t.Helper()
	for i, wf := range cfg.Workflows {
		rel, err := filepath.Rel(dir, wf.File)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Workflows[i].File = rel
	}
	return cfg
}

const fullWorkflow = `
[workflow.demo]
on       = ["demo.hello", "demo.more.*"]
schedule = { daily = "07:30", overlap = "start" }
workers  = 2
limit    = { tries = 40, per = "24h" }
emit     = "demo.done"
emit_failed = "demo.failed"
sandbox  = "on"
[workflow.demo.grant]
hosts  = ["api.example.com", "*.example.org", "example.net:8443"]
reads  = ["~/bin"]
writes = ["~/out/"]
[[workflow.demo.step]]
name    = "work"
run     = ["~/bin/do-work.sh", "--flag"]
tries   = 5
backoff = ["1m", "10m", "1h"]
timeout = "5m"
[[workflow.demo.step]]
name = "ack"
wait = "7d"
[[workflow.demo.step]]
name = "forever"
wait = "0"
[[workflow.demo.wake]]
kind = "demo.approved"
wait = "ack"
tag  = "subject"
`

// defaultStep is a run step with every default applied.
func defaultStep(name string, run ...string) config.Step {
	return config.Step{
		Name:    name,
		Kind:    config.StepRun,
		Run:     run,
		Tries:   config.DefaultTries,
		Backoff: []time.Duration{10 * time.Second, time.Minute},
		Timeout: config.DefaultTimeout,
	}
}

// lookPath is where Load resolves the bare command name to.
func lookPath(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// realTempDir is t.TempDir with its links resolved. On the Mac it lies
// under /var, a link to /private/var, and Load refuses a grant path that
// lies under a link.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// mkdirs makes each of rels under dir.
func mkdirs(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		if err := os.MkdirAll(filepath.Join(dir, rel), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// clearSettings checks that Load rendered settings for each sandboxed
// workflow of cfg and none for the others, then clears them, so a want
// need not hold the JSON; the render has tests of its own.
func clearSettings(t *testing.T, cfg config.Config) config.Config {
	t.Helper()
	for i, wf := range cfg.Workflows {
		if (wf.Settings == nil) != wf.SandboxOff {
			t.Errorf("workflow %s: SandboxOff %t with Settings %q",
				wf.Name, wf.SandboxOff, wf.Settings)
		}
		cfg.Workflows[i].Settings = nil
	}
	return cfg
}

func TestLoad(t *testing.T) {
	t.Setenv("EVENTS_BASE_URL", "")
	home := realTempDir(t)
	t.Setenv("HOME", home)
	mkdirs(t, home, "bin", "out")
	defaults := config.Config{
		EventsURL:  notify.DefaultBaseURL,
		PruneAfter: config.DefaultPruneAfter,
	}
	cases := []struct {
		name      string
		service   string
		workflows map[string]string
		want      config.Config
	}{
		{name: "nothing", want: defaults},
		{
			name:    "service settings",
			service: "events_url = \"http://127.0.0.1:9999\"\nprune_after = \"2d\"\n[limit]\ntries = 300\nper = \"24h\"\n",
			want: config.Config{
				EventsURL:  "http://127.0.0.1:9999",
				PruneAfter: 48 * time.Hour,
				Limit:      config.Limit{Tries: 300, Per: 24 * time.Hour},
			},
		},
		{
			name:      "every field",
			workflows: map[string]string{"demo.toml": fullWorkflow},
			want: with(defaults, config.Workflow{
				Name: "demo",
				File: "workflows/demo.toml",
				On:   []string{"demo.hello", "demo.more.*"},
				Schedule: config.Schedule{
					Kind: config.ScheduleDaily, Hour: 7, Minute: 30, Overlap: config.OverlapStart,
				},
				Workers:    2,
				Limit:      config.Limit{Tries: 40, Per: 24 * time.Hour},
				Emit:       "demo.done",
				EmitFailed: "demo.failed",
				Grant: config.Grant{
					Hosts:  []string{"api.example.com", "*.example.org", "example.net:8443"},
					Reads:  []string{filepath.Join(home, "bin")},
					Writes: []string{filepath.Join(home, "out")},
				},
				Steps: []config.Step{
					{
						Name:    "work",
						Kind:    config.StepRun,
						Run:     []string{"~/bin/do-work.sh", "--flag"},
						Tries:   5,
						Backoff: []time.Duration{time.Minute, 10 * time.Minute, time.Hour},
						Timeout: 5 * time.Minute,
					},
					{Name: "ack", Kind: config.StepWait, Wait: 7 * 24 * time.Hour},
					{Name: "forever", Kind: config.StepWait},
				},
				Wakes: []config.Wake{{Kind: "demo.approved", Wait: "ack", Tag: "subject"}},
			}),
		},
		{
			name: "defaults, two workflows in one file",
			workflows: map[string]string{"two.toml": `
[workflow.b]
[[workflow.b.step]]
name = "one"
run  = ["true"]
[workflow.a]
workers = 0
[[workflow.a.step]]
name = "one"
run  = ["sh", "-c", "exit 0"]
`},
			want: with(defaults,
				config.Workflow{
					Name: "a", File: "workflows/two.toml", Workers: 1,
					Steps: []config.Step{defaultStep("one", lookPath(t, "sh"), "-c", "exit 0")},
				},
				config.Workflow{
					Name: "b", File: "workflows/two.toml", Workers: 1,
					Steps: []config.Step{defaultStep("one", lookPath(t, "true"))},
				}),
		},
		{
			name: "two files, other files skipped",
			workflows: map[string]string{
				"z.toml":    "[workflow.first]\n[[workflow.first.step]]\nname = \"s\"\nrun = [\"true\"]\n",
				"a.toml":    "[workflow.second]\n[[workflow.second.step]]\nname = \"s\"\nrun = [\"true\"]\n",
				"notes.txt": "not toml",
			},
			want: with(defaults,
				config.Workflow{
					Name: "first", File: "workflows/z.toml", Workers: 1,
					Steps: []config.Step{defaultStep("s", lookPath(t, "true"))},
				},
				config.Workflow{
					Name: "second", File: "workflows/a.toml", Workers: 1,
					Steps: []config.Step{defaultStep("s", lookPath(t, "true"))},
				}),
		},
		{
			name: "sandbox off",
			workflows: map[string]string{
				"off.toml": demo(`sandbox = "off"`, `run = ["~/elsewhere/tool"]`),
			},
			want: with(defaults, config.Workflow{
				Name: "demo", File: "workflows/off.toml", Workers: 1, SandboxOff: true,
				Steps: []config.Step{defaultStep("work", "~/elsewhere/tool")},
			}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeConfig(t, tc.service, tc.workflows)
			got, err := config.Load(dirsOf(dir))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			got = clearSettings(t, got)
			if got = relFiles(t, dir, got); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Load =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func with(cfg config.Config, flows ...config.Workflow) config.Config {
	cfg.Workflows = flows
	return cfg
}

// TestLoadTakesAScheduleUpToPruneAfter: a schedule whose firings come at
// most prune_after apart loads; a daily one counts 24h.
func TestLoadTakesAScheduleUpToPruneAfter(t *testing.T) {
	dir := writeConfig(t, `prune_after = "1d"`, map[string]string{
		"a.toml": demo(`schedule = { daily = "07:30" }`, `run = ["true"]`),
		"b.toml": strings.ReplaceAll(demo(`schedule = { every = "24h" }`, `run = ["true"]`),
			"demo", "other"),
	})
	if _, err := config.Load(dirsOf(dir)); err != nil {
		t.Errorf("Load = %v, want both schedules taken", err)
	}
}

func TestLoadMissingDir(t *testing.T) {
	t.Setenv("EVENTS_BASE_URL", "http://127.0.0.1:1234")
	got, err := config.Load(dirsOf(filepath.Join(t.TempDir(), "absent")))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := config.Config{EventsURL: "http://127.0.0.1:1234", PruneAfter: config.DefaultPruneAfter}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
}

// demo is a workflows file that declares workflow demo, with the head
// lines in its table and one step "work" with the step lines.
func demo(head, stepLines string) string {
	return "[workflow.demo]\n" + head + "\n[[workflow.demo.step]]\nname = \"work\"\n" + stepLines + "\n"
}

func TestLoadRefuses(t *testing.T) {
	cases := []struct {
		name    string
		service string
		file    string // the body of workflows/bad.toml
		want    []string
	}{
		{
			"service unknown key",
			"prune_afterr = \"1h\"",
			"",
			[]string{"config.toml", `"prune_afterr"`},
		},
		{"service bad span", `prune_after = "soon"`, "", []string{"config.toml", "prune_after"}},
		{
			"service bad url",
			`events_url = "localhost:7430"`,
			"",
			[]string{"config.toml", "events_url"},
		},
		{"service limit no per", "[limit]\ntries = 3", "", []string{"config.toml", "limit: per"}},
		{
			"service limit no tries",
			"[limit]\nper = \"1h\"",
			"",
			[]string{"config.toml", "limit: tries"},
		},
		{"not toml", "", "[workflow.demo", []string{"bad.toml"}},
		{
			"unknown key",
			"",
			demo("", `run = ["true"]`+"\ntimout = \"1m\""),
			[]string{"bad.toml", `"workflow.demo.step.timout"`},
		},
		{
			"unknown top key",
			"",
			"name = \"x\"\n" + demo("", `run = ["true"]`),
			[]string{"bad.toml", `"name"`},
		},
		{
			"workflow name",
			"",
			"[workflow.Demo]\n[[workflow.Demo.step]]\nname = \"s\"\nrun = [\"true\"]",
			[]string{"bad.toml", `workflow "Demo"`, "name must match"},
		},
		{
			"workflow name too long",
			"",
			"[workflow.abcdefghijklmnopqrstuvwxy]\n[[workflow.abcdefghijklmnopqrstuvwxy.step]]\nname = \"s\"\nrun = [\"true\"]",
			[]string{"bad.toml", "name must match"},
		},
		{
			"workflow name dot",
			"",
			"[workflow.\"a.b\"]\n[[workflow.\"a.b\".step]]\nname = \"s\"\nrun = [\"true\"]",
			[]string{"bad.toml", `workflow "a.b"`},
		},
		{
			"no steps",
			"",
			"[workflow.demo]\nworkers = 1",
			[]string{"bad.toml", `workflow "demo"`, "no steps"},
		},
		{
			"workers",
			"",
			"[workflow.demo]\nworkers = -1\n[[workflow.demo.step]]\nname = \"s\"\nrun = [\"true\"]",
			[]string{"bad.toml", `workflow "demo"`, "workers"},
		},
		{
			"step name",
			"",
			demo(
				"",
				`run = ["true"]`,
			) + "[[workflow.demo.step]]\nname = \"Work\"\nrun = [\"true\"]",
			[]string{"bad.toml", `step "Work"`, "name must match"},
		},
		{
			"step name underscore",
			"",
			"[workflow.demo]\n[[workflow.demo.step]]\nname = \"_emit\"\nrun = [\"true\"]",
			[]string{"bad.toml", `step "_emit"`, `"_"`},
		},
		{
			"step no name",
			"",
			"[workflow.demo]\n[[workflow.demo.step]]\nrun = [\"true\"]",
			[]string{"bad.toml", "step 1", "no name"},
		},
		{
			"step name twice",
			"",
			demo("", `run = ["true"]`) + "[[workflow.demo.step]]\nname = \"work\"\nwait = \"1h\"",
			[]string{"bad.toml", `step "work"`, "earlier step"},
		},
		{
			"run and wait",
			"",
			demo("", "run = [\"true\"]\nwait = \"1h\""),
			[]string{"bad.toml", `step "work"`, "both run and wait"},
		},
		{"neither", "", demo("", ""), []string{"bad.toml", `step "work"`, "neither"}},
		{
			"empty run",
			"",
			demo("", "run = []"),
			[]string{"bad.toml", `step "work"`, "run needs a command"},
		},
		{
			"empty command",
			"",
			demo("", `run = [""]`),
			[]string{"bad.toml", `step "work"`, "run needs a command"},
		},
		{
			"tries zero",
			"",
			demo("", "run = [\"true\"]\ntries = 0"),
			[]string{"bad.toml", `step "work"`, "tries"},
		},
		{
			"bad backoff",
			"",
			demo("", "run = [\"true\"]\nbackoff = [\"1m\", \"later\"]"),
			[]string{"bad.toml", `step "work"`, "backoff"},
		},
		{
			"bad timeout",
			"",
			demo("", "run = [\"true\"]\ntimeout = \"-5m\""),
			[]string{"bad.toml", `step "work"`, "timeout"},
		},
		{"bad wait", "", demo("", `wait = "forever"`), []string{"bad.toml", `step "work"`, "wait"}},
		{
			"wait with tries",
			"",
			demo("", "wait = \"1h\"\ntries = 2"),
			[]string{"bad.toml", `step "work"`, "run step"},
		},
		{
			"wake no wait step",
			"",
			demo(
				"",
				`run = ["true"]`,
			) + "[[workflow.demo.wake]]\nkind = \"demo.ok\"\nwait = \"work\"\ntag = \"t\"",
			[]string{"bad.toml", "wake 1", `wait "work"`},
		},
		{
			"wake no kind",
			"",
			demo("", `wait = "0"`) + "[[workflow.demo.wake]]\nwait = \"work\"\ntag = \"t\"",
			[]string{"bad.toml", "wake 1", "kind"},
		},
		{
			"wake no tag",
			"",
			demo("", `wait = "0"`) + "[[workflow.demo.wake]]\nkind = \"demo.ok\"\nwait = \"work\"",
			[]string{"bad.toml", "wake 1", "no tag"},
		},
		{
			"on kind",
			"",
			demo("on = [\"Demo.Hello\"]", `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `on: "Demo.Hello"`},
		},
		{
			"on star alone",
			"",
			demo("on = [\"*\"]", `run = ["true"]`),
			[]string{"bad.toml", `on: "*"`},
		},
		{
			"on star mid",
			"",
			demo("on = [\"demo.*.x\"]", `run = ["true"]`),
			[]string{"bad.toml", `on: "demo.*.x"`},
		},
		{
			"emit kind",
			"",
			demo("emit = \"demo.*\"", `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, "emit"},
		},
		{
			"emit starts itself",
			"",
			demo("on = [\"demo.done\"]\nemit = \"demo.done\"", `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo"`,
				`emit: "demo.done" matches its own on entry "demo.done"`,
			},
		},
		{
			"emit starts itself by prefix",
			"",
			demo("on = [\"a.b\", \"demo.*\"]\nemit = \"demo.done\"", `run = ["true"]`),
			[]string{"bad.toml", `on entry "demo.*"`},
		},
		{
			"emit_failed kind",
			"",
			demo("emit_failed = \"Demo.Failed\"", `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo"`,
				`emit_failed: "Demo.Failed" is not an event kind`,
			},
		},
		{
			"emit_failed starts itself",
			"",
			demo("on = [\"demo.failed\"]\nemit_failed = \"demo.failed\"", `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo"`,
				`emit_failed: "demo.failed" matches its own on entry "demo.failed"`,
			},
		},
		{
			"emit_failed starts itself by prefix",
			"",
			demo(
				"on = [\"demo.*\"]\nemit = \"x.done\"\nemit_failed = \"demo.failed\"",
				`run = ["true"]`,
			),
			[]string{"bad.toml", `emit_failed: "demo.failed" matches its own on entry "demo.*"`},
		},
		{
			"limit no per",
			"",
			demo("limit = { tries = 4 }", `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, "limit: per"},
		},
		{
			"limit tries",
			"",
			demo("limit = { tries = 0, per = \"1h\" }", `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, "limit: tries"},
		},
		{
			"limit unknown key",
			"",
			demo("limit = { tries = 1, per = \"1h\", burst = 2 }", `run = ["true"]`),
			[]string{"bad.toml", `"workflow.demo.limit.burst"`},
		},
		{
			"schedule empty",
			"",
			demo("schedule = {}", `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, "schedule: has neither every nor daily"},
		},
		{
			"schedule overlap alone",
			"",
			demo(`schedule = { overlap = "start" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, "schedule: has neither every nor daily"},
		},
		{
			"schedule every and daily",
			"",
			demo(`schedule = { every = "1h", daily = "07:30" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, "schedule: has both every and daily"},
		},
		{
			"schedule every below a minute",
			"",
			demo(`schedule = { every = "30s" }`, `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo": schedule: every 30s: use whole minutes, at least 1m`,
			},
		},
		{
			"schedule every not whole minutes",
			"",
			demo(`schedule = { every = "90s" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo": schedule: every 1m30s: use whole minutes`},
		},
		{
			"schedule every not a span",
			"",
			demo(`schedule = { every = "hourly" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `schedule: every: must be a positive span`},
		},
		{
			"schedule every negative",
			"",
			demo(`schedule = { every = "-15m" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `schedule: every: must be a positive span`},
		},
		{
			"schedule every empty",
			"",
			demo(`schedule = { every = "" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `schedule: every: must be a positive span`},
		},
		{
			"schedule daily one digit hour",
			"",
			demo(`schedule = { daily = "7:30" }`, `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo"`,
				`schedule: daily: must be "HH:MM"`,
				`got "7:30"`,
			},
		},
		{
			"schedule daily hour 24",
			"",
			demo(`schedule = { daily = "24:00" }`, `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo": schedule: daily 24:00: use a time from 00:00 to 23:59`,
			},
		},
		{
			"schedule daily minute 60",
			"",
			demo(`schedule = { daily = "07:60" }`, `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo": schedule: daily 07:60: use a time from 00:00 to 23:59`,
			},
		},
		{
			"schedule daily seconds",
			"",
			demo(`schedule = { daily = "07:30:00" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `schedule: daily`},
		},
		{
			"schedule daily twelve hour",
			"",
			demo(`schedule = { daily = "7:30pm" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `schedule: daily`},
		},
		{
			"schedule daily empty",
			"",
			demo(`schedule = { daily = "" }`, `run = ["true"]`),
			[]string{"bad.toml", `workflow "demo"`, `schedule: daily`},
		},
		{
			"schedule overlap",
			"",
			demo(`schedule = { every = "1m", overlap = "skip" }`, `run = ["true"]`),
			[]string{
				"bad.toml",
				`workflow "demo"`,
				`schedule: overlap must be "wait" or "start", got "skip"`,
			},
		},
		{
			"schedule every longer than prune_after",
			`prune_after = "90m"`,
			demo(`schedule = { every = "2h" }`, `run = ["true"]`),
			[]string{
				"bad.toml", `workflow "demo"`,
				"schedule: every 2h fires every 2h, longer than prune_after 1h30m",
				"set prune_after to at least 2h",
			},
		},
		{
			"schedule daily longer than prune_after",
			`prune_after = "12h"`,
			demo(`schedule = { daily = "07:30" }`, `run = ["true"]`),
			[]string{
				"bad.toml", `workflow "demo"`,
				"schedule: daily 07:30 fires every 24h, longer than prune_after 12h",
			},
		},
		{
			"schedule unknown key",
			"",
			demo(`schedule = { daily = "07:30", weekday = "mon" }`, `run = ["true"]`),
			[]string{"bad.toml", `"workflow.demo.schedule.weekday"`},
		},
		{
			"schedule not a table",
			"",
			demo(`schedule = "15m"`, `run = ["true"]`),
			[]string{"bad.toml", "schedule"},
		},
		{
			"relative command",
			"",
			demo("", `run = ["./work.sh"]`),
			[]string{"bad.toml", `step "work"`, `"./work.sh" is a relative path`},
		},
		{
			"relative command in a dir",
			"",
			demo("", `run = ["bin/work"]`),
			[]string{"bad.toml", `step "work"`, `"bin/work" is a relative path`},
		},
		{
			"command not on the PATH",
			"",
			demo("", `run = ["no-such-flows-command"]`),
			[]string{"bad.toml", `step "work"`, `"no-such-flows-command" is not on the PATH (`},
		},
		{
			"ring of two",
			"",
			emitting("a", "b.done", "a.done") + emitting("b", "a.done", "b.done"),
			[]string{
				"workflows a, b start each other without end",
				`a emits "a.done", which starts b`, `b emits "b.done", which starts a`,
			},
		},
		{
			"ring of three, by prefix",
			"",
			emitting(
				"a",
				"c.*",
				"a.x",
			) + emitting(
				"b",
				"a.x",
				"b.x",
			) + emitting(
				"c",
				"b.x",
				"c.done",
			),
			[]string{
				"workflows a, b, c start each other without end",
				`a emits "a.x", which starts b`, `b emits "b.x", which starts c`, `c emits "c.done", which starts a`,
			},
		},
		{
			"ring through emit_failed",
			"",
			emittingOnFailure("a", "b.done", "a.failed") + emitting("b", "a.failed", "b.done"),
			[]string{
				"workflows a, b start each other without end",
				`a emits "a.failed" when a run fails, which starts b`,
				`b emits "b.done", which starts a`,
			},
		},
		{
			"ring of three through emit_failed only",
			"",
			emittingOnFailure("a", "c.failed", "a.failed") +
				emittingOnFailure("b", "a.failed", "b.failed") +
				emittingOnFailure("c", "b.failed", "c.failed"),
			[]string{
				"workflows a, b, c start each other without end",
				`a emits "a.failed" when a run fails, which starts b`,
				`c emits "c.failed" when a run fails, which starts a`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{}
			if tc.file != "" {
				files["bad.toml"] = tc.file
			}
			got, err := config.Load(dirsOf(writeConfig(t, tc.service, files)))
			if err == nil {
				t.Fatalf("Load = %+v, nil, want an error", got)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load error %q does not name %q", err, want)
				}
			}
			if !reflect.DeepEqual(got, config.Config{}) {
				t.Errorf("Load = %+v with an error, want the zero Config", got)
			}
		})
	}
}

// emitting declares the workflow name, started by the kind on and emitting
// the kind emit, with one step.
func emitting(name, on, emit string) string {
	return fmt.Sprintf(
		"[workflow.%s]\non = [%q]\nemit = %q\n[[workflow.%s.step]]\nname = \"s\"\nrun = [\"true\"]\n",
		name,
		on,
		emit,
		name,
	)
}

// emittingOnFailure declares the workflow name, started by the kind on and
// emitting the kind emitFailed when a run fails, with one step.
func emittingOnFailure(name, on, emitFailed string) string {
	return fmt.Sprintf(
		"[workflow.%s]\non = [%q]\nemit_failed = %q\n"+
			"[[workflow.%s.step]]\nname = \"s\"\nrun = [\"true\"]\n",
		name, on, emitFailed, name,
	)
}

// TestLoadTakesAChain: workflows that start each other in a line, not a
// ring, load, by either kind they emit.
func TestLoadTakesAChain(t *testing.T) {
	dir := writeConfig(
		t,
		"",
		map[string]string{"chain.toml": emitting("a", "demo.hello", "a.done") +
			emittingOnFailure("b", "a.done", "b.failed") + emitting("c", "b.failed", "c.done")},
	)
	got, err := config.Load(dirsOf(dir))
	if err != nil {
		t.Fatalf("Load of a chain: %v", err)
	}
	if len(got.Workflows) != 3 {
		t.Errorf("Load = %d workflows, want 3", len(got.Workflows))
	}
}

// TestLoadRingByBothKinds: when both kinds a workflow emits start the next
// workflow of a ring, the ring is one error that names both hops.
func TestLoadRingByBothKinds(t *testing.T) {
	both := "[workflow.a]\non = [\"b.done\"]\nemit = \"a.done\"\nemit_failed = \"a.failed\"\n" +
		"[[workflow.a.step]]\nname = \"s\"\nrun = [\"true\"]\n"
	dir := writeConfig(t, "", map[string]string{
		"ring.toml": both + emitting("b", "a.*", "b.done"),
	})
	_, err := config.Load(dirsOf(dir))
	if err == nil {
		t.Fatal("Load of a ring = nil error, want one")
	}
	msg := err.Error()
	if n := strings.Count(msg, "start each other without end"); n != 1 {
		t.Errorf("Load error %q names %d rings, want 1", msg, n)
	}
	for _, want := range []string{
		`a emits "a.done", which starts b`,
		`a emits "a.failed" when a run fails, which starts b`,
		`b emits "b.done", which starts a`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("Load error %q does not name %q", msg, want)
		}
	}
}

// TestLoadResolvesBareCommands: a bare command name becomes the absolute
// path the PATH holds for it; an absolute path and a ~/ path stay as they
// are.
func TestLoadResolvesBareCommands(t *testing.T) {
	bin := t.TempDir()
	write(t, filepath.Join(bin, "tool"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(bin, "tool"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dir := writeConfig(t, "", map[string]string{"demo.toml": `
[workflow.demo]
sandbox = "off"
[[workflow.demo.step]]
name = "bare"
run  = ["tool", "x"]
[[workflow.demo.step]]
name = "abs"
run  = ["/bin/echo"]
[[workflow.demo.step]]
name = "home"
run  = ["~/bin/tool"]
`})
	got, err := config.Load(dirsOf(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var argv [][]string
	for _, s := range got.Workflows[0].Steps {
		argv = append(argv, s.Run)
	}
	want := [][]string{{filepath.Join(bin, "tool"), "x"}, {"/bin/echo"}, {"~/bin/tool"}}
	if !reflect.DeepEqual(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

// TestLoadRefusesAll checks that each bad file is reported, and that a bad
// file keeps the good ones from loading too.
func TestLoadRefusesAll(t *testing.T) {
	dir := writeConfig(t, "", map[string]string{
		"a-bad.toml": demo("", `run = []`),
		"b-good.toml": "[workflow.good]\n[[workflow.good.step]]\nname = \"s\"\n" +
			"run = [\"true\"]\n",
		"c-bad.toml": "[workflow.other]\n[[workflow.other.step]]\nname = \"s\"\nwait = \"x\"\n",
		"d-dup.toml": "[workflow.good]\n[[workflow.good.step]]\nname = \"s\"\nrun = [\"true\"]\n",
	})
	got, err := config.Load(dirsOf(dir))
	if err == nil {
		t.Fatalf("Load = %+v, nil, want an error", got)
	}
	for _, want := range []string{
		"a-bad.toml: workflow \"demo\"",
		"c-bad.toml: workflow \"other\"",
		"d-dup.toml: workflow \"good\": also declared in " + filepath.Join(dir, "workflows", "b-good.toml"),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Load error %q does not name %q", err, want)
		}
	}
	if len(got.Workflows) != 0 {
		t.Errorf("Load returned %d workflows with an error, want none", len(got.Workflows))
	}
}

func TestStartsOn(t *testing.T) {
	wf := config.Workflow{On: []string{"demo.hello", "pr.*"}}
	cases := []struct {
		kind string
		want bool
	}{
		{"demo.hello", true},
		{"demo.hello.x", false},
		{"demo", false},
		{"pr.approved", true},
		{"pr.a.b", true},
		{"pr", false},
		{"prx.approved", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := wf.StartsOn(tc.kind); got != tc.want {
			t.Errorf("StartsOn(%q) = %v, want %v", tc.kind, got, tc.want)
		}
	}
}

// TestLoadSchedule: each form of schedule loads to its values, with the
// overlap "wait" when the file leaves it out.
func TestLoadSchedule(t *testing.T) {
	every := func(d time.Duration, o config.Overlap) config.Schedule {
		return config.Schedule{Kind: config.ScheduleEvery, Every: d, Overlap: o}
	}
	daily := func(hour, minute int, o config.Overlap) config.Schedule {
		return config.Schedule{Kind: config.ScheduleDaily, Hour: hour, Minute: minute, Overlap: o}
	}
	cases := []struct {
		name string
		head string // the lines of the [workflow.demo] table
		want config.Schedule
	}{
		{"none", "", config.Schedule{}},
		{"every smallest", `schedule = { every = "1m" }`, every(time.Minute, config.OverlapWait)},
		{
			"every minutes",
			`schedule = { every = "15m" }`,
			every(15*time.Minute, config.OverlapWait),
		},
		{
			"every seconds in whole minutes",
			`schedule = { every = "120s" }`,
			every(2*time.Minute, config.OverlapWait),
		},
		{
			"every hours and minutes",
			`schedule = { every = "1h30m" }`,
			every(90*time.Minute, config.OverlapWait),
		},
		{"every days", `schedule = { every = "1d" }`, every(24*time.Hour, config.OverlapWait)},
		{
			"every overlap wait",
			`schedule = { every = "5m", overlap = "wait" }`,
			every(5*time.Minute, config.OverlapWait),
		},
		{
			"every overlap start",
			`schedule = { every = "5m", overlap = "start" }`,
			every(5*time.Minute, config.OverlapStart),
		},
		{"daily", `schedule = { daily = "07:30" }`, daily(7, 30, config.OverlapWait)},
		{"daily midnight", `schedule = { daily = "00:00" }`, daily(0, 0, config.OverlapWait)},
		{
			"daily last minute, overlap start",
			`schedule = { daily = "23:59", overlap = "start" }`,
			daily(23, 59, config.OverlapStart),
		},
		{
			"table form",
			"[workflow.demo.schedule]\nevery = \"10m\"\noverlap = \"start\"",
			every(10*time.Minute, config.OverlapStart),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeConfig(
				t,
				"",
				map[string]string{"demo.toml": demo(tc.head, `run = ["true"]`)},
			)
			got, err := config.Load(dirsOf(dir))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if s := got.Workflows[0].Schedule; s != tc.want {
				t.Errorf("Schedule = %+v, want %+v", s, tc.want)
			}
		})
	}
}

func TestScheduleSpec(t *testing.T) {
	cases := []struct {
		s    config.Schedule
		want string
	}{
		{config.Schedule{}, ""},
		{config.Schedule{Kind: config.ScheduleEvery, Every: time.Minute}, "every 1m"},
		{config.Schedule{Kind: config.ScheduleEvery, Every: 15 * time.Minute}, "every 15m"},
		{config.Schedule{Kind: config.ScheduleEvery, Every: 20 * time.Minute}, "every 20m"},
		{config.Schedule{Kind: config.ScheduleEvery, Every: time.Hour}, "every 1h"},
		{config.Schedule{Kind: config.ScheduleEvery, Every: 90 * time.Minute}, "every 1h30m"},
		{config.Schedule{Kind: config.ScheduleEvery, Every: 24 * time.Hour}, "every 24h"},
		{config.Schedule{Kind: config.ScheduleDaily, Hour: 7, Minute: 30}, "daily 07:30"},
		{
			config.Schedule{Kind: config.ScheduleDaily, Overlap: config.OverlapStart},
			"daily 00:00",
		},
	}
	for _, tc := range cases {
		if got := tc.s.Spec(); got != tc.want {
			t.Errorf("Spec of %+v = %q, want %q", tc.s, got, tc.want)
		}
	}
}
