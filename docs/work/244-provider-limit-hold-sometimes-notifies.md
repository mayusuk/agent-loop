# Work plan: Provider-limit hold sometimes notifies the owner twice (TestD13_HoldStopsPickingAndNotifiesOnce flaky on macOS CI)

**Issue:** [#244](https://github.com/mayusuk/agent-loop/issues/244) (bug)
**Branch:** `issue/244-provider-limit-hold-sometimes-notifies`
**Base:** `origin/main @ bf4201b` (checked before branching)
**Status:** Done

## Summary

TestD13_HoldStopsPickingAndNotifiesOnce failed about 3% of runs under CPU load (9 of 300) with two provider_limit notices. The cause is in the test harness, not the workflow, so the fix is in the test.

## Context

Under load the failing runs show two notices with keys for holds ending at 11:00:01 and 13:00:01: two holds 2h apart, not one hold notified twice. Item b asked the project for admission after item a's limit was reported, so the hold refused b (FR-10, D13: no agent stage starts during a hold). b then ran after the hold ended. The test handler limits the first two runs of any item, so b's first run was limited and began a second hold, with its own notice. The workflow did right: a second hold gets its own notice. The test assumed a and b were both admitted before either limit was reported, which nothing guaranteed.

## Approach

Test only. A `together` wrapper makes the first two implement runs both start before either returns, so both items are admitted before the limit is reported. No assertion changes, no workflow change, so no GetVersion guard and no history changes. The failure message now also prints the notices with their keys.

## Steps

- [x] Reproduce: 9 of 300 failures under 24 busy loops.
- [x] Add `together` to the test and use it.

## Acceptance criteria

- FR-16 AC5: the owner is notified once per hold; the test keeps asserting one notice.
- The stress run (`-count=300` under CPU load) has no failures.

## Decisions

None.

## Verification

Stress run, 24 `yes` loops, `go test -race -c` binary, `-test.count=300`: before 9 of 300 failed; after 0 of 300.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Fixed in the test harness only. The workflow logic is unchanged.

Review round 1: R1 added TestFR16AC5_SecondHoldAfterFirstEndsNotifiesAgain; R2 tightened the D13 test to assert both first runs start before the hold. No pushbacks.
