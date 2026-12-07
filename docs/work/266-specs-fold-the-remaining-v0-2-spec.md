# Work plan: Specs: fold the remaining v0.2 spec follow-ups #249, #252, #256, #258, #263, #265

**Issue:** [#266](https://github.com/mayusuk/agent-loop/issues/266) (feature)
**Branch:** `issue/266-specs-fold-the-remaining-v0-2-spec`
**Base:** `origin/main @ 5933d01` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #249, #252, #256, #258, #263 and #265 into the three specs. Docs only.

## Context

Earlier folds: #250, #251, #253. Owner rulings: #190 D10 no special case (already in FR-9 AC2); #239 D5 fixed by #255.

## Approach

Each entry is written into the section it cites or marked as already covered: #249 D1 NFR-7 AC3; #249 D2 and D3 are owner rulings (D1, D2 below); #252 is already applied: D1 in FR-9 AC1, D2 in FR-9 AC2, D3 in FR-11 (unchanged, fixed by #255), D4 in CLAUDE.md, D5 in TECH §4 (`plan_rejected`), D6 in FR-17 AC11; #256, #263 FR-14 AC2, TECH 6 capable-host wait, INTEGRATION 4.1 run_id; #258 TECH 119; #265 TECH T9 limits.

## Steps

- [x] Edit specs
- [x] Verify

## Acceptance criteria

Every decision is reflected in the specs or marked as already covered.

## Decisions

- **D1** [gap] PRODUCT-SPEC NFR-7 AC3 (#249 D1): the NFR-7 AC3 added by the fold stays. Why: the owner decided it.
  Owner: keep the new NFR-7 AC3 (ruled 2026-12-07).
- **D2** [gap] PRODUCT-SPEC D38 (#249 D2): the vendored excerpts file is redundant now that specs and handlers share one repository. Why: the owner decided it.
  Owner: delete `handlers/docs/specs/agent-loop-excerpts.md`; references now point to the matching sections in `specs/` (ruled 2026-12-07). Done in this PR: `handlers/README.md` and the v0.1 handlers plan. Older work plans (#179, #206, #215, #247) keep the filename as history.
- **D3** [gap] PRODUCT-SPEC D38 (#249 D3): needs no change, because it is history. Why: the owner decided it.
  Owner: no change (ruled 2026-12-07).

## Verification

`wf.py verify --plan`.

## Risks and open questions

None.

## Outcome

Done as in Approach.

Review round 1 (R1, R2, R3): fixed the TECH §6.4 planning-row wording, named where each already-covered entry is covered, and noted unsuffixed run IDs for older mints in INTEGRATION §4.1. Applied the owner's #249 rulings. No pushbacks.