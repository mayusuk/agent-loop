# Work plan: FindItem in dry runs, fake record-type check, dead materialise branch (follow-up from #224 R12–R14)

**Issue:** [#236](https://github.com/mayusuk/agent-loop/issues/236) (bug)
**Branch:** `issue/236-finditem-in-dry-runs-fake-record-type`
**Base:** `origin/main @ 4dab038` (checked before branching)
**Status:** Done

## Summary

Dry runs pass FindItem to the real tracker without recording it; the fake's FindItem matches the record type (C24 checks it); the unreachable plan-state Tracking branch of trackingItem is removed; tests for #238 R6.

## Context

From #224 R12-R14 and #238 R6. INTEGRATION-SPEC §12.3 (reads pass through), §8 (FindItem matches on type and key). A plan with a Tracking in its state is materialised and cannot be abandoned.

## Approach

recording.Tracker.FindItem delegates; fake findItem adds the type check; C24 adds a task-type lookup under a plan key; trackingItem drops the plan-state branch (an activity body change: no GetVersion, histories replay); #160 D6 updated.

## Steps

- [x] Fix, tests and conformance case
- [x] Update #160 D6

## Acceptance criteria

- FindItem in a dry run is a read, not recorded.
- C24 fails if the record type is ignored.
- Unreachable branch removed, #160 D6 updated.
- Tests for #238 R6.

## Decisions

None.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Also fixed an unlocked read in TestFR17AC10_OpenTaskItemKeepsTheTrackingItemOpen that raced under -race.
Review round 1 (R1-R4): R2 rewrote TestFR17AC9_AbandonSkipsADeletedTrackingItem to find a lost run's tracking item and get not-found on the comment (fails without the skip). R3 added a timeout case to TestFR17AC8_CrashWithoutDetailsLeavesLabelledUnchanged. R4 removed the unread RecordPlan.Tracking (recorded as part of #160 D6). R1 updated spec issue #223 with the D6 wording. No pushbacks.
