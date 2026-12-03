# Work plan: Specs: fold the v0.2 planning spec follow-ups #182, #186, #188, #192, #200, #208, #223, #237, #190, #239

**Issue:** [#246](https://github.com/mayusuk/agent-loop/issues/246) (feature)
**Branch:** `issue/246-specs-fold-the-v0-2-planning-spec`
**Base:** `origin/main @ db20aa6` (checked before branching)
**Status:** Done

## Summary

Fold the v0.2 planning spec follow-ups (#182, #186, #188, #192, #200, #208, #223, #237, #190, #239) into the three specs. Docs only. Each decision is applied to the section it cites, or recorded below as already in the specs, as code-only detail, or as open.

## Context

Specs are the source of truth (PRODUCT-SPEC > INTEGRATION-SPEC > TECHNICAL-SPEC). Earlier work (#170 / PR #171 and the PRs for these issues) had already put the code-host and tracker port changes (`PlanAt`, `Proposals`, `CommentOnChange`, `FindItem`, C19-C24), `plan validate`, and the `NextMintID` numbering into the specs. Other coders fold other follow-ups into the same files (#247, #248), so edits stay in the cited sections.

## Approach

One commit of spec edits. Edited: PRODUCT-SPEC §6 diagram and state list, FR-9 AC1/AC7, FR-10 AC1, FR-17 AC8-AC11, §7 table rows, §11.2 step 10. INTEGRATION-SPEC §4.1-4.2, §5.2 (mint), §6.5, §7, §8.3. TECHNICAL-SPEC §3.1, §4, §6.1, §6.3, §9, §10, §11, §13, §14.

## Steps

- [x] Read every decision and check it against the specs
- [x] Apply the decisions to the cited sections
- [x] Run the checks, ship

## Acceptance criteria

- Each listed issue's decisions are applied, or marked as skipped with the reason (mapping table below).
- Open decisions are listed as open questions, not invented.

## Mapping

| Issue | Where applied | Skipped, with reason |
|---|---|---|
| #182 | D1 TECH §3.1, INT §7; D2 INT §5.2; D3-D7, D10 INT §7; D8 INT §4.2; D9 INT §7 (stated as not checked) | none |
| #186 | D1, D7, D8, D10, D13 PRODUCT §6, FR-9; D2-D6, D9, D11, D12 TECH §4, FR-10 AC1, FR-17; D14 INT §4.1, TECH §9; D3 INT §6.5 | D15 open (see Decisions) |
| #188 | D1-D4, D6 already in INT §8.3 (D9 added); D5 INT §8.3 (added "only the coder"); D7 already in INT §11 | D8 resolved by #192 D1/D3; D10 is CLAUDE.md |
| #192 | D1 already in INT §8.3; D2, D3, D5-D10 INT §5.2; D4 INT §4.2 | none |
| #200 | D1, D2, D4, D5 TECH §6.1, §6.3; D3 PRODUCT FR-9, TECH §13; D6 TECH §10; D7, D8, D9 TECH §11; D10 PRODUCT FR-9; D11 TECH §6.1 | none |
| #208 | D1-D3 TECH §6.1, FR-17 AC8; D4 FR-17 AC8; D5 FR-10 AC1; D6-D8, D13, D14 INT §7, TECH §9; D9, D10 FR-17 AC11, TECH §6.3; D11 INT §7 | D12 open (RecordPlan format; the abandon record is in INT §6.1/§8.3, the reject needs none) |
| #223 | D1, D3, D8 TECH §6.1; D2, D6, D10 FR-17 AC9, TECH §9 (the port is already in INT §8); D4 TECH §11 board; D5, D9 TECH §11; D7 FR-17 AC10 | none |
| #237 | D1 INT §7 (Labelled, MaterialiseStopped), FR-17 AC8 | `plan-labelled` GetVersion and replay file: implementation detail |
| #190 | D1-D5 already in TECH §11 and INT §7; D9 TECH §14; D8 TECH §14 | D6, D7 profile and README contents, not spec behaviour; D10 open; D11 is CLAUDE.md |
| #239 | D1 TECH §11 (project validate); D3, D4, D6 PRODUCT §11.2 step 10 | D2 test import detail; D5 open |

## Decisions

- **D1** [open] FR-9 AC1, TECHNICAL-SPEC §6.1 (#186 D15): a pause holding mint and materialise is the workflows' admission check, stated in TECH §4 but with no further rule. Why: nothing more to settle here.
- **D2** [open] FR-9 (#190 D10): how the minter treats a hand-written plan directory such as `plans/example/` when it reads the plans directory as context isn't specified.
- **D3** [open] PRODUCT-SPEC FR-11 AC1 (#239 D5): the board row can briefly read `implementing` while the review's run is queued, because the decision record and the run start are separate writes. Not specified.
- **D4** [open] CLAUDE.md (#188 D10, #190 D11): it says the conformance suite is C1-C18 and lists local checks; CLAUDE.md isn't a spec and the coder may not edit it, so the owner updates it.
- **D5** [open] FR-17 AC9 (#208 D12): the format of the `RecordPlan` record for a reject, which writes no comment, isn't specified; the abandon comment's format is (INT §6.1, §8.3).
- **D6** [gap] FR-17 AC11: the creation order and pause rules from #208 D6, D9, D10 are given their own acceptance criterion, since no AC held them. Why: the existing ACs name neither.

## Verification

`wf.py verify --plan`, and a read of each spec diff against the decision text.

## Risks and open questions

Parallel edits by #247 and #248 may conflict textually in the same files; merge origin/main before shipping.

## Outcome

All ten issues folded as in the mapping table. Open items are listed under Decisions.
