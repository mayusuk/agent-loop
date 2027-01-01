# Work plan: TestFR12AC4_AClosedItemStopsItsCheck fails when a busy machine takes over 5 seconds to cancel the check

**Issue:** [#694](https://github.com/mayusuk/agent-loop/issues/694) (bug)
**Branch:** `issue/694-testfr12ac4-acloseditemstopsitscheck`
**Base:** `origin/main @ d04dfb1` (checked before branching)
**Status:** In progress

## Summary

`TestFR12AC4_AClosedItemStopsItsCheck` failed when the check's first heartbeat went out before the item's close had cancelled the check: the Temporal SDK then holds the next heartbeat for 60 s, and only a heartbeat tells an activity that it is cancelled. The test now sends heartbeats only once the check is cancelled, and waits for the check's context with no limit of its own. Four other fakes of the package that waited a short real time no longer fail a test on a busy machine. Only tests change.

## Context

- FR-12 AC4, TECHNICAL-SPEC §6.5 "Stopping a running handler": when the item closes, the workflow cancels the activity, and the check's context ends.
- **Root cause.** It isn't slowness alone, as the issue guessed. An activity learns of its cancel from the answer to a heartbeat. After a heartbeat it sends, the SDK (v1.45.0, `temporalInvoker.Heartbeat`) keeps later ones for 80% of the heartbeat timeout, at most 60 s. Here that is 60 s. The test beats every 1 ms and the fake check closes the item at once, so the test passed only when the cancel was done before the first beat. When the beat was first, the check couldn't hear of the cancel for 60 s, and its 5 s ran out. A busy machine makes that order likelier.
- Measured with a temporary probe: closing the item at once, the first beat came after the cancel and ended the check within 0.3 ms (3 of 3 runs). Closing it 20 ms later, the check had not ended 8 s and 8,000 beats later.
- So the issue's suggested fix isn't enough alone: without the 5 s, the check would wait until the test environment's idle time-out (10 s) panics.
- The test environment gives its activities no `MaxHeartbeatThrottleInterval`, so worker options can't shorten the 60 s.
- Other short real-time waits in the package's fakes (live and recording tests left out):
  - `together` (`providerlimit_test.go`): a run goes on after 5 s without the other, and the test then fails.
  - `concurrency.wrap` (`slots_test.go`): a run goes on after 1 s without the second, and the test then counts 1 run at once, not 2.
  - `TestFR16AC4_LoweredLimitDoesntStopARunningStage` (`limitraise_test.go`): sleeps 200 ms for the project to take a config.
  - `TestFR15AC2_TheSlotIsFreeBeforeTheRunsEndIsRecorded` (`untaken_test.go`): waits 2 s for a slot to come back.
  - `TestFR16AC2_StoppedStageReleasesItsSlot` (`slots_cancel_test.go`): a mock waits 5 s for a context that the test environment never cancels. It can't fail the test, but after 5 s the run would end by itself and not by the stop. `handback_test.go` already has the right form.
  - `scenario_v03_test.go` waits a minute and says what was missing. Left as it is.

## Approach

- `verify_test.go`: the fake check closes the item only after a heartbeat was due, which is the order that failed, so the test no longer depends on which comes first. The heartbeat hook sends nothing until the test environment reports the cancel (`SetOnActivityCanceledListener`), and then calls the real hook. The check waits for its context alone. What the test asserts stays.
- `together` and `concurrency.wrap`: wait for the runs to be in flight together with no limit. If that never happens the environment's idle time-out ends the test with the workflow's stack. `wrap` keeps its 1 s for the runs after that, because the last ones have no partner.
- `limitraise_test.go`, `untaken_test.go`: poll for the state the test needs, for up to a minute. Their polls end as soon as it is there.
- `slots_cancel_test.go`: the mock waits until the workflow has ended, as in `handback_test.go`.

## Steps

- [x] The fake check closes the item after a heartbeat was due: the test fails every time
- [ ] Hold the heartbeats until the cancel, and wait for the context with no limit
- [ ] The other fakes: no short real-time waits

## Acceptance criteria

- The test doesn't depend on how fast the machine is, or on whether a heartbeat or the cancel comes first.
- It still asserts that the check's context ends, no change is opened, and the results are `done`, `stopped`.
- The other tests of the package with the same pattern are looked at.

## Decisions

- **D1** [open] TECHNICAL-SPEC §6.5 "Stopping a running handler": the spec doesn't say how soon a handler or check stops after its item closes. With a heartbeat every 30 s, a 2-minute heartbeat timeout and the SDK's default throttle, a worker hears of the cancel up to about 60 s later. Why: found while looking for the cause; the product isn't changed here.

## Verification

- The changed tests repeated with `-race`, and the waits that changed checked with a temporary delay longer than the old limit.

## Risks and open questions

- None for the owner.

## Outcome

_Filled in before shipping._
