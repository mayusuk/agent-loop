# Work plan: Docker sweep: one docker call that never returns stops the worker's sweep until it restarts; failed kill and rm calls aren't logged

**Issue:** [#596](https://github.com/mayusuk/agent-loop/issues/596) (bug), with [#595](https://github.com/mayusuk/agent-loop/issues/595) and [#555](https://github.com/mayusuk/agent-loop/issues/555)
**Branch:** `issue/596-docker-sweep-one-docker-call-that-never`
**Base:** `origin/main @ 7398624` (checked before branching)
**Status:** Done

## Summary

Three failures that agent-loop met in silence or never recovered from. A docker call that never returns no longer stops the worker's sweep, and failed `docker kill` and `docker rm` calls are logged (#596). The release gate says when it can't read a file of a handler run it keeps (#595). A corrupt `hosts.build_id` no longer breaks heartbeats and the host list, and the next heartbeat repairs it (#555).

## Context

- TECHNICAL-SPEC §7.2 "Sweep": a failure is logged to stderr and doesn't stop the worker; the sweep runs at start and every 5 minutes. NFR-7 AC3: leftovers of a crashed worker are removed by a later sweep.
- **#596 R4.** `SweepEvery` runs sweeps one after the other, with the worker's context, which has no deadline. `Sweep` passes that context to every docker call, so one call that never returns holds the loop for good.
- **#596 R5.** `Docker.stop` and `Docker.remove` drop the error of `docker kill` and `docker rm`.
- **#595.** `keepRunOutputs` continues without a message on any `readTail` error, not only for a missing file.
- **#555.** `parseBuilds` returns an error for a value that isn't JSON, and both `nextBuilds` (every heartbeat) and `Hosts` return it. The value `null` is worse: it parses, leaves a nil map, and the heartbeat then panics writing to it.

## Approach

- `internal/runners/docker.go`: `dockerBounded` runs one docker call with a time limit and an error that says so. `stop` and `remove` use it and log what failed through a new `Docker.Logger`, as `Local` does.
- `internal/runners/docker_sweep.go`: every sweep call goes through `dockerBounded` too. `limit` gives the time: 1 minute (`CallLimit`), which tests shorten.
- `internal/releasegate/runoutputs.go`: report a read error unless the file is missing.
- `internal/projection/runs.go`: `hostBuilds` replaces `parseBuilds`; a bad value counts as empty and is logged.

## Steps

- [x] #596: failing tests, then the time limits and the logging.
- [x] #595: failing test, then the message.
- [x] #555: failing test, then the repair.

## Acceptance criteria

- #596: each call in the sweep has a time limit, a timeout is logged, and the next sweep runs.
- #596: failed `docker kill` and `docker rm` calls are logged with the run and the container.
- #595: the gate says so when a kept file can't be read, unless it is simply missing.
- #555: an unparsable value counts as empty and is logged, and the next heartbeat repairs the row.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.2 "Sweep": each docker call of a sweep may take 1 minute (`CallLimit`), and the report then says `docker <call>: no answer within 1m0s`. The limit is per call, not per sweep. Why: the spec sets no limit; 1 minute is what the runner already gives `docker kill` and `docker rm`.
- **D2** [gap] TECHNICAL-SPEC §7.2: a `docker kill` or `docker rm` that fails or gets no answer is a warning in the worker's log with `run_id`, `container` and the error. It doesn't change the run's outcome. A SIGTERM call still open when the container ends isn't logged. Why: the spec doesn't say where such a failure shows; the run's result is unaffected and a later sweep removes the container.
- **D3** [gap] TECHNICAL-SPEC §7.2: a stop or removal isn't logged when every line of docker's error says `No such container`, or, for a `docker kill` only, `is not running`. Why: a container that exits just before the kill is no failure; the runner removes possible leftovers before every run, and some docker versions fail that call when there are none, which would warn on every run.
- **D4** [gap] TECHNICAL-SPEC §6.4 "Build wait": a `hosts.build_id` that isn't a JSON object of builds counts as empty. Until the workers under that name heartbeat again, the host counts as last seen running an unknown build. The value is logged once per process, not on each read. Why: the builds really are unknown then, so no item is shown as waiting for a build that may be running; and the board reads the hosts over and over.

## Verification

Cross-platform builds from CLAUDE.md: `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

Done as planned. Each test failed before its fix: a hung call in any of the four places held the sweep for good, the failed kills and removals and the unreadable gate files gave no message, and the bad build values failed the host list or, for `null`, crashed the heartbeat.

The user docs don't change: `docs/GETTING-STARTED.md` and `README.md` say nothing about sweep failures, the gate's messages or `hosts.build_id`, and no command, flag, key or state changes. `CHANGELOG.md` has an entry for each issue.
