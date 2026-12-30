# ADR-0060: durable workflows replay from the top, in our own kit package

**Date:** 2026-12-11
**Status:** Accepted, amended 2026-12-30

**Scope:** `moon-kit/workflow`. Follows ADR-0037 for its store.

**Amended 2026-12-30:** the package moved from `kit/workflow` to
[mad01/moon-kit](https://github.com/mad01/moon-kit). The record stays here:
flows is built on the replay rule, and moon-kit points back at this file.

## Context

Some work runs longer than one call: a step that calls out, a wait for a
person, a retry minutes later. A restart must not lose that progress or
run a finished step twice.

The options were to import a workflow engine as a dependency, or to keep
a helper of our own as a shared package. The shape of the helper comes from the
workflow package of the Laravel Go framework (`go.laravel.com`, MIT): a
workflow is a plain function, and the engine saves each step's result by
name.
No code was copied from it, and ours leaves most of its features out.

The callers pick their run ids, such as one run per pull request, so
whoever has a value for a run also knows which run it is for.

## Decision

- `moon-kit/workflow` is our own package, standard library only. No workflow
  engine is imported. It covers named steps with retries, sleeps, waits
  for a value from outside, and parent and child runs.
- A workflow is a plain Go function. Each advance runs it again from the
  top. A step that finished in an earlier advance returns its saved
  result by name, so its work runs once.
- `Sleep`, `WaitFor`, `Await` and a step waiting for its next try end
  the advance with the sentinel error `ErrSuspended`. No goroutine waits,
  and no panic carries control flow. `Tick` advances the run when it is
  due. A panic in a workflow fails its run, since a run left running
  would panic again on every restart.
- A run is one JSON file, saved by temp file and rename. One `Engine` in
  one process writes a store directory, with no file locks or leases
  (ADR-0037). Inside that process a lock per run covers each save of the
  run, never its function. So `Tick` advances due runs in parallel, up to
  a set number of workers.
- `Tick` keeps its pool full. `Config.Workers` caps the advances one
  `Tick` call has under way, and a slow step holds one worker, not the
  call. A run that becomes due starts as soon as a worker is free, however
  it became due: by a call, by the end of another run's advance, or by
  time. A `Start`, a `Resume` that ends a wait, a `Cancel` and an
  `Advance` that may have made a run due wake a running `Tick` through a
  signal inside the `Engine`.
- For time, `Tick` knows the next wake time from its last scan and from
  each advance that left a run waiting. While a worker is free it sets an
  alarm for that time with `Config.Alarm`, the alarm of the clock `Now`
  reads. So a sleep, a retry, a wait's time limit or a gate hold starts on
  time, even while every advance under way is slow. With neither `Now`
  nor `Alarm` set, the alarm is a real timer. A caller that sets `Now`
  and no `Alarm` gets no alarm, since a real timer would not ring by an
  injected clock. Such a run then starts when the next advance ends or a
  call wakes the `Tick`.
- `Tick` works through the runs one scan of the store found due before it
  scans again. It scans sooner only while a worker is free and a run may
  have become due. That is a wake signal, a wake time that has come, or
  an advance that ended a child, left a run due, or failed or cancelled a
  run with children. An alarm that rings costs at most one scan, since
  the next wake time keeps only times after the scan. An alarm that rings
  before `Now` gets there is not set again for that time, so a clock that
  disagrees cannot make `Tick` spin. With no advance under way, `Tick`
  scans to see whether any run is left due. It scans once more when a
  wake signal came during that scan. A `Tick` over flat runs then lists
  the store twice and reads each unfinished run twice, as it did when it
  worked in rounds. A scan after every advance would read every
  unfinished run once per advance.
- Run ids are lower case: letters, digits and the marks `.`, `-` and `_`.
  One id then names one file, also on a file system that ignores case. Every
  call that takes an id refuses any other id before it reads the store.
- A store that fails to read or save never fails a run. The advance
  ends, the run stays running for the next `Tick`, and the error goes to
  the caller.
- Workflows chain as parent and child runs. A run starts a child under an
  id it picks, so a repeated start finds the child and starts nothing.
  The child's record names its parent. A parent waiting on a child is
  due once the store shows the child ended, so there is no wake to lose
  in a crash. A failed child hands its parent an error to handle.
- A run that fails or is cancelled cancels its unfinished children. A
  child whose parent failed or was cancelled cancels itself on its next
  advance. A waiting one is due for that advance, so a cascade a crash
  cut short still ends. A run's record notes that it has started a
  child, and a run without one skips the cascade, so a failed flat run
  reads no other run. `Run.Start` saves that note before it creates the
  first child, so no child exists without it, after a crash or a
  `Cancel` too. A crash between the two leaves a note with no child,
  which costs a scan of the store when the run fails, is cancelled or is
  removed.
- `Resume` sends a value to one run, by its id and a wait name, under
  that run's lock and in that run's file. When the run waits on the name,
  the wait ends and the run is due. Otherwise the value waits in the
  run's own record until `WaitFor` takes it, with one write to that
  file. A second value for a name replaces the first, and a finished run
  refuses a value. No other run is read, so there is no index of waits
  and no store of values beside the runs.
- A finished run never changes, so `Tick` and the cancel cascade read it
  once per `Engine` and then skip it. A read made without the run's lock
  can be older than a `Remove` and a new `Start` of its id, so it notes the
  run as finished only when no note was dropped since the read began. A
  `Start` or `Remove` that lands during the read costs one more read later.
- A run leaves the store only through an explicit `Remove` of a finished
  run. The engine never prunes on its own; the caller decides when, such
  as a service that removes runs past an age. The `Engine` keeps a note of
  each finished run and a lock per run, so a file deleted behind it leaves
  those maps wrong. `Remove` deletes the file and drops both under the
  run's lock, so the id is free for a new run. Any call that finds no run
  under an id drops its lock the same way, and a `Remove` that finds none
  deletes again, which syncs a delete whose sync failed. `Remove` refuses
  a run whose parent has not finished, since the parent may still await
  it. It also refuses a parent while a child's record is in the store. A
  new run under the freed id would take the old child for its own, and a
  child that has not finished would lose the orphan rule that cancels it.
- An optional gate, `Config.Gate`, is asked before each try of a step,
  with the run, the workflow, the step and the try's number. It can hold
  the run until a time it names: the run waits, due at that time, and
  `Info.Held` shows the gate's reason until the run moves on. The gate
  sits in `Step` because only `Step` knows that a try is about to run and
  that this is not a replay: a finished step and a step waiting for its
  retry time never reach it, and a hold uses up no try. Code in the
  workflow function cannot do this, since it runs on every replay. The
  engine keeps no limits of its own: what a try costs, and how many may
  run, lives in the caller's gate.
- A step can run inside another step's function. A suspension or store
  fault inside it, such as a nested step that the gate holds or that
  waits, uses up no try of the outer step: the outer step returns it as it
  is and keeps its entry, and the next advance calls the outer function
  again. The gate is asked about the outer step again then, since its
  function is about to run, with the same try number. A limiter that
  counts only paid work puts the paid call in a leaf step.
- A gate hold until a time that has come makes the run due at once, and
  `Tick` asks the gate again once in that call. Only a second such hold
  makes the run wait for the next call, with `Tick` returning a time at
  most a second away; a hold until a later time cannot spin, since the
  run waits for its alarm, so it counts toward nothing, however often it
  comes in one call. So a gate whose clock runs behind cannot make `Tick`
  spin, and no try runs before the gate lets it. A gate that panics holds
  the run for a minute with the panic as its reason, since a bug in the
  limiter must not fail the runs it limits.

## Consequences

- Steps must be safe to repeat: a process that dies mid-step runs that
  step again on the next `Tick`.
- Code between steps runs on every advance. It must have no side
  effects, and step names and order must not change between advances.
- Step results, the input, outputs and resumed values must survive a
  JSON round trip.
- Steps of different runs can run at the same time, so state they share
  needs its own guard.
- Steps, sleeps and waits share one set of names per run, and each is
  used once. A loop that waits for an approval each round needs a new
  wait name each round. A value sent for a name the run has passed, or
  never reaches, stays in its record unused.
- A finished run's file stays until a caller removes it. `Tick` and the
  cancel cascade read it about once per `Engine`; `List`, and each call
  that names it, such as `Find` or `Await`, read it again. A caller removes
  a tree of runs from its children up.
- Each replay of a parent reads every child it starts or awaits, so a
  parent with many children is costly. Use flat runs or several parents
  for many children.
- A slow step holds one worker, not the `Tick` call. The worker cap and
  the scans still cover all the runs of one `Engine`. Workloads that share
  an `Engine` share its workers, and each scan reads the unfinished runs
  of all of them. A service with several workloads should use one
  `Engine` per workload.
- Left out: parallel steps inside one run, queues, leases, pruning inside
  the engine, and a value sent to whichever run waits on a name. A
  need for one of these, or for a second writer process, is the reason
  to come back to this.
