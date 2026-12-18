# Work plan: The checking state: required gates pass before every review

**Issue:** [#485](https://github.com/mayusuk/agent-loop/issues/485) (feature)
**Branch:** `issue/485-the-checking-state-required-gates-pass`
**Base:** `origin/main @ a8167f0` (checked before branching)
**Status:** Done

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
- A workflow version guard keeps items that started before this change on the old path (D8).
- `workflows/adapter.go`: `CheckGates` activity (`Host.Change` + `Host.Gates`); `workflows/item.go`: run it like `checkMerge`.
- Core tests: the harness answers each new `CheckGates` as a project with no required gates would (§8.4 rule 1) unless a test turns that off, and reports the triggering decision's record, so existing tests keep every assertion. `gates_test.go` turns it off to test `checking` itself.
- Update the workflow tests whose state sequences now include `checking`.

## Steps

- [x] Core: `checking` state, `CheckGates`/`GatesChecked`, every review start through it, holds.
- [x] Workflows: `CheckGates` activity and wiring; workflow tests for implement → checking → review → merge, and the board/status view in `checking`.
- [x] Update existing tests' expected state sequences.

## Acceptance criteria

- For each path listed above, a core test shows the item enters `checking`, then `in_review` with the same review kind it had before this change, once gates pass.
- A head whose gates already pass goes to `in_review` on the first check, with no wait.
- Pending gates keep the item in `checking`, re-checked each poll interval; past the deadline it escalates with `time_limit` and the escalation names the gates that never reported.
- A failed gate escalates with `gate_failed` naming the gate.
- A Temporal testsuite workflow test runs implement → checking → review → merge with the fake host.
- The board and `agent-loop status` show `checking`.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §8.4: An escalation from `checking` (`gate_failed` now, `time_limit`) has stage `review`: the stage it was waiting to start. Why: §8.4 doesn't name a stage, and the merge stage's escalations use `merge`.
- **D2** [gap] TECHNICAL-SPEC §8.4: Only a fresh review start goes through `checking`. A retry after a `failed` review and a crash rerun run again on the same head without another gate read. Why: §8.4 lists the paths that start a review; a rerun keeps a head that already passed.
- **D3** [gap] TECHNICAL-SPEC §8.4: A gate read of a head that is no longer the change head is dropped, and the current head is read at once (no poll wait). The deadline set on entering `checking` stays. Why: the head can move while the item checks (an owner push); §8.4 reads "the head".
- **D4** [gap] TECHNICAL-SPEC §8.4, PRODUCT-SPEC §6: A pause or owner escalation drops the gate wait, because no work is in flight, as with a pending merge check. Leaving the hold chooses the next stage again (§8.2), which re-enters `checking` with the kept kind and a new deadline. A project resume gives a `checking` item a new deadline, as it does a merging one (#12 D12). Why: §8.4 doesn't say what holds do to the wait.
- **D5** [ambiguity] TECHNICAL-SPEC §8.4 rule 6, plan D10: "gates with no result" are the `pending` and `missing` ones, in the order the code host lists them.
- **D6** [gap] TECHNICAL-SPEC §8.4, work plan D12: A review the daily limit refused keeps its attempt and crash counts in the gate wait, and the day boundary's next-stage choice reads the gates again before it runs.
- **D7** [ambiguity] Plan T4 acceptance "The board and `agent-loop status` show `checking`": there is no `status` command; `agent-loop board` is the status view (FR-11 AC1). Read the criterion as the board (and the item's projection row), which shows `checking` with next action `check_gates` and wait `required gate pending`.
- **D8** [gap] TECHNICAL-SPEC §14 (recorded histories), §6.3: The checking state is guarded by the workflow version `gates-before-review`, read once when an item workflow (or its continue-as-new run) starts. An item workflow that started before it sets `core.Policy.NoGateCheck` and starts reviews as before, so its recorded history replays; its next continue-as-new run checks. Why: changing Decide's actions changes the workflow's commands, and the repository guards such changes with `GetVersion`.
- **D9** [gap] INTEGRATION-SPEC §6.5: The `status` record of a gate escalation now carries the gate names in `gates` (the field #483 added). The `PostStatus` activity already had them but didn't write them. This applies to the merge stage's `gate_failed` escalation too.
- **D10** [open] TECHNICAL-SPEC §11 (end-to-end scenario): The workflow scenarios that hold an item at the merge check now have to make its gate read pending at merge after it passed before review (the test harness's `hold`), since gates are checked before every review. The live scenario in `cmd/agent-loop/scenario_live_test.go` holds gates the same way and was not run (it needs `AGENT_LOOP_LIVE=1`); its holds now stop items in `checking`, not `merging`. T8 (#489) runs the live check and should update it with the §11 step the #482 follow-up left open.

## Verification

Repository checks. The live scenario test (`cmd/agent-loop/scenario_live_test.go`) waits for items in `merging` on a held gate; with gates before review they now wait in `checking`. It runs only with `AGENT_LOOP_LIVE=1`; see Outcome.

## Risks and open questions

Every existing state-sequence assertion gains `checking`. That is the intended behaviour change, not a loosened test.

## Outcome

- Core: `StateChecking`, `GateWait`, `CheckGates`/`GatesChecked` (`internal/core/gates.go`). Every fresh review start (implement done or adopted, address done in every mode, a conflict-free base update, a stale review, merge cause 2, next-stage rules 3 and 4) checks the round allowance, then waits in `checking` until every required gate passes. Pending/missing gates are read again each poll interval up to the merge stage's time limit, then escalate with `time_limit` naming them; a failed gate escalates with `gate_failed` until T5 (#486).
- Workflows: the `CheckGates` activity reads `Host.Gates` on the core's head; the item workflow runs it like the merge check. A `gate-before-review` version guard keeps older item histories replaying (D8). Status records of gate escalations now carry `gates` (D9).
- Tests: `internal/core/gates_test.go` (every path, pass with no wait, pending to the time limit, failure, round allowance first, head moved, holds, project resume, reruns); workflow tests with the fake host for a slow gate and a failed gate; scenario and CLI board tests show `checking`. Existing state-sequence expectations gained `checking`.
- Deviation: the scenario harness's `hold` now holds the merge check only, and `holdChecks` holds before the review (D10).
- Not run: the live tier. `cmd/agent-loop/scenario_live_test.go` still waits for held items in `merging`; T8 (#489) should update it (D10). No new recorded history covers the guarded path; the testsuite workflow tests run it.
