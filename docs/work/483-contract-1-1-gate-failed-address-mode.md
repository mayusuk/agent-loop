# Work plan: Contract 1.1: gate_failed address mode and failed_gates

**Issue:** [#483](https://github.com/mayusuk/agent-loop/issues/483) (feature)
**Branch:** `issue/483-contract-1-1-gate-failed-address-mode`
**Base:** `origin/main @ 11bcfc6` (checked before branching)
**Status:** Done

## Summary

Raises the contract to 1.1 (INTEGRATION-SPEC §2): the new address mode `gate_failed` with its `failed_gates` input, the `gate_fix` status event with `attempt` and `gates`, and the `base_gate_failed` reason. The schemas, the Go types and result validation change; nothing in the core sends `gate_failed` yet (T5, #486).

## Context

- INTEGRATION-SPEC §2 (1.1 bullet), §4.2 (`failed_gates`, I17), §5.2 (gate_failed result rule), §6.5 (`gate_fix`, `attempt`, `gates`, `base_gate_failed`).
- Plan `docs/plans/2026-12-17-gates-before-review-and-coder-gate-fixes.md` T2.
- `contract/` imports only the standard library; handlers import only `contract/...`.
- `contract.Version`/`Minor` feed `CheckVersion` (used by `project validate` and result validation) and the input's `contract_version`.

## Approach

- `contract/version.go`: `Version = "1.1"`, `Minor = 1`.
- `contract/input.go`: `ModeGateFailed`, `FailedGate` (`name`, `conclusion`, `url`, `build_system`, `run_ref`, `hint`), `AddressInput.FailedGates` (`omitempty`).
- `contract/v1/input.schema.json`: mode enum gains `gate_failed`; `failed_gates` array (minItems 1) required in `gate_failed` mode and forbidden otherwise.
- `contract/validate.go` `checkAddress`: in `gate_failed` mode, no replies and the head must move (§5.2).
- `contract/marker.go` + `records.schema.json`: `EventGateFix`, `ReasonBaseGateFailed`, `Record.Attempt`, `Record.Gates`; `gate_fix` requires `attempt` ≥ 1 and a non-empty `gates`.
- Tests: schema accept/reject, round-trip, result rule, version checks moved from 1.1 to 1.2 as the first unsupported minor, `project validate` accepts 1.1.

## Steps

- [x] Contract 1.1: version, `gate_failed` input and schema, result rule.
- [x] Records: `gate_fix` event, `attempt`, `gates`, `base_gate_failed`.
- [x] `project validate` accepts `contract = "1.1"`.
- [x] The starter handlers keep declaring contract 1.0 until T6 (D5).

## Acceptance criteria

- The input schema accepts a `gate_failed` address input with `failed_gates`, and rejects one with `failed_gates` in another mode or with an empty list.
- A profile stage with `contract = "1.1"` passes `project validate`; `1.0` still passes.
- A `status` record with `event: "gate_fix"` and `attempt` validates against `records.schema.json`.
- Existing contract tests pass unchanged.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §4.2: In a `failed_gates` entry, `name`, `conclusion`, `url` and `build_system` are always present; `name` and `conclusion` are non-empty, while `url` and `build_system` may be empty strings. `run_ref` and `hint` are left out when empty. Why: §4.2 says only that `run_ref` and `hint` may be empty, and a commit status can have no `target_url` (#484), so a required non-empty `url` would make the core send an input its own schema rejects.
- **D2** [ambiguity] T2 acceptance "Existing contract tests pass unchanged": three version tests named contract 1.1 as the first unsupported minor; they now use 1.2, and 1.1 is accepted. Read the criterion as "no behaviour a 1.0 handler relies on changes", since raising the core to 1.1 makes 1.1 supported by definition (§2).
- **D3** [gap] Plan T2: The §5.2 `gate_failed` result rule (no replies, `head` must differ from the input head) is enforced here, in `contract.ValidateResult`, with the rest of the result rules, although T2's text lists only the input and records. Why: it is a contract rule like the `base_update` one beside it, and T5 needs it in place.
- **D4** [gap] INTEGRATION-SPEC §6.5: `records.schema.json` requires `attempt` (≥ 1) and a non-empty `gates` on a `gate_fix` record, and allows both (optional) on any other status record, so `gate_failed` and `base_gate_failed` escalations can carry them. Every entry in `gates` is a non-empty string. Why: §6.5 says what the records carry but not which fields are required.
- **D5** [gap] INTEGRATION-SPEC §2, I12.4: The starter handlers get their own contract version, `run.Version` (still `1.0`), used for `agent-loop-claude version`, the results they write, and a result `ValidateResult` replaced. Before, they used `contract.Version`, so raising the core to 1.1 would have made `agent-loop-claude` claim 1.1, and so be sent `gate_failed` inputs, before it can handle them. T6 (#487) raises `run.Version` to 1.1. Why: the spec says a handler declares the version it was written for, which can be older than the core's.

## Verification

Repository checks only.

## Risks and open questions

Raising `contract.Version` changes the `contract_version` every handler sees in its input (1.0 → 1.1). §2 says handlers accept any 1.x input, and the shipped handlers use `ParseInput`, which checks the major only.

## Outcome

- The core speaks contract 1.1: `ModeGateFailed`, `FailedGate` and `AddressInput.FailedGates`; the input schema requires `failed_gates` (non-empty) in `gate_failed` mode and forbids it elsewhere; `ValidateResult` enforces the §5.2 gate fix rule; `EventGateFix`, `ReasonBaseGateFailed`, `Record.Attempt` and `Record.Gates` with schema rules. `project validate` accepts `contract = "1.1"` and rejects 1.2.
- Deviation: the starter handlers now carry their own contract version (D5), so they stay on 1.0 until T6. Two runner tests that hard-coded `AGENT_LOOP_CONTRACT=1.0` now expect `contract.Version`, which is what §3 says the variable holds.
- Nothing in the core sends `gate_failed` or posts `gate_fix` yet; that is T5 (#486). The changelog entry is left to T8 (#489).
