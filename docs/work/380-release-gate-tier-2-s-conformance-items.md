# Work plan: Release gate: tier 2's conformance items stay open and take tier 3's WIP slots, so step 1 never starts

**Issue:** [#380](https://github.com/mayusuk/agent-loop/issues/380) (bug)
**Branch:** `issue/380-release-gate-tier-2-s-conformance-items`
**Base:** `origin/main @ 649b6c2` (checked before branching)
**Status:** Done

## Summary

The gate resets the gate repositories again before every live tier after the first, so tier 3 never sees tier 2 leftovers (and tier 4 starts clean). Each reset is recorded in the report.

## Context

Root cause: Execute reset once before tier 0. Tier 2 (TestLiveConformance) leaves open items and PRs on the sandbox; tier 3 workers picked them up and they took both WIP slots.

## Approach

Execute: before each live tier (N>0) once a live tier has run in this run, call Runner.Reset; lines go to Result.Resets prefixed "before tier N:"; a failure stops the run.

## Steps

- [x] Tests TestIssue380_*, then the change in internal/releasegate/run.go.

## Acceptance criteria

- A gate test proves tier 3 starts after a reset that follows tier 2.

## Decisions

- **D1** [gap] TECHNICAL-SPEC section 14: the spec says only that reset runs before the run; chose to reset before every live tier after the first (so tier 4 on e2e-project too), rather than changing tier 2 to clean up. Why: cleanup in the tests would miss anything a failed case leaves behind; reset is idempotent.
- **D2** [gap] TECHNICAL-SPEC section 14: the report format is not specified; each reset line before a later live tier is prefixed "before tier N: " in `Resets`. Why: it tells a reader which reset it was.
- **D3** [gap] TECHNICAL-SPEC section 14: a failed reset between tiers sets FirstFailure to "reset before tier N: <err>" (scrubbed). Why: it names the tier that did not start, and the first reset's "reset before the run: " text is kept.
- **D4** [gap] TECHNICAL-SPEC section 14: when a reset between tiers fails the run stops there and the later tiers are not run, rather than being skipped one by one. Why: tests on a dirty sandbox prove nothing, and section 14 already stops at the first failure.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Implemented as in Approach.
Review round 1: R1 (ordering test), R2 (D2-D4 recorded), R3 (Resets comment) fixed; no pushbacks.
