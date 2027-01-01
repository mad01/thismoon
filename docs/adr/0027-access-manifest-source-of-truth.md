# ADR-0027: An access manifest beside the code is the source of sandbox policy

**Date:** 2026-10-25
**Status:** Accepted, amended 2026-12-12, 2026-12-28, 2026-12-30 and 2027-01-01

**Scope:** every process the fleet sandboxes: the t-man services whose srt
settings ship here, and the consuming repo's MCP servers and install steps.
Adds `kit/access` and `tools/srtspec`, changes `recipes/speak/srt-run.sh`,
and makes `catalog validate` require the manifest. Builds on the
2026-10-25 amendments to ADR-0006.

**Amended by PR #500 (2026-11-14):** the launcher is now
`recipes/srtspec/srt-run.sh`. It moved from the speak recipe to the srtspec
recipe, and the installed path is unchanged.

**Amended 2026-12-28:** `tools/srtspec` and its recipe, the launcher
included, moved to [mad01/srtspec](https://github.com/mad01/srtspec).
The settings files here are rendered and checked by the srtspec version the
root `Makefile` pins.

**Amended 2026-12-30:** `kit/access`, the manifest schema and its renderer,
moved to [mad01/moon-kit](https://github.com/mad01/moon-kit) as the package
`access`. flows renders its grants through it and srtspec imports it too, each
at the moon-kit version its own `go.mod` pins.

## Context

Each sandboxed process ran under a hand-written srt settings file, the JSON
srt (anthropics/sandbox-runtime) turns into a seatbelt profile. The JSON is
what the kernel enforces, but it doesn't say why. A reviewer couldn't tell
the listening port from a loopback post, the binary's read from a store's,
or a missing host from a deliberately empty list. The fleet rules (no bare
`*` host, `~` read-denied, no write into the policy directory) were
re-checked after the fact by a shell test, one service at a time.

The same JSON also had to serve two audiences. What a process needs is a
property of its code and belongs beside it. What one machine adds (another
code root, a host only it talks to) is a property of that machine. With one
file per process, a machine-specific need meant forking the file into the
consuming repo, and a reader couldn't tell which entries were which.

Nothing answered the question a live machine asks: what does this process
get once srt-run merges `SRT_RUN_ALLOW_DOMAINS` in?

## Decision

The access manifest is the source of truth, and the srt settings file is
derived from it.

- **Where it lives.** A component declares `spec.access` in its
  `service-info.yaml`, the catalog descriptor that already sits beside its
  code. A recipe directory with no component uses a standalone
  `access.yaml` with the same block. With the YAML beside the code, a change
  to what a process does and to what it may reach lands in one diff. The
  catalog can also read and validate the posture without a second file
  format.
- **What it says.** A short, closed vocabulary: `sandbox` (srt, seatbelt,
  none, with a `reason` unless srt), `listen`, `local`, `egress`, `reads`,
  `writes` (with the `workdir` and `temp` symbols), `tls`, `deny`, and `extra`
  for raw srt keys merged last. A machine-specific host is written as the
  literal `via SRT_RUN_ALLOW_DOMAINS`, never a hostname. Decoding is strict.
- **How it becomes JSON.** `srtspec` renders from a fleet default: `~`
  read-denied, writes only to the temp roots, no hosts, and local binding
  only when the manifest listens or names a loopback peer. It checks the
  invariants on the result, `extra` included. Output is deterministic, and
  CI renders every manifest and fails on any diff. A settings file no
  manifest renders is an error.
- **What a machine adds.** `~/.config/srt/<label>.local.json` is merged by
  srt-run at launch with `SRT_RUN_ALLOW_DOMAINS`. It may only widen: add to
  the allow lists and turn on local binding or weaker network isolation.
  Any other key, an allow that undoes a deny, a write into the policy
  directories, or a `*` host refuses the launch. It fails closed, like srt.
- **How to see the result.** `srtspec explain <label>` prints the merged
  policy with the layer each entry came from, using srt-run's rules. A shared
  fixture set holds the accept and refuse cases, and both test suites run it.
- **Who must declare one.** `catalog validate` requires `spec.access` on a
  Component whose recipe launches a process, meaning it runs `t-man add` or
  `srt-run` outside a comment. An unsandboxed process says `sandbox: none`
  and why.

## Consequences

- The five settings files shipped here are renders now. Their content is
  unchanged; key order and layout changed once, to the renderer's canonical
  form.
- A reviewer reads YAML. The JSON diff in a PR is mechanical and CI keeps it
  honest.
- The expansion rules exist twice, as jq in srt-run and as Go in srtspec.
  srt-run has to stay a dependency-free shell script on every launch path.
  The shared fixtures are what keep the two in step; a rule change touches
  both and adds a case.
- The schema can express the consuming repo's MCP and install settings, so
  they can move to `access.yaml` and render with the same tool.
- `generate` relies on the layout convention: a component in a directory
  named `x` renders into `recipes/x/`. A recipe directory with another name
  needs renaming before its component can declare srt access.
- The catalog's detection reads recipe files by convention. An MCP server
  registered only in a consuming repo's server list, with no wrapper beside
  its recipe, isn't detected and isn't required to declare.

## Amendment (2026-10-26)

The expansion rules no longer exist twice. `~/code/bin/srt-run` is a shim
over `srtspec run`: the launcher merges the expansion layer and
`SRT_RUN_ALLOW_DOMAINS` through the same Go package explain reads, and the
jq copy went with the shell launcher and its test. The shared fixtures stay,
as the cases the launch and layers tests both run. The consequence above
that srt-run "has to stay a dependency-free shell script" is withdrawn: the
launch path depends on the srtspec binary, which its recipe builds in wave
0, and every service registration names `packages.srtspec` in `depends_on`
(ADR-0006, 2026-10-26 amendment). `srtspec verify` is the CI gate that keeps
the renders honest.

## Amendment (2026-10-29)

`catalog validate` left with the catalog service, so `srtspec
verify` now decides who must declare a manifest. It looks for a
t-man registration only: `t-man add`, with root flags such as `--daemon`
allowed before `add`. It reads every place in the recipe directory that
holds shell. That covers the values recipe.toml hands ralph as shell,
including the alias and function bodies it installs, and the files its
builds name as `script`. It also covers every `*.sh` and `*.bash` file at
any depth, even one the recipe never runs. A description, a comment or a
test script (`*-test.sh`, `*_test.sh`) never counts. `srt-run` is no longer
a marker. This repo renders srt settings only from its own manifests, so an
`srt-run` exec whose settings it renders already has one. An MCP wrapper
whose manifest the consuming repo owns, as humanizer's and present's do, is
outside what this repo can verify.

## Amendment (2026-12-12)

A service whose job is to run commands its owner declares may carry a
per-machine opt-out. The manifest still says `sandbox: srt`, and that is
what a machine gets by default. An owner turns the sandbox off on one
machine with a marker file in the service's config directory, which the
registration hook reads at `ralph up`: it then registers the service without
`srt-run`. The sandboxed service has no write access to that directory, so
neither it nor a command it starts can create the marker.

flows is the first and only such service (`recipes/flows`, marker
`~/.config/flows/unsandboxed`). Its steps inherit the sandbox, and some
work an owner wants from a step needs more than the manifest grants.
`sandbox: none` in the manifest would have made every machine unsandboxed.
The `t-man add` line and its ledger option stay the same in both modes, so
`srtspec verify` and the srtspec recipe test hold. A service that only
serves its own data gets no such switch.

## Amendment (2026-12-12): the flows marker is withdrawn

The amendment above, which let flows carry a per-machine marker file, is
withdrawn. flows serve now runs outside srt and starts each step in a
sandbox built from that workflow's grant (ADR-0063), so its manifest says
`sandbox: none` with that reason, and a workflow that needs all its user's
access says `sandbox = "off"` in its own file. The marker
`~/.config/flows/unsandboxed` does nothing now, and `flows doctor` fails
while it is there. No service carries a per-machine opt-out.

flows' step settings are a render too, from the same `access.Render`, but
serve makes them at start from the config, so no file ships here and
`srtspec verify` does not check them.

## Amendment (2027-01-01): srtspec can observe a process instead of confining it

srt only blocks, so a policy was found one denial at a time: run the
process, read the denial, widen, run again. One early denial also hides
every need that comes after it. `srtspec observe` takes the same settings
file and command as `srtspec run` and merges the same layers. The process
runs unblocked, and each access the merged policy would deny is written to
a log. `srtspec audit <label>` groups that log.

- **How.** srt's own library builds the seatbelt profile from the merged
  settings, so observe and run can't disagree on the policy. A helper then
  turns the profile's first rule from deny-all into allow-all with a
  report, and each deny rule into an allow with a report. Rules that
  already allow stay silent, so the kernel reports only would-be denials.
  Hosts come from srt's proxy, which asks before it refuses a host that is
  not on the allow list: the helper allows the host and writes it down.
- **What it gives up.** An observed process is not confined. The launcher
  says so on stderr at each start, and nothing turns observe on but the
  command itself: no environment variable, no marker file and no settings
  key. A registration switches by naming `observe` where it named `run`,
  and the diff shows it.
- **What changes in srtspec.** Its non-goals said it doesn't supervise and
  doesn't watch for denials. Both still hold for `run`. observe is the one
  command that ends in a parent that stays, and that parent reads a live
  system log stream, because the kernel never stores these reports.
- **What it depends on.** The rewrite reads the text of the profile srt
  writes. The helper refuses to start when it finds no deny-all rule, and a
  test pins the shape against a profile captured from the pinned srt
  version. A report-only switch in srt itself would replace the rewrite.

sandbox-watch still records real denials from confined processes. observe
answers a different question: what a policy would deny, before it does.
