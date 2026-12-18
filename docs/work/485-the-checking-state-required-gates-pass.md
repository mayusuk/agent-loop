# Work plan: The checking state: required gates pass before every review

**Issue:** [#485](https://github.com/mayusuk/agent-loop/issues/485) (feature)
**Branch:** `issue/485-the-checking-state-required-gates-pass`
**Base:** `origin/main @ a8167f0` (checked before branching)
**Status:** In progress

## Summary

Adds the `checking` state: every fresh review start first waits for the change head's required gates to pass (TECHNICAL-SPEC §8.4, PRODUCT-SPEC FR-6 AC10). Pending gates are read again each poll interval up to the merge stage's time limit; a failed gate escalates with `gate_failed` for now (T5 sends it to the coder instead).

## Context

- TECHNICAL-SPEC §8.4 (rules 1, 5, 6 here; rules 2–4 are T5), §8.2 rules 3–4, §8.1 cause 2; PRODUCT-SPEC §6, FR-6 AC10.
- Plan T4 and plan decisions D4 (deadline), D10 (name gates with no result), D11 (rule 4 goes to `checking`).
- `internal/core` is pure; `CheckMerge`/`MergeChecked` and `checkMerge` in `internal/workflows/item.go` are the model for the new action and event.
- Board, projection and `status` print the state name and the next action generically, so `checking` needs no display code, only tests.

## Approach

- `core/state.go`: `StateChecking`; `ItemState.GateWait *GateWait` (kept review kind, attempt, crashes, deadline).
- `core/stages.go`: today's `start` becomes `run`. A new `start` sends a fresh review (every caller except retries and crash reruns) to `checking`: round-allowance check first (FR-6 AC10), then `GateWait` and `CheckGates`. `failed` and `crashed` call `run` directly, so a retry of a review on an unchanged head doesn't re-read gates.
- `core/gates.go`: `CheckGates` action, `GatesChecked` event, `decideChecking`: a read for an old head is read again on the current one; all pass → `run` the kept review; any failed → escalate `gate_failed`; pending/missing → recheck after a poll interval until the deadline, then `time_limit` naming the gates with no result.
- Owner holds drop a `GateWait` like a pending merge check; leaving the hold goes through `nextStage`, which re-enters `checking` with the kind kept in `NextKind`.
- `workflows/adapter.go`: `CheckGates` activity (`Host.Change` + `Host.Gates`); `workflows/item.go`: run it like `checkMerge`.
- Update the core and workflow tests whose state sequences now include `checking`.

## Steps

- [ ] Core: `checking` state, `CheckGates`/`GatesChecked`, every review start through it, holds.
- [ ] Workflows: `CheckGates` activity and wiring; workflow tests for implement → checking → review → merge, and the board/status view in `checking`.
- [ ] Update existing tests' expected state sequences.

## Acceptance criteria

- For each path listed above, a core test shows the item enters `checking`, then `in_review` with the same review kind it had before this change, once gates pass.
- A head whose gates already pass goes to `in_review` on the first check, with no wait.
- Pending gates keep the item in `checking`, re-checked each poll interval; past the deadline it escalates with `time_limit` and the escalation names the gates that never reported.
- A failed gate escalates with `gate_failed` naming the gate.
- A Temporal testsuite workflow test runs implement → checking → review → merge with the fake host.
- The board and `agent-loop status` show `checking`.

## Decisions

None yet.

## Verification

Repository checks. The live scenario test (`cmd/agent-loop/scenario_live_test.go`) waits for items in `merging` on a held gate; with gates before review they now wait in `checking`. It runs only with `AGENT_LOOP_LIVE=1`; see Outcome.

## Risks and open questions

Every existing state-sequence assertion gains `checking`. That is the intended behaviour change, not a loosened test.

## Outcome

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._
