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

Each entry is written into the section it cites or marked as already covered: #249 D1 NFR-7 AC3; #249 D2, D3 stay owner calls; #252 all already applied; #256, #263 FR-14 AC2, TECH 6 capable-host wait, INTEGRATION 4.1 run_id; #258 TECH 119; #265 TECH T9 limits.

## Steps

- [x] Edit specs
- [x] Verify

## Acceptance criteria

Every decision is reflected in the specs or marked as already covered.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

None.

## Outcome

Done as in Approach.