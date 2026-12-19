# Work plan: Docs, changelog and a live check

**Issue:** [#489](https://github.com/mayusuk/agent-loop/issues/489) (feature)
**Branch:** `issue/489-docs-changelog-and-a-live-check`
**Base:** `origin/main @ 1f15e3f` (checked before branching)
**Status:** In progress

## Summary

Finish the gates-before-review plan for 0.4.0: profiles written by `agent-loop init` and the release gate declare contract 1.1, so gate fixes are on; the live scenario's gate hold works with `checking`; a short live test shows an item go through `checking`, a `gate_failed` address run and a green review on `agent-loop-sandbox`, and it runs once; the CHANGELOG and guide describe what shipped.

## Context

- Plan T8; #485 D10 (the live scenario's holds now stop items in `checking`); #487 D5 (0.4.0, handlers on 1.1); #488 (connectors).
- `cmd/agent-loop/init.go` and `internal/releasegate/runconfig.go` write `contract = "1.0"`: with 1.0 on `address`, a failed gate escalates instead of going to the coder (#486, plan D3).
- Tier 3 runs for major releases only (`docs/LIVE-SCENARIO.md`), and only tier 4 can run one sub-run (`--tiers 4local`).

## Approach

- `init` writes `contract.Version` (1.1) for its stages; the gate's scripted, Claude and mint stages and `StarterProfile`, and the e2e seed profile, declare 1.1.
- Live scenario: `hold` keeps a held item's gate pending only on a head that has been reviewed (set as its review's result is returned), so held items pass `checking`, get their review and wait at the merge check, as the in-process harness's `hold` does (#485).
- New `TestScenario_GateFix_Live`: one item whose first head's gate reads pending (the board shows `checking`), then fails; the scripted address run gets `gate_failed` naming the gate and pushes; the gate passes; one clean review; merge. Checks the `gate_fix` record and that no review ran on the failed head.
- Release gate: tier 3 gets the run `gate fix` (sub `gatefix`); `--tiers` accepts tier-3 sub-runs (`3gatefix`) as it does tier 4's.
- CHANGELOG 0.4.0 completed; GETTING-STARTED profile examples on 1.1; `docs/LIVE-SCENARIO.md` names the new run.
- Run `release-gate run --tiers 3gatefix` once against `agent-loop-sandbox` and record it in the PR.

## Steps

- [ ] `init` and the gate's profiles declare contract 1.1.
- [ ] Live scenario: hold at the merge check, not before the review.
- [ ] Gate fix live test and the tier-3 `gatefix` sub-run.
- [ ] CHANGELOG, guide and LIVE-SCENARIO docs.
- [ ] Run the gate fix live test once and record it.

## Acceptance criteria

- CHANGELOG describes `checking`, `gate_failed` runs, `max_gate_fixes`, `base_gate_failed`, contract 1.1 and connectors.
- One live run (with `AGENT_LOOP_LIVE=1`) shows an item go through `checking`, a `gate_failed` address run and a green review, with its links in the PR.
- GETTING-STARTED and the handlers README match the shipped behaviour.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §2, §12.4: `agent-loop init` writes `contract = "1.1"` (the core's `contract.Version`) for the stages it writes, which run the starter handler; an existing profile is kept as it is.
- **D2** [gap] TECHNICAL-SPEC §14: The release gate's profiles declare 1.1 on every handler stage (scripted, Claude, mint, the starter profile and the e2e seed), so the live tiers run with gate fixes on.
- **D3** [gap] PRODUCT-SPEC §11, #485 D10: The live scenario's `hold` makes the gate pending on a held item's reviewed head only, set when the review's result is handed back, so a held item waits at the merge check, not in `checking`.
- **D4** [gap] TECHNICAL-SPEC §14: The gate fix live test is its own tier-3 run, `gate fix` (`--tiers 3gatefix`), with the scripted profile and a short timeout. It isn't a PRODUCT-SPEC §11 step: the §11 step for gate fixes is still open in #492.
- **D5** [gap] TECHNICAL-SPEC §14: `--tiers` takes sub-runs of tier 3 (`3gatefix`) as it takes tier 4's; a subset is never a pass, as before.

## Verification

Repository checks; one live run of `TestScenario_GateFix_Live` through `release-gate run --tiers 3gatefix`. The full tier 3 (steps 1–9, §11.2) isn't run here: it runs for major releases, and its `hold` change is checked against the in-process harness's behaviour only.

## Risks and open questions

- The `hold` change in the live scenario isn't run live here (D3, Verification).

## Outcome

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._
