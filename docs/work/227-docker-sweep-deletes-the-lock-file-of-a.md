# Work plan: Docker sweep deletes the lock file of a crashed worker with another name, stranding its containers (follow-up from #220 R10)

**Issue:** [#227](https://github.com/mayusuk/agent-loop/issues/227) (bug)
**Branch:** `issue/227-docker-sweep-deletes-the-lock-file-of-a`
**Base:** `origin/main @ be8f9ad` (checked before branching)
**Status:** Done

## Summary

The Docker runner's instance lock files are deleted only when no container or network still carries the instance label. A starting worker creates and locks its file under a temporary name, then renames it, so a sweep never probes a half-made lock file. Fixes #227, #228 and #229 together (they share `docker_sweep.go` and `docker_instance.go`, from #220).

## Context

#207 D5: a sweep lists only its own worker name's resources, so it deleted unheld lock files of other-named workers (#227). `ensureInstance` created the file, then locked it, leaving a gap a sweep could win (#228). `Close` always deleted its file (#229).

## Approach

- `instanceHasResources` lists containers and networks by the instance label alone. `sweepLockFiles` and `Close` delete a file only if both listings succeed and are empty.
- `ensureInstance` creates `<id>.starting`, locks it, renames it to `<id>.lock`. The sweep globs only `*.lock`.
- Tests: the fake docker honours instance and worker filters (optional 4th column of `ps-out` is the worker name).

## Steps

- [x] Instance-label check in the sweep and in Close (#227, #229), with tests
- [x] Create-lock-rename start (#228), with tests

## Acceptance criteria

- A sweep keeps an unheld lock file while any container of its instance exists under any worker name (#227).
- A starting worker is not failed by a concurrent sweep (#228).
- Close deletes its lock file only once no container carries its instance label (#229).

## Decisions

- **D1** [gap] NFR-7 AC1, amends #207 D5 (#227): the sweep deletes an unheld lock file only after listing containers and networks by `dev.agent-loop.instance=<id>` alone (any worker label) and finding none. If a listing fails the file is kept and the sweep reports the error. Why: a crashed worker with another name leaves containers this sweep can't see by worker label; the file is what lets that worker's restarted sweep remove them.
- **D2** [gap] NFR-7 AC1, amends #207 D5/D7 (#228): a starting worker creates its lock file as `<id>.starting`, takes the flock, then renames it to `<id>.lock`. Sweeps only look at `*.lock`, so they never probe an unlocked file; the rename keeps the lock. Chosen over a grace period (timing-dependent) and a retry (still fails if the probe is long). A `.starting` file left by a crash between create and rename is not cleaned up (harmless, empty).
- **D3** [gap] NFR-7 AC1, amends #207 D5 (#229): `Close` releases the lock, and deletes its lock file only when listing by its instance label finds no container or network (30 s limit). If any remain, or the check fails, the file stays and a later sweep by a worker of the same name removes the leftovers, then the file.

## Verification

`wf.py verify`, cross builds, and the live test `TestNFR7AC1_Live`.

## Risks and open questions

None.

## Outcome

Done as planned. No follow-up issues.

Review round 1: R2 and R3 led to new tests (a test hook `afterCreate` runs a sweep between create and lock; a sweep leaves an unlocked `.starting` file alone; a network as the only leftover for Sweep and Close). Each fails with its fix reverted. R1 (macOS runner unavailable): CI re-run after the push.
