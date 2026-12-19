# `events` recipe

Builds and installs the `events` CLI + MCP + web service and registers
`events serve` as a launchd user agent via t-man. Source lives in this repo:
`services/events/` (see `services/events/CLAUDE.md`).

This recipe is consumed remotely: a machine's ralph config declares a
`[[recipe_sources]]` stanza pointing at this repo (source name `thismoon`), and
ralph merges the recipe with the identity `thismoon/events`. The package
`working_dir` therefore names the source cache
(`~/.config/ralph/sources/thismoon/services/events`), not a dev checkout.

## What this recipe does

- `wave = 0`: builds `~/code/bin/events` like the other Go tools (before the
  the consuming repo's agent-sync recipe at wave 1 registers the MCP server).
- **`packages.events.service`** — restarts the agent only when the installed
  binary's content changed (ralph hashes `install_paths`). The `t-man status`
  guard skips the restart on first install (before registration).
- **`hooks.builds.events_service`**: `t-man add --name events --extra-log
  sandbox=… -- srt-run ~/.config/srt/events.json events serve --port 7430
  --workdir ~/.local/share/events --per-source-cap 2500`. Idempotent; `run =
  "always"` self-heals if the agent was removed. A changed argument makes
  `t-man add` rewrite the plist and restart serve, so the next `ralph up`
  applies it. Guarded on t-man being on PATH.
- **2,500 events per source**, five times serve's default of 500, so a
  busy producer such as belt keeps more history of its plain events. Events
  with a kind keep serve's defaults: a week, up to 20,000 per source.
- **`dotfiles.events_srt_settings`**: links `events.srt.json` to
  `~/.config/srt/events.json`. The file is rendered from `spec.access` in
  `services/events/service-info.yaml` by `make sandbox-settings`; edit the
  manifest, not the JSON. Sandbox note: serve runs under srt with
  loopback only, `$HOME` reads denied except `~/code/bin` and the store, and
  writes to the store and the temp dirs. `t-man logs events --source
  sandbox` shows the denial ledger; `docs/SANDBOXING.md` covers triage.
- **`pre_uninstall`** — removes the t-man agent before cleanup deletes the binary.

## What stays in dotfiles (private overlay)

Machine-specific wiring is deliberately not here:

- the `[[recipe_sources]]` stanza itself (each machine picks its pin)
- MCP registration: the consuming repo's agent-sync `servers.json` (entry `events`, command
  `events mcp` — unsandboxed first-party code, HTTP client only)
- the `events.this` route: `recipes/d-man/routes.toml` (`events` → 7430)
- `depends_on = ["packages.t_man"]` references the package key of the t-man
  recipe, which ships from its own repo (mad01/t-man): the merged config
  must load the `t-man` recipe source for validation to pass.

## Architecture

```
events mcp / CLI ─HTTP─►  events serve (t-man agent, port 7430)  ─owns─►  ~/.local/share/events/sources/<source>.jsonl
web page (events.this) ──┘
producers (sandbox-watch, reminder, deps) ─HTTP POST /api/events─┘  (best-effort, fire-and-forget)
```

`serve` is the single writer. The MCP/CLI/web/producers are all clients of its
HTTP API, so they never touch the JSONL files directly and never race.

**A log, not a notifier:** events pushes nothing, tracks no reader and takes
no acknowledgement; readers follow it with their own cursor (docs/adr/0061).
It does NOT fire macOS notifications. Producers keep firing their own
notifications and *also* emit an event here.

## Working with it

```bash
ralph up                                       # sync the source, build + install + register agent
t-man status events                            # check the serve agent
t-man restart events                           # after a manual rebuild
t-man logs events --stderr
events emit --source test --level warn --title "hi"   # smoke-test ingest
events list --source test
ralph disable thismoon/events && ralph up --enable-cleanup   # pre_uninstall removes the agent, then binary cleanup
```

The serve agent stores events under `~/.local/share/events/sources/*.jsonl`
(one capped JSONL ring per source) — removing the agent doesn't delete them.
On hosts without d-man the page is still reachable at `http://localhost:7430/`;
the `events.this` route only applies where d-man runs.

## See also

- Source + module notes: `services/events/CLAUDE.md`
