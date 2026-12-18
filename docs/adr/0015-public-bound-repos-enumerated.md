# ADR-0015: the internal-name guards enumerate public-bound repos

**Date:** 2026-09-08
**Status:** Accepted, amended 2026-12-18

**Scope:** `tools/belt`, the write-internal-names and publish-internal-names
guards.

## Context

Both internal-name guards decided "public" by host: a github.com remote
meant the repo was public-bound and internal names were denied there;
every other host was exempt. That rule was derived, never enumerated, and
it held while internal code lived on internal hosts.

It stops holding when the internal world is itself on github.com. A work
org hosted there is where every internal name lives by definition. The
host rule denies them in their own repos: a push whose commit message
names a sibling service, a PR body, a file edit. The cure under the host
rule is an `allow_repos` org wildcard on every guard in every rendering.
That turns the exemption list into the real policy while the rule keeps
saying the opposite. Private personal repos on github.com have the same
problem in smaller print.

The actual policy is short: internal names may appear anywhere except in
the few repos whose content is public or headed there.

## Decision

A top-level `public_repos` list, purpose-named for the fact it states
(docs/adr/0013), enumerates the public-bound repos: exact
`host/owner/repo` or a trailing `/*` org wildcard. Exactly the two guards
whose subject is that fact read it. A repo on the list is guarded unless
the guard's own `allow_repos` carves it out; a repo not on it allows
internal names. Both guards, and both of the publish guard's events, read
the same list, so a repo is either public-bound everywhere or nowhere.

The host rule survives only as the fallback for a rendering that has no
`public_repos` key at all: there, every github.com repo stays
public-bound. The fallback exists for rollout skew, since the config and
the binary ship from different repos; a new binary meeting an old
rendering tightens rather than disarms. An empty present list guards
nothing and `belt doctor` says so.

Public-bound is enumerated, not derived, for the reason ADR-0013 gives:
the failure mode of a wrongly derived entry is silence. GitHub visibility
is not a usable signal either, since a private repo can be headed public
(this one was).

## Consequences

- The renderings list the public-bound repos and drop the exemptions the
  host rule forced on them. A new public repo must be added to the list;
  until it is, internal names are not blocked there. That is the trade the
  policy asks for: friction in the many private repos was constant, a
  missing public entry is a one-time omission with a visible fix.
- An org wildcard on `public_repos` plus per-guard `allow_repos` for its
  private members recovers the fail-closed stance for one org when wanted.
- The `external-text` hook matcher stops being the public/private line:
  with a list, any MCP server may be routed to it and the target decides.
  Without a list, only the github.com server belongs there.
- Adopting the list flipped every unnamed target from guarded to
  unguarded. A gist, `gh repo create` without an owner, `gh api` without a
  repo in its path, and an MCP call without owner/repo were public-bound
  under the host rule and matched nothing once a list existed. Targets that
  are public by nature are now guarded under both modes: gists, the `gists`
  API endpoints, repository creation without `--private` or `--internal`,
  and their MCP twins (`create_gist`, `update_gist`, and
  `create_repository` unless private). Every other unnamed `gh api` call
  stays allowed with a list, because the whole command text is scanned and
  guarding `gh api orgs/<org>/...` would re-deny the work-org calls the
  list exists to allow.

## Amendment (2026-12-18)

**A gh call is read as gh runs it.** gh's own `new` alias of `create` for
`pr`, `issue`, `release`, `repo` and `gist` reads as create, so `gh gist
new` and `gh repo new` meet the floor above too. A `-R` or `--repo` before
the group names the repo, not the group, so `gh -R <owner>/<repo> pr
create` is read as a pr create in that repo. `gh release upload` publishes
like `gh release create`, and the asset files of both are read as files:
the tag is the first operand, an option's value (`--title t`, `-R
<owner>/<repo>`) is no asset, and a `#label` suffix is dropped. The flag
values and the assets come from one reading of the words, as gh's flag
library reads them, so `-dF notes.md`, `-Fnotes.md` and `-F=notes.md` name
a notes file the guard reads, never a word it reads as neither.

**The files a call names are read within a bound, and past it the call
denies.** A release asset can be a large binary, and a FIFO or a device
never ends a read, so the guard opens a regular file only and reads 256 KiB
of text at most from all the files of one call together. A FIFO, a socket
or a device the call names denies without being opened, since whatever
writes into it publishes text the guard never saw. So does a path to one
of the shell's descriptors (`/dev/stdin`, `/dev/fd/N`, a process
substitution) and any other path under `/dev` or `/proc`, by its name and
before the guard looks at it: the guard runs in a process of its own and
would find its own descriptor there. A missing file and a
folder pass, since gh and git fail to read them, and so does `/dev/null`,
known by its identity and not its name, which publishes nothing. The hook's
timeout is the harder limit: each blocked name is matched over all the
text, so an unbounded read would let one large asset run the hook past its
timeout. A file named twice is read once. A file past what is left denies,
and the reason asks to split the command or have the user run it: a name
the guard did not read would reach the remote, and a missed name costs
more than a call run by hand. A regular file the guard fails to open or
read denies for the same reason.

**Only a known binary format passes unread.** A release asset is published
byte for byte, so a NUL near the start says nothing about what the rest
holds: a NUL followed by text, UTF-16 text and an uncompressed tar of docs
all carry readable names. A file is passed unread, without spending the
bound, only when it is a binary format a release ships and its header
parses with the standard library. The guard reads no further than the
parser needs, 16 MiB at most: gzip and bzip2 by their reader and one read,
zip, ELF, Mach-O and PE by their parser, and PNG, JPEG and GIF by their
header. xz and zstd have no standard library reader, so the guard checks
their magic and stream header itself. A real release binary or compressed
archive of any size passes in well under a millisecond. Every other file
is scanned as its bytes, within the bound. A UTF-16 file with a byte order
mark is decoded and scanned as well, and so are the keys and strings of a
JSON document with their escapes decoded, since gh decodes the input file
it recovers a failed create from and the API decodes a request body, where
a gist's file names are keys.

An archive passes however it stores its files. So a zip that stores a text
file passes unread like any archive, and so does a zstd or xz stream of a
short text, which both tools store as it is. Any file whose header parses
passes whole, whatever follows the header, text included.
