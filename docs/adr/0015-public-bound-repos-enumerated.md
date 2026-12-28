# ADR-0015: the internal-name guards enumerate public-bound repos

**Date:** 2026-09-08
**Status:** Retired

`tools/belt` left this repository for its own, and this decision moved
with it: it is now `belt ADR-0004` in the
[mad01/belt records](https://github.com/mad01/belt/tree/main/docs/adr).
Nothing here implements it any more.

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

## Amendment (2026-12-19)

**A file is read as the call will find it when it runs.** The guard reads
the files before the line runs, so a file another command of the same line
writes first, or while the call runs, is not the file on disk. The guard
reads a whole command line before it reads any file. When the only writers
of a file are redirections and `tee` whose text the walk read whole, that
text is scanned in place of the file. Any other command that may write it
(`cp`, `ln`, `git checkout`, a shell running a script, a function) makes
the call deny, naming that command: the way out is to run it in a Bash
call of its own first. A command after the call counts when it may run at
the same time, across a pipe or `&` or in a loop. Commands that write no
file count only by their redirections, so `mkdir`, `cat` and `grep` in the
same line cost nothing. Links are followed before the descriptor check, so
a link to `/dev/fd/9` denies like the path itself.

**A word is read as the call receives it, and a word the guard cannot
read denies.** Quotes are taken off, `$PWD` and `$HOME` are expanded, and a
pattern is read as every file it matches: in the file arguments of `gist
create` and the assets of `release create` and `release upload`, which gh
expands itself, and wherever the shell expands an unquoted one. Listing
stops at 4096 folder entries for one check, and past it the call denies.
A word with an expansion only the shell can make, and a relative path
after a `cd` the guard cannot follow, deny with a reason asking for a
literal or absolute path. `$TMPDIR` is expanded too, from belt's own
environment, when the line names it only as a plain reference: the shell
that runs the line inherits the same value. A `$(mktemp)` file name stays a
deny; the way out is `mktemp` in a Bash call of its own.

**A write is matched to every name the file may have.** A `tee` operand
is read by tee's own options, so `tee -- -x.md` writes `-x.md`, and a
word that is no tee option counts as a file as well. A write is keyed by
the path with links followed and, for a file that exists, by device and
inode, so a write through a hard link counts. A file the call reads whose
path differs from a written one only in case or Unicode form denies, on
every system: macOS opens one file for `NEW.md` and `new.md`, and a false
match only costs a deny.

**git and gh calls that write no file cost nothing.** `git add`, `status`,
`diff`, `log`, `show`, `rev-parse`, a `commit` and an `add` that open no
editor or prompt, and a `push` to a network remote, and every gh command
but those that write on the machine, count only by their redirections, as
`cat` does. One stays a writer when given an option that writes a file or
starts an editor, a prompt or a browser (`--output`, `git add -p`, `git
commit -e`, gh's `--clone` or `--web`), read as git's and gh's own
option parsers read them, bundles included; a global option or `-c`
setting; or a variable git or gh reads set in the line. The hooks a repo
installs and the programs its git config names are trusted as they stand
before the line: they are the repo's own, and checking them would make
every `git commit` a writer in a repo with a pre-commit hook, and every
`git add` one on a machine with Git LFS installed. One case stays open: a
gh call that pushes on its own may run the repo's pre-push hook, which
the guard does not count.

**Text a call publishes is read with its substitutions rendered.** A
substitution in a published word, herestring or expanding heredoc, a new
branch name or a pushed refspec is read when its command is a plain `cat`
of one file or of a heredoc, a `printf` or `echo` of literal words, or a
read of the current branch (`git branch --show-current`). The guard runs
that read itself before the line runs, so it reads it only where no
command of the line before the call may move the branch or the shell's
folder, and none beside it may either; elsewhere it denies.
Its output is read as the shell gives it, NUL bytes and last newlines
dropped, joined to the text around it and to the other files of the same
word or body, since names match as whole words. A substitution outside
quotes is split by the shell into words and read as a pattern, so one
whose output holds white space or a glob character denies, with the way
out: quote it. Any other substitution, and a variable the line itself
sets, denies with the way out: write the text out, or put it in a file
and name the file; in a ref name, write the name out or push `HEAD`. That
denies everyday forms such as `--title "$(git log -1 --format=%s)"` and
`git tag "$T"`; the guard accepts that cost, since it cannot know what
such a command prints. A `gh api` GET publishes nothing and is not read
this way. A `printf` piped into a call that reads standard input is read
as what it prints, where belt prints it as bash and zsh do. A `$'...'`
string is read decoded in the command text, branch names and pushed ref
names.

**Standard input is a file the call names.** For a `-` file, `gist create`
with no file and `workflow run --json`, a heredoc or herestring is scanned
as command text, a redirected file and the files a plain `cat` pipes in
are read, and every other source denies: the guard cannot read the output
of another command. Text read from standard input is scanned with its NUL
bytes and again without them. A call run by `xargs`, `parallel`, or `find` or `fd`
with an exec option denies, since its words come from where the guard
cannot see.

**More gh commands publish.** `pr revert`, `issue artifact create` and
`edit`, `discussion create`, `edit` and `comment`, `agent-task create`
and `workflow run` read as publishing calls, with their files read like
the others. Commands that upload key material, secrets or variables, or
send no local text, stay out.

**An identity is published text like a message:** the author and committer
of each commit a push sends, the tagger of each annotated tag it sends,
and the identity a `git commit` will record are matched against the same
names, and an identity the guard cannot read denies.
