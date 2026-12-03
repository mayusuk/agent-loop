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
| #186 | D1, D7, D8, D10, D13 PRODUCT §6, FR-9; D2-D6, D9, D11, D12 TECH §4, FR-10 AC1, FR-17; D14 INT §4.1, TECH §9; D3 INT §6.5 | D15 applied: TECH §4, §6.3, FR-17 AC11; the deployment pause refusing a mint as `project_paused` is now in FR-9 AC1 |
| #188 | D1-D4, D6 already in INT §8.3 (D9 added); D5 INT §8.3 (added "only the coder"); D7 already in INT §11 | D8 resolved by #192 D1/D3; D10 applied to CLAUDE.md (C1–C24) |
| #192 | D1 already in INT §8.3; D2, D3, D5-D10 INT §5.2; D4 INT §4.2 | none |
| #200 | D1, D2, D4, D5 TECH §6.1, §6.3; D3 PRODUCT FR-9, TECH §13; D6 TECH §10; D7 TECH §11; D8, D9 TECH §11 (board header and mint notifications, after the §10 projection table); D10 PRODUCT FR-9; D11 TECH §6.1 | none |
| #208 | D1-D3 TECH §6.1, FR-17 AC8; D4 FR-17 AC8; D5 FR-10 AC1 and TECH §11 (notification content); D6-D8, D13, D14 INT §7, TECH §9; D9, D10 FR-17 AC11, TECH §6.3; D11 INT §7 | D12 settled by #223 D2: a reject's RecordPlan writes nothing on the tracker (TECH §4) |
| #223 | D1, D3, D8 TECH §6.1; D2, D6, D10 FR-17 AC9, TECH §9 (the port is already in INT §8); D4 TECH §11 board; D5, D9 TECH §11; D7 FR-17 AC10 | none |
| #237 | D1 INT §7 (Labelled, MaterialiseStopped), FR-17 AC8 | `plan-labelled` GetVersion and replay file: implementation detail |
| #190 | D1-D5 TECH §11 (summary line and exit 2 added) and INT §7; D9 TECH §14; D8 TECH §14 | D6, D7 profile and README contents, not spec behaviour; D10 settled by the owner (FR-9 AC2); D11 already applied (CLAUDE.md lists `validate-plans.sh`) |
| #239 | D1 TECH §11 (project validate); D3, D6 PRODUCT §11.2 step 10; D4 already in TECH §15 (the live run skips step 10's mint) | D2 test import detail; D5 is bug #255 (owner chose to fix it; FR-11 unchanged) |

## Decisions

- **D1** [gap] FR-9 AC1, TECHNICAL-SPEC §6.1 (#186 D15): already applied in TECH §4, §6.3 and FR-17 AC11; the deployment pause refusing a mint is now in FR-9 AC1.
- **D2** [gap] FR-9 (#190 D10): settled by the owner on #190: no special case. The minter reads every directory under `plans_dir` as context, `plans/example/` included. Written into FR-9 AC2.
- **D3** [gap] PRODUCT-SPEC FR-11 AC1 (#239 D5): the board row can briefly read `implementing` while the review's run is queued. The owner chose to fix it, as bug #255 (decision record and run start in one transaction). FR-11 is unchanged.
- **D4** [gap] CLAUDE.md (#188 D10): the conformance range is now C1–C24. #190 D11 was already applied.
- **D5** [gap] FR-17 AC9 (#208 D12): settled by #223 D2. A reject writes nothing on the tracker; the decision log and `plans` row hold `plan_rejected` (TECH §4).
- **D6** [gap] FR-17 AC11: the creation order and pause rules from #208 D6, D9, D10 are given their own acceptance criterion, since no AC held them. Why: the existing ACs name neither.

## Verification

`wf.py verify --plan`, and a read of each spec diff against the decision text.

## Risks and open questions

Parallel edits by #247 and #248 may conflict textually in the same files; merge origin/main before shipping.

## Outcome

All ten issues folded as in the mapping table. Open items are listed under Decisions.

Review round 1: R1-R9 all fixed in the specs, CLAUDE.md (C1–C24) and this plan; D1, D4 and D5 are settled. #190 D10 and #239 D5 were left for the owner, who has since ruled on both (below). No pushbacks.
Owner rulings applied: #190 D10 in FR-9 AC2; #239 D5 tracked as #255.
