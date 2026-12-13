# Work plan: Live tier 2: C4's creation-label event arrives out of order, and C17's Trust doesn't name the commit pushed after the bypass change

**Issue:** [#348](https://github.com/mayusuk/agent-loop/issues/348) (bug)
**Branch:** `issue/348-live-tier-2-c4-s-creation-label-event`
**Base:** `origin/main @ b7bb68f` (checked before branching)
**Status:** Done

## Summary

Fix two live tier 2 failures. C4's settle drops the creation-label event wherever it arrives. C17 waits (Settle) until Trust names both commits; the assertion is unchanged.

## Context

C4: settleMarkers dropped the late creation label only when first. C17 root cause (probed live on the sandbox): the first Trust call after the second push names only the first commit; every call 3s later names both. So it is host/GitHub lag (option a), not the trust logic (b): later calls name the post-change commit as #101 D5 wants.

## Approach

conformance/tracker.go (dropCreationLabel), conformance/trust.go (trustNaming, settleTrust), tests in conformance/settle_test.go. No adapter change.

## Steps

- [x] C4 out-of-order test and fix
- [x] Probe C17 live, then settle fix

## Acceptance criteria

- Unit tests for C4 ordering and the C17 cause, failing before the fix.
- Live narrowed C4 and C17 run passes.

## Decisions

None.

## Verification

Live narrowed run of C4 and C17 on the sandbox (in the PR).

## Risks and open questions

None.

## Outcome

C4 and C17 fixed in the suite only; no deviations.
