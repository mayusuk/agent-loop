# Work plan: Spec: safe upgrades, profile changes, project scoping and agent flags

**Issue:** [#527](https://github.com/mayusuk/agent-loop/issues/527) (feature)
**Branch:** `issue/527-spec-safe-upgrades-profile-changes`
**Base:** `origin/main @ 99c0c44` (checked before branching)
**Status:** Done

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

- [x] TECHNICAL-SPEC: §6.1 to §6.5, §7.2, §7.3, §8.4, §10, §11, §13, §14, §15, §16
- [x] INTEGRATION-SPEC: §2, §3.5, §4.2, §5.2, §6.5, §9.7, §11, §12.2, §12.4, §14
- [x] PRODUCT-SPEC: FR-11, FR-12, FR-15, FR-16, decision D49
- [x] Verify, and close #394 with a comment

## Acceptance criteria

- Every decision D1 to D13 (#534) and #523 D-a to D-c appears in the spec section it cites, with its issue or plan reference.
- TECHNICAL-SPEC §13's key table has a "takes effect" value (server restart or reload, or worker restart) for every key.
- TECHNICAL-SPEC §14 names `TestLiveTemporal_Upgrade` in tier 1 and the corpus path.
- Each listed follow-up's decisions are in the cited spec section, or this plan says why one is dropped.
- #507 D4's open point (no PRODUCT-SPEC §11 step for gate fixes) is recorded as open (TECHNICAL-SPEC §16 Q11).
- `sh scripts/validate-plans.sh` and the doc tests pass.

## Decisions

- **D1** [ambiguity] PRODUCT-SPEC FR-16 AC4, TECHNICAL-SPEC §6.5 (0.5.0 plan D7, T6 #532): only a `config` signal that raises the project's `limits.daily_agent_runs` or `limits.daily_spend` wakes items waiting for the daily limit. The deployment's `[limits]` holds only `agent_runs`, the deployment-wide concurrent slots (§13), so a deployment `limits` signal never changes the daily limit. Plan D7 and T6's second acceptance criterion read as if it could. Why: the daily limit is a per-project profile setting.
- **D2** [gap] TECHNICAL-SPEC §10 (0.5.0 plan D8): the board's project line shows `config <hash> applied <RFC 3339 UTC time>`. The hash is the first 12 hex digits of the SHA-256 of the `ProjectConfig` the server sent, and the time is when the workflow took it, both from the workflow's state query. Why: the plan said "a short hash" without a format, and the state query already carries the config.
- **D3** [gap] TECHNICAL-SPEC §11 (0.5.0 plan D9): `agent-loop project remove` asks before it stops anything, stops the project's project, item, mint and plan workflows, removes its deployment-config entry, and never writes to the tracker or repository. Adding the project again adopts its items as after a restart. Why: it ends running work, and the plan didn't say what happens to the tracker.
- **D4** [gap] TECHNICAL-SPEC §11 (0.5.0 plan D3): `host check` exits 1 when a workflow is pinned to a build that no healthy host runs. Why: it is a check, and the plan only said it lists them.
- **D5** [gap] TECHNICAL-SPEC §6.4 (0.5.0 plan D3): the `build <id>` wait replaces every other wait on the row, the slot and capable-host waits included. Why: nothing else can move the workflow until its build runs or it is moved.
- **D6** [gap] TECHNICAL-SPEC §13 (#523): besides `server` and `worker`, a third "Takes effect" value, `both`, covers `types` and `source_of_truth`, which both processes read. `stages.<stage>.*` is split by sub-key. Keys the table doesn't list (`tracker.*`, `code_host.*`, `release_apps`, a stage's `command`, `runner` and `contract`) are `worker`. Why: #523's list didn't name these keys, and its "mint enabled" setting depends on both.
- **D7** [gap] TECHNICAL-SPEC §15 (#482 D12): a "Numbered releases" note under the milestone table lists what 0.3.0, 0.4.0 and 0.5.0 ship. Why: the milestone rows can't hold releases between milestones, and #482 D12 asked for a release-mapping entry.
- **D8** [gap] INTEGRATION-SPEC §3.5 (0.5.0 plan D11): `check-args` gets the stage's name and the stage's `command` after `command[1]`. It runs as `init --check` runs. `project validate` reports a refusal as the error `stage_args_refused` on the stage's `command`. Why: the plan named the hook but not its arguments or the error code.
- **D9** [gap] INTEGRATION-SPEC §3.5: `project validate` doesn't run `check-args` for a docker stage, because the stage's program is in its image, as validate already skips looking up a docker stage's command (TECHNICAL-SPEC §11). The handler checks the flags again when the run starts. Why: running the host's copy could check a different version.
- **D10** [gap] INTEGRATION-SPEC §12.4 (#487 D5): the example profile in §12.4 now shows an address stage and contract `1.1` on every stage, matching the handlers' README. Why: the spec still showed 1.0 after 0.4.0 changed the README.

## Verification

`wf.py verify --plan`, which runs gofmt, vet, build, plans and tests (the tests run the doc tests that read the specs and guides).

## Risks and open questions

None: every entry is an owner decision, a ruling recorded in the 0.5.0 plan, or describes merged code.

## Outcome

Done as in Approach, in one PR as the owner asked. Every entry of #523, #534 and the thirteen follow-ups in #528 is written, marked covered, or recorded as an open question: TECHNICAL-SPEC §16 Q9 to Q11 and INTEGRATION-SPEC §14 IQ5 and IQ6. #394 is closed without folding, because PR #395 was closed without merging. #521 stays open for 0.6.0.

Deviations: the 0.5.0 plan's D7, and T6's (#532) second acceptance criterion, wrongly include the deployment's `[limits]`, which hold only concurrent slots (D1). T6's text should drop that criterion. The specs say what D1 says.
