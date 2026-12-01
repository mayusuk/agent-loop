# Work plan: Test that a repeated slot request already queued in the deployment workflow is queued and granted once (follow-up from #211 R7)

**Issue:** [#212](https://github.com/mayusuk/agent-loop/issues/212) (bug)
**Branch:** `issue/212-test-that-a-repeated-slot-request`
**Base:** `origin/main @ 6761e84` (checked before branching)
**Status:** Done

## Summary

Adds a deployment-workflow test proving a slot request repeated while queued, or after its grant, is queued once and granted once with the slot count unchanged. No behaviour change.

## Context

deployment.go onRequest skips a request already in Waiting and re-sends the grant for one already in Slots (#161 D13). No test covered it. The test passed against the existing code, so there is no bug.

## Approach

One test in internal/workflows/deployment_test.go using Temporal's testsuite, limit 1.

## Steps

- [x] Add TestFR16AC2_RepeatedSlotRequestQueuedAndGrantedOnce.

## Acceptance criteria

- Same request sent twice while queued and once after grant: queued once, granted once from the queue, slots unchanged.

## Decisions

- **D1** [ambiguity] PRODUCT-SPEC FR-16 AC2: the issue says to name the test after FR-9, but FR-9 is minting; the agent-run limit is FR-16 AC2, so the test uses that. Why: FR-9 has no slot criterion.

## Verification

Standard checks.

## Risks and open questions

None.

## Outcome

Test added; it passed against existing code, so no code change.

- Review round 1: R1 (exact 2 queued notices for b, none for a) and R2 (compare Slots/Waiting lists) fixed in the test; no pushbacks.
