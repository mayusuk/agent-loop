# Work plan: Flaky on macOS CI: TestScenario11_1_Step9_DailyLimitHoldsUntilTheDayBoundary times out

**Issue:** [#230](https://github.com/mayusuk/agent-loop/issues/230) (bug)
**Branch:** `issue/230-flaky-on-macos-ci-testscenario11-1`
**Base:** `origin/main @ be8f9ad` (checked before branching)
**Status:** Done

## Summary

Fix a data race in `Activities.redactor()` that the race detector reports when two `RunStage` activities run at once, which TestScenario11_1_Step9 does (two items in parallel).

## Context

The reported macOS failure was this race, not a timeout: PR #220 first macOS CI attempt (job 142510775378) logged "race detected" in `redactor()`. The clock is not the cause: the fake clock starts at a fixed 09:00 UTC and the test env follows it, and the test runs in about 0.6 s, far below its 2 minute env timeout. `redactor()` lazily set `a.Redactor` with no lock, so concurrent activities raced on it (reproduced locally under CPU load with `go test -race`). In a worse interleaving two activities could hold different redactors, so a token added to one is not masked by the other. Production wiring always sets Redactor, so only workers built without one are affected.

## Approach

Guard the lazy make in `redactor()` with a mutex (`redactorMu`). No workflow code changes, so no replay impact.

## Steps

- [x] Add a concurrency regression test (fails under -race without the fix).
- [x] Guard `redactor()` with a mutex.

## Acceptance criteria

- Step9 is stable under repeated -race runs under load.
- No check loosened, no timeout raised.

## Decisions

None.

## Verification

`-race -count=25` of Step9 in 24 parallel processes (600 runs): no failures, no races.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Fixed the race and added a regression test. The macOS failure was this race (PR #220, job 142510775378), not a timeout. Review round 1: R1 renamed the test to TestFR13AC3_; R2 corrected the Context and Outcome.