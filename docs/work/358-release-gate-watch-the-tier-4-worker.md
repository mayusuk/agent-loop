# Work plan: Release gate: watch the tier 4 worker for early exit, and close the #356 test gaps

**Issue:** [#358](https://github.com/mayusuk/agent-loop/issues/358) (bug)
**Branch:** `issue/358-release-gate-watch-the-tier-4-worker`
**Base:** `origin/main @ 1175ba1` (checked before branching)
**Status:** Done

## Summary

Tier 4's real-delivery worker is now watched like tier 3's scenario worker: if it exits without being stopped, the issue in hand fails at the next poll with the worker's output, and no further issue is filed. Tests now cover tier 4's `XDG_STATE_HOME`, and `await`'s early-exit path. The #354 work plan's template sections are filled in.

## Context

Follow-ups from the #356 review (TECHNICAL-SPEC §14 tier 4, docs/LIVE-SCENARIO.md).

Root cause (R2): `realDelivery` in `cmd/agent-loop/real_delivery_live_test.go` starts its worker with a bare `exec.Command`, not `startWatched` (`procwatch_test.go`), and `delivery.wait` only polls GitHub and the board. A worker that dies at start leaves each issue to wait out its 40-minute deadline, twice, with no worker output in the failure.

R1: `internal/releasegate/stateenv_test.go` runs tier 3 only; tier 4's servers and `go test` env get `StateEnv` through the same `runOne` path but nothing proves it.

R3: `live.await` (scenario_live_test.go) calls `t.Fatalf`, so its died path has no unit test; only `diedEarly` is tested.

## Approach

- `procwatch_test.go`: a pure `awaitUntil(timeout, poll, cond, died) error` holds the poll loop; `live.await` calls it and `t.Fatalf`s on its error. Unit tests drive it with a real watched process.
- `delivery` gets `workerDied func() error` (nil: not watched). `wait` checks it each poll and stops with "the worker exited early ...". `attempt` checks it before filing and fails without filing. `reset` closes the issue and its change as usual but skips the wait for the item to leave the board when the worker is dead.
- `realDelivery` starts its worker with `startWatched`, stops it with `stop(SIGTERM)` in cleanup, and sets `d.workerDied = p.diedEarly`.
- `stateenv_test.go`: a tier 4 case checking both runs' servers and `go test` env.
- docs/work/354-*.md: fill in Risks and Outcome.

## Steps

- [x] Plan.
- [x] R3: `awaitUntil` with tests; `live.await` uses it.
- [x] R2: the delivery stops on a dead worker; harness tests; `realDelivery` watches its worker.
- [x] R1: tier 4 state env test.
- [x] R4: the #354 work plan's Risks and Outcome.

## Acceptance criteria

- R2: the tier 4 real-delivery worker is watched with `procwatch`; a worker that dies at start fails the attempt promptly with its output.
- R1: a test checks `XDG_STATE_HOME` reaches tier 4's server and `go test` env.
- R3: a test fails if `await`'s early-exit path is removed.
- R4: docs/work/354-*.md Outcome and Risks hold no template text.

## Decisions

- **D1** [gap] docs/LIVE-SCENARIO.md (tier 4): once the tier 4 worker has died, no further seed issue is filed: each remaining attempt fails at once with "the worker is not running: ..." and the worker's output. Why: a new issue can never be delivered without a worker, and filing it only adds noise to the e2e repo.
- **D2** [gap] docs/LIVE-SCENARIO.md (tier 4): a failed attempt's reset still closes the issue and its change when the worker is dead, but does not wait for the item to leave the board. Why: the board's item leaves only once the loop's workflow sees the close, which needs a worker; waiting would add the full settle time for nothing.

## Verification

Unit tests with fakes only; the live gate was not run (the owner validates live).

## Risks and open questions

The live tier 4 path is exercised only by unit tests of `delivery` and `awaitUntil`; the change to `realDelivery` itself (the watched worker) runs only under `AGENT_LOOP_LIVE=1`.

## Outcome

Done as planned. Tests: `TestIssue358_AwaitFailsPromptlyWithTheOutputOfAWorkerThatDied`, `TestIssue358_AwaitPassesOnTheConditionAndTimesOutWithoutIt` (R3); `TestIssue358_AWorkerThatDiesMidAttemptFailsItPromptlyAndFilesNoMore`, `TestIssue358_AWorkerThatExitsAtStartFilesNoIssue`, `TestIssue358_ARunningWorkerDoesNotStopTheDelivery` (R2); `TestIssue358_Tier4ServersAndTestsStateIsInsideTheRunDirectory` (R1). No deviations, no follow-up issues.
