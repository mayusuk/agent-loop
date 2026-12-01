# Work plan: Remove containers and networks left by a crashed worker (follow-up from #203 D11)

**Issue:** [#207](https://github.com/mayusuk/agent-loop/issues/207) (feature)
**Branch:** `issue/207-remove-containers-and-networks-left-by`
**Base:** `origin/main @ 6761e84` (checked before branching)
**Status:** Done

## Summary

The Docker runner labels every container with its worker's name. A worker with docker removes the containers (and networks) left by a process that is gone (D5), at start and every 5 minutes, so a crash no longer strands them.

## Context

TECHNICAL-SPEC §7.2, NFR-7 AC1; #164 D11. The runner already labels containers `dev.agent-loop.run=<run_id>`. The handler runs with `--network none` and a proxy container on the default bridge, so the runner creates no networks of its own.

## Approach

Add `WorkerLabel` and `Docker.Worker`; `Docker` tracks its active run IDs; `Docker.Sweep` lists `docker ps -a` and `docker network ls` filtered by the worker label and removes those whose run label is not active; `SweepEvery` runs it at once and on a ticker. `runWorker` starts it when the worker has the docker capability. Files: internal/runners/docker.go, docker_sweep.go, cmd/agent-loop/{wire,worker}.go.

## Steps

- [x] Label containers with the worker name
- [x] Sweep, with active-run tracking
- [x] Wire into the worker; tests with the fake docker; a live test; docs

## Acceptance criteria

- Containers and networks are labelled with the run and the worker name.
- At start and periodically a worker removes labelled resources of its own name whose runs are not active.
- Tests with the fake docker; a live check under AGENT_LOOP_LIVE=1.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.2: label `dev.agent-loop.worker=<worker name>` (the `--name`, default the OS host name) on both containers of a run, beside `dev.agent-loop.run`. The issue's `agent-loop.run` example is not used: #164 D7 already fixed `dev.agent-loop.run`. Why: the sweep must touch only its own worker's resources. Two workers may share a name (#162 D7 refuses a shared name only when the capabilities differ), so the name alone doesn't say whose a container is: see D5.
- **D2** [gap] TECHNICAL-SPEC §7.2, NFR-7 AC1: the sweep runs when the worker starts and every 5 minutes (`SweepInterval`), only on a worker that advertises docker. A failure is logged to stderr and does not stop the worker. Why: the issue says "when a worker starts, and periodically" with no period.
- **D3** [ambiguity] NFR-7 AC1: "runs no longer active" means a run ID the worker's own Docker runner is not running now (tracked in memory, from the start of `Run` to its return). It does not ask Temporal. Why: a process knows its own runs; after a restart nothing of its own is active. Another process's containers are decided by D5, not by this memory.
- **D4** [gap] TECHNICAL-SPEC §7.2: the runner creates no per-run network (the handler has `--network none`, the proxy uses the default bridge), so there is nothing of that kind to remove today. The sweep still removes labelled networks, for a runner that adds one. Why: the issue names networks.
- **D5** [gap] NFR-7 AC1, #162 D7 (Owner: ruled in review R1): ownership of a container is per worker process, not per name. At start a docker worker process makes a random instance ID and labels every container it creates with `dev.agent-loop.instance=<id>` (the worker label stays). It holds an exclusive `flock` on `<state dir>/<id>.lock` for its lifetime (`$XDG_STATE_HOME` or `~/.local/state`, then `agent-loop/instances`; `flock` needs no cgo and builds on darwin and linux). The sweep, among the containers with its worker name, removes one only if its instance's lock file exists and can be locked (that process is gone), or the instance is this process's own and the run isn't active here. A container with no instance label, a missing lock file (another user's state directory) or a lock held by a live process is left alone. After removing a dead instance's containers the sweep deletes its lock file. It also deletes any other lock file it can lock whose instance has no listed resources, and `Close` deletes the process's own (review R5, R9: after locking, the path must still name the locked file, via `os.SameFile`). #162 D7 is unchanged and same-named workers are not refused. Why: with a shared name one worker's sweep removed the other's live containers (review R1).
- **D6** [gap] NFR-7 AC1: the sweep is fail safe. A listing line that isn't exactly `id<TAB>run<TAB>instance` with all three set is skipped, never removed. Why: removing on a half-read line could remove a live container (review R3).
- **D7** [gap] NFR-7 AC1, #214 D3 (Owner: ruled in review R6): a docker worker takes its instance lock once at start (`Docker.Open`, called from `agent-loop worker` when it advertises docker). If it can't be taken (unwritable state directory, no `flock`), the worker fails to start with `instance lock: ...`: fail closed. A container is never made without the instance label: `Run` and `Sweep` return an error if `Open` didn't succeed. So a run never hits a lock failure mid-flight. Why: a run without the label would be kept by every sweep for ever.

## Verification

Live test `TestNFR7AC1_LiveSweepRemovesAStrandedContainer` (AGENT_LOOP_LIVE=1) needs a Docker daemon and the base image.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. No deviations. No follow-up issues.

Review round 1: R1 led to D5 (per-process instance ID and flock; tests with two live instances sharing a name, a dead instance and unlabelled containers). R2 fixed the wording of D1, D3 and GETTING-STARTED. R3 led to D6 and a malformed-line test. R4 added a test of SweepEvery's failure report. No pushbacks.

Review round 2: R6 led to D7 (lock taken at worker start, worker fails to start without it; Run and Sweep no longer take it). R5: Close and the sweep delete lock files. R7: D5-D7 added to #219. R8: tests for lock failure and for a failed removal keeping the lock file. R9: SameFile check. No pushbacks.
