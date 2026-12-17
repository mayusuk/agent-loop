# Work plan: Live §11.2 step 10 in the release gate

**Issue:** [#430](https://github.com/mayusuk/agent-loop/issues/430) (feature)
**Branch:** `issue/430-live-11-2-step-10-in-the-release-gate`
**Base:** `origin/mint-0.3.0` (the 0.3.0 integration branch, owner decision; merged after branching from `origin/main @ fd8348e`)
**Status:** Done, except the live run (pending the owner)

## Summary

The release gate now runs §11.2 step 10 live with the real `agent-loop-claude mint` on `agent-loop-e2e-project`: the owner mints, the proposal is checked, the owner merges it, and materialise creates the items. The gate no longer accepts any skipped test (`AllowedSkip` is gone), as real-mint plan D8 asks.

## Context

- Real-mint plan `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`, T6 and D8 (the gate runs the live mint with real Claude).
- PRODUCT-SPEC §11.2 step 10; TECHNICAL-SPEC §14 (tiers, "a skipped test fails its tier, except §11.2 step 10").
- The fake run `TestScenario11_2_Step10_MintMaterialiseAndFix` (`internal/workflows/scenario_v02_test.go`) and the live harnesses in `cmd/agent-loop` (`scenario_live_test.go`, `real_delivery_live_test.go`).
- `internal/releasegate`: tiers and runs (`run.go`), the run profile (`runconfig.go`), the tier-4 sub-tiers (`--tiers 4local|4docker`) and `Merge`.

## Approach

- `TestScenario11_2_Live_Step10` (`cmd/agent-loop/scenario_live_step10_test.go`) is its own top-level test, as 11.1 step 9 is, because it needs another repository and profile. It starts a worker with `agent`, calls the API's `Mint`, waits for the plan to reach `plan_proposed`, checks the proposal's files and that no task item exists, merges the proposal as the owner once `ci` lets it, waits for the plan to leave the board, and checks that every task in the merged `tasks.yaml` has exactly one ready item with its dependencies, that a tracking item exists, and that no task item ran a handler. Then it checks no credential is in a log or posted text, and closes the items it made.
- `TestScenario11_2_Live` keeps step 11 and loses the skipping subtest.
- `releasegate.Variant.Mint`: `[stages.mint]` runs the gate's `agent-loop-claude mint` with the local runner and the agent credential; `source_of_truth = [MintSpec]`; implement, review and address need capability `MintHoldCapability`, which no worker in the run has, so the created items wait instead of running Claude. `CheckMintProfile` is the one copy of the profile check, run by `writeConfig` and by the test.
- Tier 4 gets a third run, sub-tier `mint` (`--tiers 4mint`), after the two delivery runs; `Merge` needs it, and `release-gate.yml` runs it as job `tier4mint`.
- The e2e seed gets `MINT-SPEC.md`, a tiny spec.
- `AllowedSkip` is removed: any skip fails its run. Tests updated.
- Docs: `docs/LIVE-SCENARIO.md`, TECHNICAL-SPEC §14 (the skip exception, tier 4 row).

## Steps

- [x] Gate: `Variant.Mint`, `CheckMintProfile`, the tier-4 `mint` run and sub-tier, `Merge`, `--tiers 4mint`; drop `AllowedSkip`; tests.
- [x] The e2e seed's `MINT-SPEC.md`.
- [x] Live test `TestScenario11_2_Live_Step10`; `TestScenario11_2_Live` without the skip.
- [x] `release-gate.yml` job `tier4mint`.
- [x] Docs and TECHNICAL-SPEC §14.
- [ ] One live run of `--tiers 4mint`.

## Acceptance criteria

- Step 10 runs live, and the gate no longer accepts a skip.
- The release-gate tests that used `AllowedSkip` are updated and pass.
- One live gate run with step 10 passing, reported in the PR.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14, real-mint plan T6: step 10 runs in tier 4 (real Claude, e2e project) as a third run, sub-tier `mint` (`--tiers 4mint`, its own Actions job `tier4mint`), not in tier 3. Why: tier 3 runs only for a major release, so in tier 3 the 0.3.0 gate (minor) would never run the real mint D8 asks for; tier 4 is the real-Claude tier on the e2e project the issue names.
- **D2** [gap] Real-mint plan T6: the live test is its own top-level test, `TestScenario11_2_Live_Step10`, not the subtest `TestScenario11_2_Live/Step10_MintAndMaterialise`. Why: it needs the e2e project and a profile with a real mint stage, as 11.1 step 9 needs its own profile and is `TestScenario11_1_Live_Step9`.
- **D3** [ambiguity] PRODUCT-SPEC §11.2 step 10: the live step covers mint, the proposal, nothing created before the merge, the owner's merge and materialise creating every task once as ready, with its dependencies, and a tracking item. Item E's escalation, the worker kill during materialise, the items running and the invalid second proposal and its fix stay proven by the fake run only. Why: the issue asks for mint, merge and materialise; each extra part would cost more real-Claude runs and hours per gate.
- **D4** [gap] Real-mint plan T6: the step-10 profile makes implement, review and address need capability `mint-hold`, which no worker in the run has, so the materialised items wait (`capable_host`) and never start a Claude run; the test closes them at the end. Why: the step checks materialise, and running the items would cost a full delivery.
- **D5** [gap] Real-mint plan T6: the source of truth is `MINT-SPEC.md` in the e2e seed, a two-feature spec adding `lines` and `chars` commands to the seed, so the mint is small. Why: the plan asks for a tiny spec the test controls; the gate's reset keeps the seed on `main`.
- **D6** [gap] TECHNICAL-SPEC §14: the gate accepts no skipped test at all (D8); a skip fails its run and is not retried.
- **D7** [gap] TECHNICAL-SPEC §14: tier 4's step-10 run (`4mint`) is reset and run once more when it fails, as every §11.2 run in tier 3 is (`Run.Retry`); it passes if the retry passes and the report keeps both attempts; a skip is not retried. The delivery runs keep their per-issue retry inside the test and are not retried as a whole. The `tier4mint` job's time limit is 200 minutes, to fit two 90-minute attempts. Why: §14 retries every §11.2 run, and moving step 10 to tier 4 (D1) should not drop that; a real-Claude mint can fail once for a reason a retry clears (review R1, coordinator ruling per §14).

## Verification

- `$WF verify`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- One live run: `release-gate run --tiers 4mint` on this branch, after no other gate is running.

## Risks and open questions

- Real Claude may write a task list that fails its self-check; the step then fails with `mint_escalated` and the reason.
- A live run must not overlap the other session's gate (they share the gate repositories).

## Outcome

- The gate runs §11.2 step 10 as tier 4's third run, `real mint, 11.2 step 10` (sub-tier `mint`, `--tiers 4mint`, Actions job `tier4mint`), with `Variant.Mint` and `CheckMintProfile`; `Merge` needs the mint run; every tier-4 run after the first starts from a reset (was: every delivery run). `AllowedSkip` is gone: any skip fails its run.
- `TestScenario11_2_Live_Step10` (`cmd/agent-loop/scenario_live_step10_test.go`) is the live step; `TestScenario11_2_Live` is step 11 only.
- The e2e seed has `MINT-SPEC.md`. Docs: `docs/LIVE-SCENARIO.md`, `docs/RELEASING.md`, TECHNICAL-SPEC §14.
- Deviation: the live run was not done. Auto mode refused the agent's use of the gate's secrets file and the owner's `gh` token, so the owner runs it once (command in the PR) before merging.
- Review round 1 (PR #460): every finding led to a change, none pushed back. R1: a failed step-10 run is reset and run once more (D7, `Run.Retry`, `tier4mint` 200 minutes, TECHNICAL-SPEC §14). R2: real-mint plan T6 updated to D1, D2. R3: `CheckMintProfile` and `mintStages` refusal tests. R4: tier-4 subset reset tests. R5: D5 names `lines` and `chars`. R6: a timed-out proposal merge reports the last merge error.
