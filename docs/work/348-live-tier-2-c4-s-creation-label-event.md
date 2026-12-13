# Work plan: Live tier 2: C4's creation-label event arrives out of order, and C17's Trust doesn't name the commit pushed after the bypass change

**Issue:** [#348](https://github.com/mayusuk/agent-loop/issues/348) (bug)
**Branch:** `issue/348-live-tier-2-c4-s-creation-label-event`
**Base:** `origin/main @ b7bb68f` (checked before branching)
**Status:** Done

## Summary

Fix two live tier 2 failures. C4's settle drops the creation-label event wherever it arrives. C17 waits (Settle) until Trust names both commits; the assertion is unchanged.

## Context

C4: settleMarkers dropped the late creation label only when first. C4 second cause, found with a direct probe on the sandbox: a label added right after an issue is created with a label gets its own event twice (a creation race); waiting 5s avoids it. So C4 waits for the creation label's event before its first change. C17 root cause (probed live on the sandbox): the first Trust call after the second push names only the first commit; every call 3s later names both. So it is host/GitHub lag (option a), not the trust logic (b): later calls name the post-change commit as #101 D5 wants.

## Approach

conformance/tracker.go (dropCreationLabel, awaitCreationLabel), conformance/trust.go (trustNaming, settleTrust), tests in conformance/settle_test.go. No adapter change.

## Steps

- [x] C4 out-of-order test and fix
- [x] Probe C17 live, then settle fix

## Acceptance criteria

- Unit tests for C4 ordering and the C17 cause, failing before the fix.
- Live narrowed C4 and C17 run passes.

## Decisions

- **D1** [open] INTEGRATION-SPEC §11 C4: on GitHub, adding a label right after an issue is created with a label can report the added label's event twice (observed on the sandbox, 2026-12-13). The adapter reports what GitHub's events feed says and does not dedupe; the suite avoids the race by waiting for the creation label's event. Whether the adapter should drop such duplicates is not settled. Why: it is a GitHub feed quirk the spec does not cover.

## Verification

Live narrowed run of C4 and C17 on the sandbox (in the PR).

## Risks and open questions

None.

## Outcome

C4 and C17 fixed in the suite only; no deviations.
