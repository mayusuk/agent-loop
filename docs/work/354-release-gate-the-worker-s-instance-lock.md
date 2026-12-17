# Work plan: Release gate: the worker's instance lock uses the owner's ~/.local/state (root-owned here), so tier 3's worker dies at start and the scenario hangs

**Issue:** [#354](https://github.com/mayusuk/agent-loop/issues/354) (bug)
**Branch:** `issue/354-release-gate-the-worker-s-instance-lock`
**Base:** `origin/main @ e2ccf0f` (checked before branching)
**Status:** Done

## Summary

The release gate gives each run its own `XDG_STATE_HOME` inside the run directory, so the worker's Docker instance lock never touches the owner's `~/.local/state`. The live scenario test now fails fast, with the worker's output, when a worker exits without being stopped.

## Context

Root cause: `runners.Docker.stateDir()` falls back to `~/.local/state`, and the gate passed the caller's env to the server and the `go test` process (whose scenario test starts the worker), so a root-owned `~/.local/state` killed the worker at start and the scenario waited out its timeout.

## Approach

`releasegate.StateEnv(deployment)` returns `XDG_STATE_HOME=<run dir>/state`. `run.go` adds it to the server env (tier 0 check and each variant run) and to the go test env. `cmd/agent-loop/procwatch_test.go` wraps the scenario's worker in a watcher; `await` fails with the worker's log when it died unasked. `runconfig.go` is untouched (PR #353).

## Steps

- [x] Tests: env carries XDG_STATE_HOME in the run dir; an early-exit worker is reported with its output.
- [x] StateEnv in run.go; watched worker in the scenario test.

## Acceptance criteria

- A unit test shows the env for a run's server and worker sets XDG_STATE_HOME inside the run directory.
- A unit test shows a worker that exits at start is reported promptly with its output.

## Decisions

- **D1** [gap] INTEGRATION-SPEC / docs/LIVE-SCENARIO.md: each gate run's state directory is `<run dir>/state`, set through `XDG_STATE_HOME`, not a new worker flag. Why: the issue suggests it and `stateDir()` already honours it.
- **D2** [gap] docs/LIVE-SCENARIO.md: the scenario test checks for a dead worker each time it polls (every 10 s), not by a separate watcher failing the test. Why: `t.Fatal` is only legal on the test goroutine.

## Verification

Unit tests only; the live gate was not run.

## Risks and open questions

None needed the owner. The fix was checked with unit tests only, and the live gate was left to the owner. Tier 4's real-delivery worker was not watched by this change (filed as #358).

## Outcome

Done as planned, in PR #356: `releasegate.StateEnv` puts `XDG_STATE_HOME` in the run directory for the tier 0 check, every variant's server and the `go test` env, and the scenario test's workers are watched (`procwatch_test.go`), so `await` fails with the worker's output when one exits unasked. No deviations. The review's follow-ups (tier 4's worker, a tier 4 env test, a test of `await`'s fail path, and this section) were filed as #358.
