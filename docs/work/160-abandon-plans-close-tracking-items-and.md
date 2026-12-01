# Work plan: Abandon plans, close tracking items, and show plans on the board

**Issue:** [#160](https://github.com/mayusuk/agent-loop/issues/160) (feature)
**Branch:** `issue/160-abandon-plans-close-tracking-items-and`
**Base:** `origin/main @ aa385fe` (checked before branching)
**Status:** Done

## Summary

Adds `agent-loop plan abandon <plan>` (the `PlanAbandon` API call), which abandons a plan waiting in `materialise_escalated`, and closes a plan's tracking item once every task item it lists is closed. The board shows each planning wait with its next action. Both are done by the long-lived plan workflow (`plan/<project>/<key>`, #159 D1), which #159 left hooks for.

## Context

- PRODUCT-SPEC FR-17 AC9, AC10, FR-9 AC1, FR-11 AC1, AC2, §6 (planning states).
- TECHNICAL-SPEC §6.1 (`MaterialiseWorkflow`, "from approval to done or abandon"), §10 (`plans`), §11 (`plan abandon` row).
- Plan `2026-11-25-v0-2-minter-materialise-and-multiple.md`, T7.
- Builds on #159 (D1 long-lived plan workflow, D2 signal-based fix detection, D5 no proposal comment, D12 open `RecordPlan` record), #155 D11/D12 (`PlanAbandoned` and `RecordPlan` in the core), #158 D6, D8 (plans table, board plan rows).
- Rules: the core stays pure; workflow changes need `GetVersion` and replaying histories; every write has an idempotency key.

## Approach

**Core.** New event `PlanTasksClosed` and action `CloseTracking`: in `materialised`, with a tracking item, it emits `CloseTracking` and `EndPlan{done}`. The state stays `materialised`.

**Plan workflow (`materialisewf.go`).** `UpdatePlanAbandon` is an Update on the plan's workflow. Its handler refuses outside `materialise_escalated` (the reply names the state); otherwise it queues the request, wakes the main loop, and the loop decides `PlanAbandoned` (the handler has its own coroutine and can't run the activities). A materialised plan no longer ends: behind `GetVersion("plan-tasks-closed")` it sleeps one supervisor interval, runs the `PlanTasks` activity (every task item in `PlanState.Items` closed?), and on yes decides `PlanTasksClosed`, which closes the tracking item (`CloseTracking` activity, `Tracker.Close` as completed). It continues as new at the event limit, like the waiting plan. The project already drops a plan that leaves `materialising`/`materialise_escalated` from its planning state, so an abandoned or materialised plan lets `mint` run (FR-9 AC1).

**API and CLI.** `PlanAbandon` RPC sends the Update (`TemporalWorkflows.PlanAbandon`) and turns a refusal into `FAILED_PRECONDITION` with the plan's state. `agent-loop plan abandon [--project <name>] <plan>`; `help` loses the "(v0.2)" mark. `BoardPlan` gains `next_action`, set for every planning wait.

**Projection.** `RecordPlanDecision` (already used by the plan workflow) writes the `plans` row and decision log for the new decisions, so no schema change.

## Steps

- [x] Core: `PlanTasksClosed`, `CloseTracking` (with tests).
- [x] Plan workflow: abandon Update, task-item watch, activities (with tests, a recorded history).
- [x] API, CLI and board: `PlanAbandon`, `plan abandon`, next actions (with tests).
- [x] Projection test for the abandon and done rows.
- [x] Outcome, verify, ship.

## Acceptance criteria

- FR-17 AC9: abandoning a plan in `materialise_escalated` records it as abandoned, creates no more items, and `agent-loop mint` is then allowed. Abandoning in any other state is refused with a reason.
- FR-17 AC10: the tracking item closes once all its task items are closed, and not before.
- FR-11 AC1: the board shows minting and materialise in progress, and planning escalations.
- FR-11 AC2: each planning stage start, result, retry and escalation is recorded and viewable.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §11 (`PlanAbandon`), FR-17 AC9: the owner's abandon is an Update on the plan's workflow (`plan_abandon`), not a signal, so the answer ("abandoned", or the state that refused it) is exact. The workflow decides `PlanAbandoned` itself and only a plan in `materialise_escalated` accepts it. The plan is named by its key (`plan abandon <plan>`); `--project <name>` names its project, and may be left out when exactly one project is registered. Why: the specs name the call and the command but not how the workflow is told, or how the plan's project is found.
- **D2** [ambiguity] FR-17 AC9, #155 D12, #159 D12: "records the plan as abandoned on its tracking item or proposal" is read as: the decision `plan_abandoned` in the decision log, the `plans` row in state `plan_abandoned`, and `needs-owner` cleared on the proposal. No comment or marker is written to the proposal or the tracking item, so `RecordPlan` has no write of its own. Why: `CodeHost` has no loop comment on a change (#159 D5), and a plan can only be abandoned in `materialise_escalated`, where the plan state holds no tracking item (it is set when materialise finishes). The same holds for a reject.
- **D3** [ambiguity] FR-17 AC10: "checked at each full reconcile" is read as once every supervisor interval, by the plan's own workflow (a timer, then the `PlanTasks` activity), not by the project's reconcile pass. Why: a materialised plan has left the project's planning state, and the plan workflow is the plan's home (#159 D1), so it needs no signal from the project. Details: the items checked are the plan's task items (`PlanState.Items`), closed however they were closed; a tracker error is retried by the activity's retry policy and leaves the tracking item open; the tracking item is closed as completed (closing a closed one changes nothing); the decision `plan_tasks_closed` is recorded and the plan stays `materialised`, since §6 has no state after it; the workflow ends. A plan whose workflow ended before this version stays unwatched (version `plan-tasks-closed`).
- **D4** [gap] FR-11 AC1: each planning wait on the board has a next action: minting "the minter proposes a plan", `plan_proposed` "merge the proposal to approve it, or close it to reject it", `materialising` "materialise creates the task items", `materialise_escalated` "merge a fix to the plan, or run agent-loop plan abandon <key>", `mint_escalated` "run agent-loop mint again". The CLI prints it after `->`. Why: FR-11 AC1 asks for the next action but the specs give no wording. FR-11 AC2 needs nothing new: planning decisions already reach the decision log and `plans` table (#158 D6), and `agent-loop log <mint id>` shows them.
- **D5** [gap] TECHNICAL-SPEC §11: a refused abandon exits 1 and says why: "plan X is in S: only a plan in materialise_escalated can be abandoned" for a plan in another state, and "plan X of project P isn't waiting for the owner: ..." when the plan has no running workflow (rejected, abandoned, done, or never existed). Why: AC9 says "refused with a reason" without the wording.
- **D6** [open] FR-17 AC9, AC10: a tracking item that materialise created before its run ended in an escalation (the tracking item is created last) is not known to the plan state, so abandoning leaves it open, and nothing closes it. FR-17 AC10 covers a plan that finished. Not settled here: it needs the activity to report the tracking item on a failed run.

## Verification

Temporal testsuite with the fake adapter for the abandon and done paths at the plan workflow and the project; a history recorded on a dev server (`plan_fix_to_done.json`) beside the two older plan histories, which still replay.

## Risks and open questions

- D6.

## Outcome

- Core `PlanTasksClosed` and `CloseTracking`; the plan workflow's abandon Update and task-item watch, behind `GetVersion`; the `PlanTasks` and `CloseTracking` activities; the `PlanAbandon` RPC, `agent-loop plan abandon`, board next actions; projection tests; a recorded history of the done path.
- `ItemSettings` gained `SupervisorInterval` (set from the profile's supervisor interval) for the check interval.
- No follow-up issues filed; D6 is open.
