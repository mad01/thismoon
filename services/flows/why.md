# why flows

## The problem

Tools on this machine record what happened in the events service: a build
finished, a scan found something, someone approved a change. Acting on such
an event takes more than one command. Something has to follow the log,
remember what it handled, retry a command that failed, wait for a person,
and pick up where it was after a restart. Without a service for that, each
tool that acts on an event writes it again.

flows does that once. A workflow says which events start it and which
commands to run, in order. flows keeps each run's progress on disk, so a
step that finished never runs again and one that a stop cut short runs
again, and it shows every run in one place.

## Why its own service

events is a log on purpose: it pushes nothing, tracks no reader and takes
no acknowledgement (`docs/adr/0061`). So whatever acts on an event lives
outside it, keeps its own cursor, and runs work that can take minutes or
days. That needs a long-running process that owns the run state, and the
repo's rule is one writer per store (`docs/adr/0037`). A CLI the user calls
by hand could not hold a wait open for two days or retry a step an hour
later.

The engine underneath, `moon-kit/workflow` (`docs/adr/0060`), is a shared Go
package and knows nothing about events, config files or commands. flows is the
service around it: it turns config into workflows, events into runs, and
commands into steps.

## Why this shape

- Config, not code. A workflow is a file, and a step is a command with a
  JSON document on stdin and its result on stdout. A tool in any language
  can be a step, and a new workflow needs no rebuild of flows.
- One engine per workflow, each in its own directory with its own
  `workers`, so a slow workflow cannot hold up another.
- Events start runs through the feed, read with a cursor flows saves
  itself. A run's id comes from the event's key, so the same event read
  twice starts one run.
- Strict on purpose. A config with any error loads nothing. A command
  serve cannot find stops serve at start, not three tries into a run. A run
  whose steps changed under it fails before it runs a command, instead of
  lining up old results with new steps. The API answers only on loopback,
  and refuses what a web page could send.

`docs/adr/0062` records these choices and what they cost.

## Non-goals

flows is not a scheduler: nothing starts a run on a clock, only an event or
a call to the API. It runs no code of its own inside a step and has no
shell: a step is an argv. It does not authenticate callers, so it stays on
loopback. It does not move a run onto changed steps; you finish or cancel
runs before you change a workflow's steps. It keeps a finished run only
until `prune_after` has passed.
