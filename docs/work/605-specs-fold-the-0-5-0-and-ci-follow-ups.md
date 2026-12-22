# Work plan: Specs: fold the 0.5.0 and CI follow-ups

**Issue:** [#605](https://github.com/mayusuk/agent-loop/issues/605) (feature)
**Branch:** `issue/605-specs-fold-the-0-5-0-and-ci-follow-ups`
**Base:** `origin/main @ 7a036a0` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #540, #543, #545, #548, #551, #556, #558, #560, #562, #565, #567, #569, #586, #588, #590, #591 and #598 into the specs, as the rules the merged code follows. Docs only, plus the `profileEffects` guard table, whose two entries for `stages.<stage>.command` and `.contract` no longer differ from TECHNICAL-SPEC §13. No decision needs an owner ruling.

## Context

Earlier folds: #266, #466. #521 is left alone: it belongs to plan PR #522 and task #513. #527 wrote the 0.5.0 rules into the specs before the work; #539, #564 and #581 wrote their own rules into the specs with their code, so most of #565, #586 and #598 is already covered. Owner ruling in the sources: #479 D9 (check only extra args, 2026-12-20).

## Approach

Each entry is written into the section it cites, or marked as already covered (where) or needing no change (why). It was checked against the code on `origin/main` first. INTEGRATION is "INT", TECHNICAL is "TECH".

- **#540** (#509) D1, D2, D3: TECH §14, new "The harness's contents writes", and the exception in "The harness's GitHub reads". One stale-read case in which the driver doesn't follow D2 is bug #553.
- **#543** (#529) D1, D2, D4, D5, D6: TECH §6.4 "Build wait". D3: TECH §10, the paragraph on additive changes. D7, D8: TECH §11 `host check`. D9: TECH §6.4 and the §10 `hosts` row.
- **#545** (#524) D1 to D7, D9: TECH §6.2, the list under "Profile changes"; D1 also replaces "logs a decision". D8 (conflict): settled by PRODUCT FR-12 AC5 ("takes effect when the process that reads it restarts") and the precedence rule, so TECH §13 has a row that classes `stages.<stage>.command` and `.contract` as `both`, and "Takes effect" says what the server reads of each. The guard table and its test now need no exception, and D14 of the 0.5.0 plan says it is folded. `ProjectConfig`'s list in §6.2 gains the switch.
- **#548** (#479) D1, D2, D3, D8: TECH §7.2 "Agent flags". D4: INT §12.4 "Agent flags". D5, D6, D7: INT §3.5 "Argument check". D9 (owner ruling): INT §3.5 and TECH §7.2.
- **#551** (#477) D1, D2, D3, D4: TECH §6.1 "Project scoping". D5 to D9: TECH §11 "Project remove". D10 (open): TECH §6.2, last paragraph. D11 (open): no change; it is a missing behaviour, tracked as bug #550.
- **#556** (#525) D1 to D7, D10: TECH §11 "Project reload". D8: no change; the changelog section is released as `## 0.5.0`. D9: TECH §6.4 "Capable-host wait" and the §10 `stage_runs` row.
- **#558** (#498) D1: INT §8.3 `ReviewRecord`. D2, D3: INT §6.6. D4, D6: covered by the C26 row in INT §11 and "C1 to C28" in TECH §14 (#539, #581). D5: no change; the fake's URL form is a test detail.
- **#560** (#530) D1 to D6, D8: TECH §6.3 "Upgrades"; D1 also the §10 `decisions` and `workflow_moves` rows; D8 also gives "The decision log" its second refusal action. D7: answered by #531 D8, TECH §14.
- **#562** (#532) D1, D2, D3: TECH §6.5 "Raised daily limit". The history files of D3 are test data and need no spec text. D4, D5: TECH §10, the board's project line. D6: TECH §11 "Project reload". D7: answered by #531; the corpus replay in TECH §14 covers it.
- **#565** (#564) D1, D2: covered by PRODUCT FR-6 AC2 and AC6. D3: covered by TECH §8.2 rule 5, PRODUCT FR-10 AC2 and the §6 diagram. D4: no change; INT §4.2 already lists every unresolved finding, and the record's shape is unchanged. D5: PRODUCT FR-7 AC2. D6: no change; prompt wording, and the prompt has it. D7: TECH §6.3 "Workflow code changes". D8: covered by PRODUCT D50 and TECH §13; TECH §6.2's settings list gains `address_threshold`.
- **#567** (#531) D1 to D5, D11, D12: TECH §14 "History corpus", with D2's limit while the changelog starts with `## Unreleased`. D6: TECH §14 "Release step". D7, D9, D13: TECH §14 "Upgrade test". D8: the same, and both tier 1 lists. D10: TECH §6.3 "Upgrades", the event.
- **#569** (#533) D1: no change; how that PR was split. D2: covered by PRODUCT FR-16 AC4; TECH §6.5 says the deployment's `[limits]` wakes nothing, and D7 and T6 of the 0.5.0 plan drop it. D3: `docs/RELEASING.md` step 1. D4: TECH §6.3 "Upgrades". D5: covered; INT §9.8 cites the guide by heading. D6: folded with #548 D9. D7: TECH §14 "History corpus" and "Release step".
- **#586** (#539) D1: no change; how that PR was split. D2, D3: covered by INT §8.3. D4, D7, D9, D17: covered by TECH §8.4. D5: covered by TECH §8.4 rule 1. D6: covered by PRODUCT FR-6 AC6, AC10 and TECH §8.4. D8: covered by TECH §10. D10: `checking` was covered; the `merging` stage is added to TECH §8.4 "Stages". D11: TECH §8.4, a line on old decision logs. D12, D15: covered by INT §11. D13: covered by TECH §14 tier 3, which gains the commit status and the check-run check. D14 (open): TECH §16 Q12. D16: covered by INT §5.2.
- **#588** (#571) D1 and its comment: TECH §14 "Run directory and kept logs".
- **#590** (#576) D1, D2: no change; the specs don't describe this repository's issue-label workflow, and `.github/workflows/wf-issue-status.yml` states both rules where they apply.
- **#591** (#547) D1 and its comment: TECH §6.5 "Time limit", limited to the SIGTERM call.
- **#598** (#581) D1, D2, D4: covered by INT §8.3 and §9.7. D3: covered; the case of another failed job is added to INT §9.7. D5: INT §9.7 table. D6: covered by INT §9.1. D7: covered by INT §9.1, which gains the release gate's part. D8: covered by TECH §8.4 and §13; turning reruns off is in INT §9.1. D9, D12, D13, D14: covered by TECH §8.4, §9 and §10. D10: covered by TECH §8.4 and INT §9.7; its limit is in INT §9.7 "Limits of the rerun". D11: no change; the numbers are as decided. D15 (open): INT §9.7 "Limits of the rerun". D16 (open): INT §9.7 and §14 IQ7. D17: covered by the C28 row. D18: covered by PRODUCT FR-6 AC11 and D52. D19: INT §6.5. D20: covered by TECH §8.4 "A moved head", which gains the fork and lag limits. D21: covered by TECH §8.4 and INT §9.7; its limit is in "Limits of the rerun". D22: covered by INT §6.5.

GETTING-STARTED's "Changing the profile" names the two server-read parts of the stage keys (#545 D8).

## Steps

- [x] Edit the specs, the 0.5.0 plan and GETTING-STARTED
- [x] Drop the §13 exceptions from the `profileEffects` guard table and its test
- [x] Verify

## Acceptance criteria

Every decision in the listed issues is reflected in the specs, marked as covered, or listed as a question for the owner. No sentence elsewhere in the specs or `docs/GETTING-STARTED.md` contradicts a folded rule. `wf.py verify --plan` passes.

## Decisions

None.

## Verification

`wf.py verify --plan`. `TestFR12AC5_ProfileEffectsMatchTheSpec` reads §13 and fails if the table, the paragraph and the code's classes disagree.

## Risks and open questions

None for the owner. The open limits that the sources recorded are in TECH Q12 and INT IQ7.

## Outcome

Review round 1 (PR #606): R1, R2 and R3 were valid and led to spec changes (TECH §6.3, §14 and §13). None was pushed back.

Done as in Approach. All 17 source issues are fully folded. No code or spec mismatch was found beyond the two bugs already filed: #553 (a stale read in the test driver's contents write) and #550 (a stuck tracker cursor with no owner notice).
