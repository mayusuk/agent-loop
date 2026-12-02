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
- Rules: every port change is in INTEGRATION-SPEC §8 and its conformance suite (§11); the core stays pure; workflow changes need `GetVersion` and replaying histories; every write has an idempotency key.

## Approach

**Core.** New event `PlanTasksClosed` and action `CloseTracking`: in `materialised`, with a tracking item, it emits `CloseTracking` and `EndPlan{done}`. The state stays `materialised`.

**Plan workflow (`materialisewf.go`).** `UpdatePlanAbandon` is an Update on the plan's workflow. Its handler refuses outside `materialise_escalated` (the reply names the state); otherwise it queues the request, wakes the main loop, and the loop decides `PlanAbandoned` (the handler has its own coroutine and can't run the activities). A materialised plan no longer ends: behind `GetVersion("plan-tasks-closed")` it sleeps one supervisor interval, runs the `PlanTasks` activity (every task item in `PlanState.Items` closed?), and on yes decides `PlanTasksClosed`, which closes the tracking item (`CloseTracking` activity, `Tracker.Close` as completed). It continues as new at the event limit, like the waiting plan. The project already drops a plan that leaves `materialising`/`materialise_escalated` from its planning state, so an abandoned or materialised plan lets `mint` run (FR-9 AC1).

**API and CLI.** `PlanAbandon` RPC sends the Update (`TemporalWorkflows.PlanAbandon`) and turns a refusal into `FAILED_PRECONDITION` with the plan's state. `agent-loop plan abandon [--project <name>] <plan>`; `help` loses the "(v0.2)" mark. `BoardPlan` gains `next_action`, set for every planning wait.

**Projection.** `RecordPlanDecision` (already used by the plan workflow) writes the `plans` row and decision log for the new decisions, so no schema change.

## Steps

- [x] Core: `PlanTasksClosed`, `CloseTracking` (with tests).
- [x] Plan workflow: abandon Update, task-item watch, activities (with tests, recorded histories).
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
- **D2** [conflict] FR-17 AC9, #155 D12, #159 D12: **Owner:** an abandon is recorded visibly on GitHub. The loop posts a loop comment on the plan's proposal: "Plan <key> abandoned by the owner; no more items will be created from it." It keeps the decision `plan_abandoned` in the decision log, the `plans` row in state `plan_abandoned`, and the removal of `needs-owner` from the proposal. Port change: `CodeHost.CommentOnChange(ctx, ref, rec, body, key)` posts a comment on the change as the loop identity (INTEGRATION-SPEC §8; on GitHub a conversation comment on the pull request), once per key (TECHNICAL-SPEC §9: the comment carries the key in its record, a repeat finds it). The key is the decision's key with `:proposal` added (`plan/<project>/<plan>:record:abandoned:proposal`). The record is a `status` record (event `abort`, the plan key), which the loop identity may write (§6.1). Conformance case C23 (INTEGRATION-SPEC §11): a repeat with the same key leaves one loop comment, another key adds one, an unknown change is `ErrNotFound`. The `fake`, `github` and `recording` adapters implement it. A reject (a human closed the proposal) writes no comment: the close is already on the proposal. Why: AC9 says the loop records the abandon on its tracking item or proposal, and #159 D12 gave the format to this task; an earlier reading (decision log and label only) was not a record on the tracker.
- **D3** [ambiguity] FR-17 AC10: "checked at each full reconcile" is read as once every supervisor interval, by the plan's own workflow (a timer, then the `PlanTasks` activity), not by the project's reconcile pass. Why: a materialised plan has left the project's planning state, and the plan workflow is the plan's home (#159 D1), so it needs no signal from the project. Details: the items checked are the plan's task items (`PlanState.Items`), closed however they were closed; a tracker error is retried by the activity's retry policy and leaves the tracking item open; the tracking item is closed as completed (closing a closed one changes nothing); the decision `plan_tasks_closed` is recorded and the plan stays `materialised`, since §6 has no state after it; the workflow ends. A plan whose workflow ended before this version stays unwatched (version `plan-tasks-closed`).
- **D4** [gap] FR-11 AC1: each planning wait on the board has a next action: minting "the minter proposes a plan", `plan_proposed` "merge the proposal to approve it, or close it to reject it", `materialising` "materialise creates the task items", `materialise_escalated` "merge a fix to the plan, or run agent-loop plan abandon <key>", `mint_escalated` "run agent-loop mint again". The CLI prints it after `->`. Why: FR-11 AC1 asks for the next action but the specs give no wording. FR-11 AC2 needs nothing new: planning decisions already reach the decision log and `plans` table (#158 D6), and `agent-loop log <mint id>` shows them.
- **D5** [gap] TECHNICAL-SPEC §11: a refused abandon exits 1 and says why: "plan X is in S: only a plan in materialise_escalated can be abandoned" for a plan in another state, and "plan X of project P isn't waiting for the owner: ..." when the plan has no running workflow (rejected, abandoned, done, or never existed). Why: AC9 says "refused with a reason" without the wording.
- **D6** [conflict] FR-17 AC9, AC10: **Owner:** (round 2, amends the earlier ruling) the failed run does not report the tracking item, so a run lost after it created the item tells nothing. Instead, on an abandon `CommentPlan` finds the plan's tracking item by the key `createTracking` created it with (`<plan workflow id>:tracking`, TECHNICAL-SPEC §9). The `WorkTracker` port had no lookup by key: the adapters did it inside `CreateItem` only, so the same lookup is now `WorkTracker.FindItem(ctx, recordType, key, since)` (INTEGRATION-SPEC §8, conformance C24; fake, github and recording adapters; `CreateItem` uses it). It returns `ErrNotFound` and creates nothing when there is none. The plan state's own `Tracking` is not consulted: a plan with one is materialised and can never be abandoned, so that branch was unreachable and was removed (#236 R14). If found, the loop comments on it (key `<decision key>:tracking`) and leaves it open: the items already created stay as they are (AC9). If not found, only the proposal gets the comment. The `Materialise` activity's failed-run report with `Tracking`, and the core storing `Tracking` from a failed run, were removed as dead, and so was `RecordPlan.Tracking` (#236 R4: nothing read it; an older recorded action that still carries the field decodes fine, since JSON ignores unknown fields). `PlanCommentRequest` gains `WorkflowID` (the plan state's own `WorkflowID` is the mint's). Replay: no workflow decision or command changes: only an activity's input gains a field and the activity's body changes, so no `GetVersion` is needed, and all recorded histories replay. Why: otherwise the tracking item that a lost run created is never closed and never says the plan was abandoned.
- **D7** [gap] FR-17 AC10: a task item that the tracker no longer has (`ErrNotFound`: deleted, or moved out of the repository) counts as closed in `PlanTasks`, so one missing item can't stall the watch with unbounded retries (`coreOpts` has no retry limit). Any other tracker error is still an error, retried, and the tracking item stays open. Why: nothing is left to wait for on an item that no longer exists, and the alternative, an escalation, has no state in §6 for a materialised plan.
- **D8** [gap] FR-17 AC9, TECHNICAL-SPEC §6.1: an abandon Update accepted in `materialise_escalated` is decided by the workflow's main loop. Whenever the main loop waits for the Updates in flight (before it continues as new, or ends), it decides the abandons waiting first. If it did not, an abandon accepted while the loop drained plan versions at the event limit waited for the loop, and the loop for the handler. An abandon decided there ends the workflow, with no continue-as-new. Why: found in review (R1); the specs don't say how an Update and continue-as-new meet. Replay: the change only acts when an abandon is waiting, so no recorded history changes; `plan_abandon.json` records one.
- **D9** [gap] TECHNICAL-SPEC §11 (`plan abandon`): the success output is "Abandoned <workflow id>", for example "Abandoned plan/p/003-auth", exit 0. When `--project` is left out and several projects are registered the call fails with InvalidArgument, "name the plan's project with --project: registered projects are p, q", the project names sorted and joined with ", "; with exactly one registered no flag is needed (D1). With no project registered the call fails with FAILED_PRECONDITION, "no projects are registered, so there is no plan to abandon", with or without `--project`. The CLI prints the error as `agent-loop plan abandon: <message>` and exits 1. Why: the specs name the command but not its output.
- **D10** [gap] FR-17 AC9, review R11: a tracking item the tracker no longer has (`ErrNotFound` on the abandon comment: deleted, or moved out of the repository) is nothing left to record on, so `CommentPlan` treats it as done, as D7 does for task items. Why: the activity runs under `coreOpts` with no retry limit, so an error that can't succeed would hold the decision record, the project's state signal and the CLI's answer forever. The proposal comment is still written, and an unknown proposal is still an error.

## Verification

Temporal testsuite with the fake adapter for the abandon and done paths at the plan workflow and the project; histories recorded on a dev server (`plan_fix_to_done.json`, `plan_abandon.json`) beside the two older plan histories, which still replay.

## Risks and open questions

- None open.

## Outcome

- Core `PlanTasksClosed` and `CloseTracking`; the plan workflow's abandon Update and task-item watch, behind `GetVersion`; the `PlanTasks` and `CloseTracking` activities; the `PlanAbandon` RPC, `agent-loop plan abandon`, board next actions; projection tests; a recorded history of the done path.
- `ItemSettings` gained `SupervisorInterval` (set from the profile's supervisor interval) for the check interval.
- No follow-up issues filed.
- Review round 1 (R1 to R8): R1 fixed (D8, with a test that deadlocked before). R2 and R5 follow the owner's rulings (D2, D6): `CodeHost.CommentOnChange`, INTEGRATION-SPEC §8 and C23, the abandon comments, the tracking item reported by a failed run. R3, R4 tests added. R6 recorded (D9). R7 fixed (D7). R8 recorded `plan_abandon.json`; every history replays.
- Review round 2 (R5, R9 to R11): R5 follows the owner's amended ruling (D6): the abandon finds the tracking item by its create key with the new `FindItem`, C24; the failed-run report was removed. R9: INTEGRATION-SPEC §8 states the real key and §6.1's `status` row allows a change comment. R10: no registered project is its own refusal (D9). R11: a deleted tracking item is skipped (D10).
