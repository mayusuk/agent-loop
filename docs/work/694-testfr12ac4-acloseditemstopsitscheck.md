# Work plan: TestFR12AC4_AClosedItemStopsItsCheck fails when a busy machine takes over 5 seconds to cancel the check

**Issue:** [#694](https://github.com/mayusuk/agent-loop/issues/694) (bug)
**Branch:** `issue/694-testfr12ac4-acloseditemstopsitscheck`
**Base:** `origin/main @ d04dfb1` (checked before branching), rebased onto `0e8e45b`
**Status:** Done

## Summary

`TestFR12AC4_AClosedItemStopsItsCheck` failed when the check's first heartbeat went out before the item's close had cancelled the check: the Temporal SDK then holds the next heartbeat for 60 s, and only a heartbeat tells an activity that it is cancelled. The test now sends heartbeats only once the check is cancelled, and waits for the check's context with no limit of its own. Four other tests of the package no longer wait a short real time in a fake. Only tests change.

## Context

- FR-12 AC4, TECHNICAL-SPEC §6.5 "Stopping a running handler": when the item closes, the workflow cancels the activity, and the check's context ends.
- **Root cause.** It isn't slowness alone, as the issue guessed. An activity learns of its cancel from the answer to a heartbeat. After a heartbeat it sends, the SDK (v1.45.0, `temporalInvoker.Heartbeat`) keeps later ones for 80% of the heartbeat timeout, at most 60 s. Here that is 60 s. The test beats every 1 ms and the fake check closes the item at once, so the test passed only when the cancel was done before the first beat. When the beat was first, the check couldn't hear of the cancel for 60 s, and its 5 s ran out. A busy machine makes that order likelier.
- Measured with a temporary probe: closing the item at once, the first beat came after the cancel and ended the check within 0.3 ms (3 of 3 runs). Closing it 20 ms later, the check had not ended 8 s and 8,000 beats later.
- So the issue's suggested fix isn't enough alone: without the 5 s, the check would wait until the test environment's idle time-out (10 s) panics.
- The test environment gives its activities no `MaxHeartbeatThrottleInterval`, so worker options can't shorten the 60 s.
- Other short real-time waits in the package's fakes (live and recording tests left out):
  - `together` (`providerlimit_test.go`): a run goes on after 5 s without the other, and its comment says that the test then fails. Delays of 6 s in the second run or its activities didn't make it fail, so this is a precaution.
  - `concurrency.wrap` (`slots_test.go`): a run goes on after 1 s without the second. Left as it is: with every second run 1.5 s late the test still passes, because the third run meets the late one.
  - `TestFR16AC4_LoweredLimitDoesntStopARunningStage` (`limitraise_test.go`): sleeps 200 ms for the project to take a config.
  - `TestFR15AC2_TheSlotIsFreeBeforeTheRunsEndIsRecorded` (`untaken_test.go`): waits 2 s for a slot to come back.
  - `TestFR16AC2_StoppedStageReleasesItsSlot` (`slots_cancel_test.go`): a mock waits 5 s for a context that the test environment never cancels. It can't fail the test, but after 5 s the run would end by itself and not by the stop. `handback_test.go` already has the right form.
  - `scenario_v03_test.go` waits a minute and says what was missing. Left as it is.

## Approach

- `verify_test.go`: the fake check closes the item only after a heartbeat was due, which is the order that failed, so the test no longer depends on which comes first. The heartbeat hook sends nothing until the test environment reports the cancel (`SetOnActivityCanceledListener`), and then calls the real hook. The check waits for its context alone. What the test asserts stays.
- `together`: wait for the runs to be in flight together with no limit. If that never happens the environment's idle time-out ends the test with the workflow's stack.
- `limitraise_test.go`: read the project's config in a callback queued behind the config signal. The environment runs its callbacks in order, each with its workflow task, so nothing waits for real time. (A poll from the handler isn't possible: a query runs on the caller's goroutine and races with the workflow.)
- `untaken_test.go`: the poll for the slot goes on for up to 30 s, and still ends as soon as the slot is back. The test gives its environment an idle time-out of one minute, so that a slot that stays held fails the assertion and doesn't panic at the usual 10 s (corrected in #700, finding R1 of the review of #713).
- `slots_cancel_test.go`: the mock waits until the workflow has ended, as in `handback_test.go`.

## Steps

- [x] The fake check closes the item after a heartbeat was due: the test fails every time
- [x] Hold the heartbeats until the cancel, and wait for the context with no limit
- [x] The other fakes: no short real-time waits

## Acceptance criteria

- The test doesn't depend on how fast the machine is, or on whether a heartbeat or the cancel comes first.
- It still asserts that the check's context ends, no change is opened, and the results are `done`, `stopped`.
- The other tests of the package with the same pattern are looked at.

## Decisions

- **D1** [open] TECHNICAL-SPEC §6.5 "Stopping a running handler": the spec doesn't say how soon a handler or check stops after its item closes. With a heartbeat every 30 s, a 2-minute heartbeat timeout and the SDK's default throttle, a worker hears of the cancel up to about 60 s later. Why: found while looking for the cause; the product isn't changed here.

## Verification

- The new order without the fix: 3 of 3 runs failed with the issue's message, `the check went on after the item was closed`. With the fix: 30 of 30 passed with `-race`, and 10 of 10 at background priority (`taskpolicy -b`).
- A check that is never cancelled still fails the test: with every heartbeat held back, it ended after 10 s with `test timeout: 10s` and the workflow's stack.
- With a temporary delay, the old versions of two of the other tests failed: `TestFR16AC4_LoweredLimitDoesntStopARunningStage` with the config signal 1 s late, and `TestFR15AC2_TheSlotIsFreeBeforeTheRunsEndIsRecorded` with the slot back after 3 s. The second passes now with the same delay. The first no longer depends on time: its read is queued behind the signal.
- The five changed tests passed 10 times each with `-race`.

## Risks and open questions

- A check that never stops now ends the whole package's test run with a panic, as every stuck workflow test does, and not with this test's own message. The issue asked for that.

## Outcome

Done as planned. Only tests changed, so no user docs or changelog entry are needed. The cause was the order of the first heartbeat and the cancel, not slowness alone, so the issue's suggested fix (no 5 s limit) was needed but not enough. No follow-up issues besides the spec one for D1.
