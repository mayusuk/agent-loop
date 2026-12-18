# Work plan: Send a failed gate back to the coder within max_gate_fixes

**Issue:** [#486](https://github.com/mayusuk/agent-loop/issues/486) (feature)
**Branch:** `issue/486-send-a-failed-gate-back-to-the-coder`
**Base:** `origin/main @ 20ba932` (checked before branching)
**Status:** Done

## Summary

A required gate that fails before a review now goes back to the coder as a `gate_failed` address run, up to `max_gate_fixes` (default 2) between owner resumes (TECHNICAL-SPEC §8.4 rules 2–4, PRODUCT-SPEC FR-5 AC8, FR-6 AC11). A gate that also fails on the base tip, a used-up allowance or a contract 1.0 address stage escalate instead.

## Context

- TECHNICAL-SPEC §8.4, §10, §13; INTEGRATION-SPEC §2, §4.2, §5.2, §6.5; plan T5 and plan decisions D2, D3, D5, D6, D8.
- Builds on #483 (contract 1.1 types), #484 (`GateResult` details) and #485 (`checking`, `GatesChecked`).

## Approach

- Profile: `max_gate_fixes` (1–10, default 2) in struct, schema, policy; `cmd/agent-loop/wire.go` sets `core.Policy.MaxGateFixes` and `NoGateFixes` (address stage contract below 1.1).
- Core (`gates.go`): on a failed read, rule 2 (`Base` results), rule 3 (allowance or contract 1.0), rule 4: count the fix, run `address` in `gate_failed` mode with `FailedGates`. The `gate_fix` record rides on `RunStage.Status` and is posted by the workflow after the daily-limit admission; a `DailyLimitReached` for the fix undoes the count. `addressDone` in `gate_failed` mode needs a moved head and returns to `checking` with the kept kind. `GateFixes` resets on every resume record (owner resume and leaving a pause) and is rebuilt by `CountGateFixes` from status records.
- Workflows: `CheckGates` passes gate details and reads the base tip's gates when one failed; `runStage` posts `RunStage.Status` after admission; `LoadItem` rebuilds the count; `writeInput` fills `failed_gates`; `PostStatus` writes `attempt` and says what happened in plain language.

## Steps

- [x] Profile `max_gate_fixes` and core rules 2–4, counting and resets.
- [x] Workflows: gate details and base tip, record after admission, rebuild, input, wiring, status text.
- [x] Fake-host scenario of the Focus#18 shape.

## Acceptance criteria

- A failed gate with fixes left and a 1.1 address stage starts a `gate_failed` address run whose input lists each failed gate's name, conclusion, URL, build system and run ref.
- After the run pushes and gates pass, the review that starts has the kind the item was waiting for, and `RoundsUsed` is unchanged.
- The third failure with the default limit escalates with `gate_failed`, naming the gate and the two attempts.
- A gate failing on the base tip too escalates with `base_gate_failed` without an address run; a pending or missing base result does not.
- A 1.0 address stage escalates with `gate_failed` and starts no address run.
- A `gate_failed` run that doesn't move the head is `failed` and retried per FR-18.
- After a worker restart the count is rebuilt from `gate_fix` records; after an owner resume it starts at zero.
- The daily limit is checked before each `gate_failed` run.
- A fake-host scenario test reproduces the Focus#18 shape: implement, gate fails, gate-fix run, gates pass, review clean, merge.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §8.4 rule 4: The `gate_fix` record is posted by the workflow once the gate fix is admitted (trust check and daily limit passed) and before the handler starts, carried on `RunStage.Status`. A fix the daily limit refuses posts nothing and isn't counted; the next read of the gates after the wait starts it again with the same number. Why: the rule orders "daily-limit check, then the record", and a record for a run that never ran would use up an attempt after a restart.
- **D2** [gap] TECHNICAL-SPEC §8.4, FR-18: A retry or crash rerun of a gate fix is the same gate fix: it posts no new record and isn't counted again. Why: `max_gate_fixes` counts gate fixes, and FR-18 retries are attempts of one run.
- **D3** [gap] TECHNICAL-SPEC §10, plan D2: The count also starts again when the item leaves a pause, since that posts a `resume` record too and the restart rebuild counts from the last one. Why: in-memory and rebuilt counts must agree.
- **D4** [gap] TECHNICAL-SPEC §8.4 rule 2: The escalation names only the failed gates that fail on the base tip. A `base_gate_failed` or `gate_failed` escalation from `checking` has stage `review` (#485 D1); a `gate_fix` record has stage `address`.
- **D5** [gap] TECHNICAL-SPEC §8.4 rule 3: A `gate_failed` escalation for a contract 1.0 address stage carries `attempt` 0, since no fix ran.
- **D6** [gap] TECHNICAL-SPEC §8.4 rule 2: The base tip is the base branch's head on the remote when the gates are read (`GitOps.RemoteHead`), and its gates are read only when a gate failed on the change head.
- **D7** [gap] INTEGRATION-SPEC §2, §13: "The address stage declares 1.1" is `stages.address.contract` with minor ≥ 1; a profile without an address stage gets no gate fixes.
- **D8** [gap] INTEGRATION-SPEC §6.5: The status comments' plain text: a `gate_fix` says the coder is fixing the gates before the review and gives the fix number; a `gate_failed` escalation with fixes tried adds "Gate fixes tried: n"; `base_gate_failed` says the gate fails on the base branch too.

## Verification

Repository checks; the live tier is T8 (#489).

## Risks and open questions

None.

## Outcome

- Profile `max_gate_fixes` (1–10, default 2) through to `core.Policy`; `NoGateFixes` when the address stage declares contract 1.0.
- Core: TECHNICAL-SPEC §8.4 rules 2–4 in `gateFailed`; `gate_failed` address runs with `FailedGates`; `addressDone` requires a moved head and returns to `checking` with the kept review kind; `GateFixes` counted, reset on every resume record, undone when the daily limit refuses the fix, rebuilt by `CountGateFixes`.
- Workflows: `CheckGates` carries gate details and reads the base tip's gates after a failure; `runStage` posts the `gate_fix` record after admission; `LoadItem` rebuilds the count; `writeInput` fills `failed_gates`; status records carry `attempt`; plain-language texts for `gate_fix`, `gate_failed` and `base_gate_failed`.
- Tests: `internal/core/gatefix_test.go` (every acceptance criterion at the core), workflow tests for the Focus#18 shape and for a contract 1.0 escalation, plus activity, text, config and rebuild tests.
- Deviation: the work plan was committed with the core step, not on its own.
- Not covered: no workflow version guard beyond #485's `gates-before-review`. An item that met a failed gate under #485's code (escalated) and replays under this code would decide a gate fix instead; #485 and #486 are unreleased, so no deployed history has that shape. The live tier is T8 (#489); the gate fix's handler side is T6 (#487).
