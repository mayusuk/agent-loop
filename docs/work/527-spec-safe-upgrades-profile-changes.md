# Work plan: Spec: safe upgrades, profile changes, project scoping and agent flags

**Issue:** [#527](https://github.com/mayusuk/agent-loop/issues/527) (feature)
**Branch:** `issue/527-spec-safe-upgrades-profile-changes`
**Base:** `origin/main @ 99c0c44` (checked before branching)
**Status:** Draft

## Summary

One docs-only change, as the owner asked (2026-12-20), that does two things. It writes the 0.5.0 plan's spec changes: the rulings in #523 (when a profile change takes effect) and the decisions in #534 (D1 to D13), which cover safe upgrades, project scoping and agent flags. It also folds every open spec follow-up into the specs: #528's list (#349, #384, #396, #405, #490, #492, #494, #496, #499, #501, #503, #505, #507), plus #394, which is closed without folding because its PR #395 was closed without merging. This PR closes #527, #528, #523, #534 and those follow-ups. #521 is left open: its plan (PR #522, container environments) is 0.6.0 and isn't merged.

## Context

- Plan: `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md` (PR #535), tasks T1 (#527) and T2 (#528).
- The earlier fold work plans (`docs/work/464-*.md` to `468-*.md`) are the model. Each follow-up entry is written where it belongs, marked as already covered, or recorded as an open question.
- The specs already hold most of the gates-before-review decisions, because #482 wrote the spec first. The release-gate work also kept TECHNICAL-SPEC §14 current, which covers most of #396 and #405.

## Approach

Where each entry goes (P = PRODUCT-SPEC, T = TECHNICAL-SPEC, I = INTEGRATION-SPEC):

**0.5.0 plan (#523, #534):**
- #523 D-a to D-c, and #534 D13: P FR-12 new AC5 and decision D49. T §6.2 (`config` signal), T §6.4 capable-host paragraph reworded, T §13 gets a "Takes effect" column, T §11 `project reload`.
- #534 D1, D2: P FR-12 AC5, P D49, T §6.3 "Workflow code changes" ("Upgrades").
- D3: P FR-11 AC1 and AC4, T §6.4, T §10, T §11 `host check`.
- D4 to D6: T §14 ("Upgrade compatibility" and the tier 1 row).
- D7: P FR-16 AC4, T §6.5.
- D8: P FR-11 AC1, T §10, T §11.
- D9: P FR-15 AC3, T §6.1, T §11 (`project remove`, `server start`).
- D10 to D12: T §7.2 ("Agent flags"), I §3.5 (`check-args`), I §12.4.

**Follow-ups (#528):**
- **#349** D1 [open]: I §14 IQ5.
- **#384** D2: covered (I §9.7). D1: I §9.7 now says what the adapter does (every 409 is `HeadMoved`), and I §14 IQ6 keeps the question open.
- **#394**: not folded. PR #395 was closed without merging, so its body says to close it.
- **#396** D1 to D9: covered (T §14 "Retries", "Release kind", "Live test clock", and T §15). D10: T §14 tier 3 row (the 7-minute and 2-minute margins). D11 [open]: T §16 Q9.
- **#405** D1 to D3 and D5: covered (T §14 "Resets", "Run directory and kept logs", "Real delivery", and the reset paragraph). D4 [open]: T §16 Q10. D6: T §14 "Real delivery" (the seed's own CI passes).
- **#490** D1 to D12: covered (P D48, FR-6 AC10 and AC11; T §7.3, §8.2, §8.4, §10; I §4.2, §8.3, I17).
- **#492** D1 to D9: covered (P D48, I17, T §8.2, I §6.5, I §8.3, I §9.7, I §11 C25, T §13, P §6 diagram, I §5.2). D10: covered (GETTING-STARTED's escalation table). D11 [open]: T §16 Q11, the open §11 step for gate fixes. D12: T §15 gets a "Numbered releases" note.
- **#494** D1: I §9.7. D2, D3: I §11 note under the table.
- **#496** D1: I §4.2. D2: no spec text, since I §2 already makes 1.1 supported. D3: covered (I §5.2). D4: I §6.5. D5: I §12.4.
- **#499** D1 to D7: T §8.4. D8: T §6.3. D9: covered (I §6.5). D10: replaced by #507 D3 (T §14).
- **#501** D1 to D6: T §8.4. D7: I §2. D8: I §6.5.
- **#503** D1: covered (I §12.4). D2, D3, D5: I §12.4. D4: I §5.2.
- **#505** D1, D3: T §13. D2: covered. D4, D5, D7: T §7.3. D6: I §12.4.
- **#507** D1: I §12.2 step 6. D2 to D5: T §14 (tier 3 row and the `--tiers` text).

## Steps

- [ ] TECHNICAL-SPEC: §6.1 to §6.5, §7.2, §7.3, §8.4, §10, §11, §13, §14, §15, §16
- [ ] INTEGRATION-SPEC: §2, §3.5, §4.2, §5.2, §6.5, §9.7, §11, §12.2, §12.4, §14
- [ ] PRODUCT-SPEC: FR-11, FR-12, FR-15, FR-16, decision D49
- [ ] Verify, and close #394 with a comment

## Acceptance criteria

- Every decision D1 to D13 (#534) and #523 D-a to D-c appears in the spec section it cites, with its issue or plan reference.
- TECHNICAL-SPEC §13's key table has a "takes effect" value (server restart or reload, or worker restart) for every key.
- TECHNICAL-SPEC §14 names `TestLiveTemporal_Upgrade` in tier 1 and the corpus path.
- Each listed follow-up's decisions are in the cited spec section, or this plan says why one is dropped.
- #507 D4's open point (no PRODUCT-SPEC §11 step for gate fixes) is recorded as open (TECHNICAL-SPEC §16 Q11).
- `sh scripts/validate-plans.sh` and the doc tests pass.

## Decisions

None.

## Verification

`wf.py verify --plan`, which runs gofmt, vet, build, plans and tests (the tests run the doc tests that read the specs and guides).

## Risks and open questions

None: every entry is an owner decision, a ruling recorded in the 0.5.0 plan, or describes merged code.

## Outcome

_Filled in before shipping._
