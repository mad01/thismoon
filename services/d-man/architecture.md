# d-man architecture

## Overview

d-man is the front door of the `.this` platform: one long-running process,
`d-man serve`, registered with t-man as a root LaunchDaemon because it binds
`127.0.0.1:80` and `127.0.0.1:443` and writes `/etc/hosts`. It resolves
`<name>.this` hostnames by keeping a managed block in `/etc/hosts` and routes
each request to the right backend port by its `Host` header. Both listeners
are loopback-only; d-man never exposes anything beyond the machine and never
starts or supervises the backends it routes to (that is t-man's job). It has
no `.this` address of its own — every `.this` request passes through it.

## Structure

```
cmd/d-man/           entrypoint, delegates to internal/cli.Execute
internal/cli/        cobra command tree: serve, sync, list, config, profile,
                     ca, doctor, docs, version
internal/config/     pure routes.toml model: parse, validate, resolve cname chains
internal/profile/    pure Render of a profile's routes file plus the Switch writer
internal/hosts/      pure Validate/Render/Splice plus the fail-safe Sync writer
internal/proxy/      one httputil.ReverseProxy: Host routing, blocklist,
                     sites.json + its cross-origin allowlist (cors.go),
                     the settings.json branch
internal/settings/   the UI settings document: value table, Store, GET/PATCH handler
internal/atomicfile/ temp file + rename writer shared by profile, settings and tlsca,
                     working through a handle on the directory
internal/tlsca/      local CA: persist the root, mint leaf certs for configured hosts only
internal/blockpage/  embedded retro arcade served on blocked hosts (go:embed)
```

d-man is not a webkit consumer: it serves no webkit-chromed page of its own
and never links the kit. It answers `GET /__this/sites.json`, which webkit's
command-K site picker in the other services fetches to list navigable `.this`
sites, and `/__this/settings.json`, where the kit keeps the UI settings that
follow the user between `.this` hosts.

## Data flow

One routes file drives everything. On start (and on every change
detected by the fsnotify watch in `internal/cli/serve.go`), `internal/config`
parses and validates `routes.toml`; a bad edit is logged and ignored while the
previous good routes stay live. From the validated routes, `internal/hosts`
renders the managed block and splices it between its two markers in
`/etc/hosts`: validate the result, back up to `/etc/hosts.d-man.bak`, write
via temp file plus atomic rename. The same routes build the proxy's route map.

A request on `:80` enters `internal/proxy.ServeHTTP`: `normalizeHost` strips
case, trailing dot, and port. A blocklisted host is answered directly with the
embedded block page from `internal/blockpage` (one game per visit, plus
optional plugin games read per request from `games_dir`). A host with no
route gets a 502. Only after the block check and the route lookup does d-man
answer its own paths on a configured host. `/__this/sites.json` is
live-filtered by probing each port-backed backend (30 s cache, shared probe
round) and reflects only a loopback or `.this` `Origin` back as
`Access-Control-Allow-Origin`. `/__this/settings.json` goes to the settings
handler instead of the backend: GET returns the document, PATCH merges into
it once its `Origin` matches the request's own scheme and host.
Everything else goes through the `ReverseProxy` `Rewrite` to the backend
resolved from the `Host` header (502 on miss), with `ModifyResponse`
rewriting backend self-redirects back to the `.this` hostname. The `:443`
listener shares the same handler and mints a trusted leaf certificate from
`internal/tlsca`, so blocked hosts that force HTTPS still reach the block
page. Each routes load hands the CA the route hosts and block-list hosts; a
server name outside that set gets no certificate and the handshake ends with
an `unrecognized_name` alert.

`serve` also watches its own executable (`os.Executable()`) and exits cleanly
when it changes; launchd's KeepAlive relaunches the new build, so upgrades
need no sudo.

serve runs as root but writes into the user's config directory (the UI
settings and the CA). Those writes go through `internal/atomicfile`, which
works on a handle on the directory and the temp file's descriptor, so a name
the user swaps for a symlink never redirects a root write.

## Storage

- `/etc/hosts` — only the text between the `# >>> d-man managed >>>` and
  `# <<< d-man managed <<<` markers; every other line is preserved.
- `/etc/hosts.d-man.bak`: backup written before each change.
- `~/.config/d-man/ca/`: block-page CA (`ca.pem`, root-owned `ca-key.pem`),
  created by `d-man ca install` or the root process; override with `--ca-dir`.
- `~/.config/d-man/routes.toml`: read by every command. Only `d-man profile`
  writes it, assembled from `routes.base.toml` and `blocklist.<name>.toml` in
  the same directory, with the active name recorded in `profile` there. The
  config directory comes from `kit/confdir`, so `XDG_CONFIG_HOME` relocates
  all of these paths.
- `~/.config/d-man/ui-settings.json`: the UI settings document, beside the
  routes file (`--settings-file` moves it). Written by serve through a temp
  file and a rename, mode `0644`; read once at start.
- `/var/log/d-man/`: logs of the root LaunchDaemon registered by t-man.

## Interfaces

HTTP: `GET /__this/sites.json` (answered by d-man on configured hosts),
`GET`/`PATCH /__this/settings.json` (answered by d-man on configured hosts,
no CORS headers), everything else proxied by `Host` header, on both `:80` and
`:443`.

CLI: `d-man serve [--port] [--tls-port] [--settings-file]`, `sudo d-man sync`
(one-shot hosts write), `d-man list`, `d-man profile [name]`, `sudo d-man ca
install|uninstall|path`, `d-man version [-o json]`.

Config: `routes.toml` (path via `--config` or `DMAN_CONFIG`) with top-level
`suffix`, `blocklist`, and `games_dir`, plus `[[route]]` tables that are either
port-backed (`port`, optional `target`) or CNAME aliases (`cname`); chains are
followed and cycles rejected. `--hosts-file` points the writer at an alternate
file for dry runs.
