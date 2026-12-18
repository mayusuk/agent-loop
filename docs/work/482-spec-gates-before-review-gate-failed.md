# Work plan: Spec: gates before review, gate_failed address runs and connectors

**Issue:** [#482](https://github.com/mayusuk/agent-loop/issues/482) (feature)
**Branch:** `issue/482-spec-gates-before-review-gate-failed`
**Base:** `origin/main @ 9c3695c` (checked before branching)
**Status:** Done

## Summary

The specs now say that a change is reviewed only when its required gates pass, and that a failed gate goes back to the coder in a gate fix (an address run in `gate_failed` mode) within `max_gate_fixes`, instead of escalating. Items wait for gates in a new state, `checking`; the coder reads failures through read-only build-system connectors; contract 1.1 adds the mode. Spec and docs text only; the code is T2–T8 of the plan.

## Context

- Plan `docs/plans/2026-12-17-gates-before-review-and-coder-gate-fixes.md` (on the plan branch, PR #491), task T1, Decisions D1–D12; tracking #481; owner decisions in #478.
- Today: PRODUCT-SPEC FR-7 AC6 and TECHNICAL-SPEC §8.1 cause 5 escalate a failed gate at merge (D17); review runs alongside CI; the §6 diagram goes straight from `implementing` / `addressing` to `in_review`.
- Address modes and the contract: INTEGRATION-SPEC §2, §4.2, §5.2; status records §6.5; `CodeHost.Gates` §8.3; GitHub gates §9.7; conformance §11; starter handlers §12.4; profile §13. Configuration: TECHNICAL-SPEC §13. Credentials: TECHNICAL-SPEC §7.3.

## Approach

- PRODUCT-SPEC: §5 (Gate, new Gate fix), §6 summary, diagram and state lists (`checking`), FR-4 AC3, FR-5 AC8 (new), FR-6 AC10 and AC11 (new), FR-7 AC6 and AC10, FR-10 AC2, FR-16 AC1, D17 amendment, new D48 recording the owner's #478 decisions with the plan's D-numbers.
- TECHNICAL-SPEC: §6.5 (gate wait), §7.2 (connector egress), §7.3 (connectors), §8.1 causes 2, 5, 6, §8.2 rules 3, 4 and the order of checks, new §8.4 (the `checking` rules), §10 (gate-fix count), §13 (`max_gate_fixes`, `connectors.*`).
- INTEGRATION-SPEC: new I17, §2 (contract 1.1), §4.2 (`gate_failed`, `failed_gates`), §5.2 (address `done` in `gate_failed` mode), §6.5 (`gate_fix` event, `base_gate_failed`), §8.3 (`GateResult` fields, base-tip reads), §9.7 (GitHub mapping, gates must run on push), §11 (C25), §12.4 (starter handler's gate fix and review rules), §13.
- GETTING-STARTED §6: the escalation rows and the `checking` wait.

## Steps

- [x] PRODUCT-SPEC changes.
- [x] TECHNICAL-SPEC changes.
- [x] INTEGRATION-SPEC changes.
- [x] GETTING-STARTED §6.

## Acceptance criteria

- Every spec section listed in the issue is updated, and the three specs agree with each other on states, reasons, fields and keys.
- The §6 diagram has `checking` with edges from `implementing`, `addressing` and `merging` (head moved), to `in_review`, `addressing` (`gate_failed`) and `escalated` (`base_gate_failed`, `gate_failed`, time limit).
- The spec's decision lists cite this plan's D1–D12 and #478.
- `sh scripts/validate-plans.sh` passes.

## Decisions

- **D1** [ambiguity] PRODUCT-SPEC §13, INTEGRATION-SPEC §1.1: the owner's #478 decisions are recorded as a new product decision D48 (citing plan D1–D12) and a new integration decision I17 (pointers, not logs), and D17 gets an amendment note. Why: the plan's decisions change product behaviour, which the product spec's decision list owns.
- **D2** [gap] TECHNICAL-SPEC §8.2, PRODUCT-SPEC FR-6 AC10: for a review, the round-allowance check runs before the item enters `checking`, and the daily-limit check when `checking` ends. Why: the loop shouldn't wait on CI for a review it will refuse, and a day boundary can pass during the wait.
- **D3** [gap] INTEGRATION-SPEC §6.5: a `gate_fix` record carries `attempt` and the failed gates' names in `gates`; `gate_failed` and `base_gate_failed` escalations name the gates, and `gate_failed` carries the attempt count. Why: the plan named only `attempt`; the owner's comment and the escalation need the gate names.
- **D4** [gap] INTEGRATION-SPEC §8.3, §4.2: `GateResult` also gets `Conclusion` (the code host's own word, such as `failure` or `timed_out`), which the plan's D7 input needs but its field list left out.
- **D5** [gap] INTEGRATION-SPEC §9.7: for a GitHub Actions check run, `RunRef` is the check run ID, which is the job ID that `gh run view --job <id> --log-failed` reads; `URL` is `details_url`, else `html_url`. Why: plan D7 said "its ID"; this names which and how the coder uses it.
- **D6** [gap] INTEGRATION-SPEC §11: the new conformance case is C25 (gate fields, and `Gates` on the base tip).
- **D7** [gap] TECHNICAL-SPEC §13: `connectors.<name>.hint` is one line of at most 200 characters, and `build_systems` must be non-empty. Why: it goes into the prompt; plan D9 left its limits open.
- **D8** [gap] PRODUCT-SPEC §6: the diagram gets `merging --> checking` for a conflict-free base update (D41), which isn't an agent run and so doesn't pass through `addressing`.
- **D9** [gap] INTEGRATION-SPEC §5.2: a `gate_failed` `done` must have empty `replies` and `manual_replies` and a head different from the input head, else `failed`.
- **D10** [gap] GETTING-STARTED §6: removing `needs-owner` after a `gate_failed` escalation re-checks the gates and gives the coder `max_gate_fixes` more tries (plan D2 in the owner's words).
- **D11** [open] PRODUCT-SPEC §11: the end-to-end acceptance scenario has no gate-fix step. T5's fake scenario test (the Focus#18 shape) covers it; a §11 step can be added when the release is chosen.
- **D12** [open] TECHNICAL-SPEC §15: no release-mapping row yet, since the release for this plan isn't chosen.

## Verification

- `sh scripts/validate-plans.sh`; the repository's standard checks (docs only).
- Grepped the specs for every `in_review` transition and review start, so each now goes through `checking`.

## Risks and open questions

- The §6 mermaid diagram isn't rendered by any check; reviewed by reading.

## Outcome

Done as planned. All four documents are updated; the plan's D1–D12 are cited through product D48, integration I17 and inline "plan Dn" references. No deviations from the approach. D11 and D12 are left open for the release. The branch's first commit holds the empty work-plan stub because a write failed; the filled plan follows in its own commit.
