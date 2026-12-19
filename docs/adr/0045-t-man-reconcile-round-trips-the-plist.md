# ADR-0045: t-man reconcile hashes the definition read back from the plist, so every field must survive the trip

**Date:** 2026-07-05
**Status:** Retired

**Retired 2026-12-19:** t-man left this repository for its own,
[mad01/t-man](https://github.com/mad01/t-man), and nothing here implements
this decision any more. The record lives on there as t-man ADR-0001.

**Scope:** `tools/t-man`: plist writing and reading in
`internal/platform/launchd`, the Definition and its hash in
`internal/service`, the desired definition `add` builds in `internal/cli`,
and the compare in `internal/reconcile`. Recorded from the code on
2026-12-06; the decision is older.

## Context

Every `t-man add` runs read-compare-apply. The read step loads the
installed plist and rebuilds a `service.Definition` from it
(`plistToDefinition`). The compare step hashes that definition and the
desired one built from the flags, and asks for an update when the two
differ (`CompareStates`). The hash is the SHA256 of the definition
marshalled to JSON, so every field takes part.

`GeneratePlist` also writes a hash into `TManMetadata.Hash`. The compare
step does not read it: it hashes the rebuilt definition.

An update unloads the service and loads the new plist. A field that reads
back different from how it was written would make every `add` update the
service, though nothing changed.

The code came into this repo on 2026-07-05 (#8) with these rules in
place. Scheduled jobs (#173, 2026-10-01) added the calendar rules. Why
the compare hashes the rebuilt definition instead of reading the stored
hash was not recorded, and neither were the alternatives.

## Decision

- Every field of `service.Definition` is written into the plist and read
  back by `plistToDefinition`, so the rebuilt definition hashes the same
  as the one that was written.
- A field with no launchd key is stored under `TManMetadata`:
  `SandboxProfile`, `SandboxProfileSHA256` and `ExtraLogs`.
- `GeneratePlist` puts the `sandbox-exec` wrapper in front of the command
  in `ProgramArguments`. When `TManMetadata.SandboxProfile` is set,
  `plistToDefinition` strips that wrapper, so `Command` and `Args` read
  back as written.
- `SandboxProfileSHA256` is the digest of the profile file when the
  desired definition is built. `add` records it before the compare, and
  `GeneratePlist` records it when a caller skipped it. The read step takes
  it from the plist and never reads the profile file. If both sides read
  the file, they would always agree, and a profile edit would never show
  as a change.
- Calendar entries are normalized on both sides: when `add` builds the
  desired definition, and when `calendarFromPlist` reads a plist. The
  same schedule written two ways then hashes the same.

## Consequences

- A new `Definition` field needs a place in the plist and a line in
  `plistToDefinition`. Without them every `add` of a service that sets
  the field updates it. The round-trip tests in
  `internal/platform/launchd` (`plist_sandbox_test.go`,
  `plist_extralogs_test.go`, `plist_schedule_test.go`) compare the hash
  before and after the trip.
- A hand edit to a field the definition holds shows as a change on the
  next `add`, which writes the plist again. A hand edit that only spells
  the calendar another way reads back normalized, hashes the same, and
  stays on disk.
- `TManMetadata.Hash` is there for a reader of the plist. A wrong value
  in it changes nothing.
- What would make the decision worth revisiting was not recorded.

## Amendment (2026-12-08)

A new field must also leave the hash of a definition that does not set
it as it was. Every installed service was hashed without the field, so a
field that adds to the JSON when unset makes every `add` update every
service.

- A new field is tagged `omitempty`, so it adds nothing to the JSON when
  unset. Every field from `SandboxProfile` to `IntervalSeconds` is, and a
  nil and an empty slice or map then hash the same.
- `definition_hashpin_test.go` in `internal/service` pins the literal
  hash of an unscheduled definition. It fails when a new field changes
  that hash.
