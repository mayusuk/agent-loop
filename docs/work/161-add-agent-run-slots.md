# Work plan: Add agent-run slots

**Issue:** [#161](https://github.com/mayusuk/agent-loop/issues/161) (feature)
**Branch:** `issue/161-add-agent-run-slots`
**Base:** `origin/main @ f9e5c0a` (checked before branching)
**Status:** Done

## Summary

Agent stages and mint runs now take an agent-run slot before they start. `ProjectWorkflow` caps a project's running agent stages at `limits.agent_runs` (default 2) and asks `DeploymentWorkflow` for one of the deployment's `[limits] agent_runs` slots (default 4). A stage over either limit answers `wait_slot`, stays in its state with its WIP slot, and is granted in pick-priority order when a slot frees. The board shows "waiting for an agent-run slot".

## Context

- PRODUCT-SPEC FR-16 AC2 (limits, defaults 4 and 2, mint counts toward slots and not WIP), §6 paragraph 2 and NFR-6 AC1 (the board shows the wait). TECHNICAL-SPEC §6.1 (who holds which slots), §6.3 ("Slots": `granted`, `wait_slot`, `waiting_limit`; released when the activity ends), §13. v0.2 plan T8 and D7.
- Admission today: an item or mint signals `admit` to the project and waits for an `admission` signal (`internal/workflows/item.go`, `mintwf.go`, `project.go`). A pause holds requests; the daily limit answers `waiting_limit`.
- `limits.agent_runs` (profile) and `[limits] agent_runs` (deployment) already parse in `internal/profile`; the profile's is checked against the deployment's.
- Recorded histories (`testdata/histories`) must still replay, so new workflow commands are guarded with `workflow.GetVersion`.
- Another coder changes `ProjectWorkflow`'s merge detection (#159): changes here stay in admission and slot bookkeeping.

## Approach

**Core.** `PickPolicy.Compare` exposes the pick order (`Pick` uses it), so the project orders slot waiters the same way.

**Project (`project.go`, new `slots.go`).**
- An agent admission request from new item or mint code carries `Slots: true`. After the pause and the daily-limit checks, the request joins the slot waiters (`ProjectState.Slots`). The project answers `wait_slot` once to each waiter that won't get the slot being asked for: all of them when no deployment request is in flight (project limit reached) or the deployment said it queued the request (`slot_queued`), otherwise all but the first.
- The project has at most one deployment slot request in flight (`Asking`, a token `<project-workflow>#<n>`). It asks only while it has fewer than `AgentRuns` slots held, isn't paused and has a waiter. When the deployment grants the token, the project gives it to the first waiter in pick-priority order: items by `PickPolicy.Compare` (types and creation time recorded when the item was picked), then mints; ties by arrival. The daily-limit unit is taken then (`core.Admit`), so a waiter that finds the limit reached gets `waiting_limit` and the token goes back.
- `slot_released` (run ID) from the item or mint frees the slot and the deployment token, or drops a waiter whose task was stopped. `item_ended`, `mint_ended` and an item or mint workflow seen to end free every slot and waiter of that workflow (D12).
- Each full supervisor pass asks the deployment again for the request in flight and the held slots, so a replaced deployment workflow learns them back (D13).
- A grant for a token the project isn't asking for, or one that arrives while paused or with no waiter, goes straight back.
- If the deployment can't be signalled, the slot is granted by the project alone.

**Deployment (`deployment.go`).** `DeploymentState` gains `Limit`, `Slots` and `Waiting` (tokens with their project). `slot_request` grants at once below the limit, otherwise queues (first come, first served across projects) and tells the project `slot_queued`; `slot_release` frees and grants the next. `limits` (sent by `server start` through signal-with-start) sets the limit. A project that registers on a fresh start (no carried state) loses its old tokens. It continues as new after `DeploymentEventLimit` signals or when Temporal suggests it.

**Item and mint.** `runStage` asks with `Slots` set (guarded by `GetVersion("agent-run-slots")`), skips `wait_slot` replies, and after the stage activity ends (any outcome, including cancellation, time-out and lost worker) signals `slot_released` from a disconnected context.

**Wiring and board.** `ProjectConfig.AgentRuns` from `limits.agent_runs`. `server start` signals-with-start the deployment with `[limits] agent_runs`. The board sets an item's wait reason, and the running mint's reason, to "waiting for an agent-run slot" while it is in `SlotWaits`. TECHNICAL-SPEC §13 gains the deployment key; its schema range becomes 1 to 32 (D7).

## Steps

- [x] Core: `PickPolicy.Compare`.
- [x] Deployment-wide slots in `DeploymentWorkflow`, with tests.
- [x] Project slots, `wait_slot` and releases in `ProjectWorkflow`, items and mints, with tests.
- [x] Config wiring, deployment schema range, board wait, TECHNICAL-SPEC §13.

## Acceptance criteria

- FR-16 AC2: with a project limit of 2, a third agent stage waits in its state and starts when a slot frees. With a deployment limit of 3 across two projects' workflows, the fourth waits.
- FR-16 AC2: a mint run counts toward the slot limit and not toward WIP.
- A slot is released when a stage is cancelled, times out or loses its worker (no leak after a crash rerun).
- NFR-6 AC1: the board shows "waiting for an agent-run slot" for a waiting stage.
- Survives `ProjectWorkflow` and `DeploymentWorkflow` continue-as-new (replay test).

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.3 ("with an Update"): admission stays the existing signal pair (`admit` / `admission`), with `wait_slot` as an extra, non-final reply, and the release is a `slot_released` signal. The deployment slot protocol is signals too: `slot_request`, `slot_grant`, `slot_queued`, `slot_release`, `limits`. Why: the v0.1 admission is signals; a workflow can't send an Update to another workflow, and the reasons stay an extensible string for T15's provider-limit hold.
- **D11** [gap] TECHNICAL-SPEC §6.3: `wait_slot` is sent once per waiting stage run, and only when it really waits: the project is at its limit, another waiter is ahead, or the deployment queued the project's request. A stage granted straight away (the deployment answers at once below its limit) gets only `granted`. Why: the deployment grant is asynchronous, and the spec doesn't say when `wait_slot` is due.
- **D2** [gap] FR-16 AC2: waiters are granted in pick-priority order (`priority`, then oldest or newest, then key) using the type markers and creation time the item had when it was picked; a mint waits behind every item; equal ranks go in arrival order. Across projects the deployment grants first come, first served, and each project has at most one deployment request in flight, for its best waiter at grant time. Why: T8 says "pick-priority order" for a project only, and mints have no pick priority.
- **D3** [gap] FR-16 AC2, AC3: a slot waiter takes its daily-limit unit when it is granted, not when it starts waiting. A request when the limit is already reached answers `waiting_limit` at once without waiting for a slot. Why: a stage that never starts shouldn't use a unit, and the limit can be reached while it waits.
- **D4** [gap] TECHNICAL-SPEC §6.1, §6.3: the deployment limit reaches `DeploymentWorkflow` as a `limits` signal sent with signal-with-start by `server start`, so a changed `[limits] agent_runs` applies to a running deployment. Lowering it never stops running stages: new grants wait until the count is below the new limit. A project limit change applies from the project's next start (as the rest of its config). Why: the deployment workflow outlives the server and the specs don't say how its config arrives.
- **D5** [gap] FR-16 AC2: when the project can't signal the deployment (it isn't running), the project grants the slot on its project limit alone and logs a warning. Why: a stage must not wait forever on a missing deployment workflow; `server start` always starts it.
- **D6** [gap] FR-16 AC2: a project that starts with no carried state (first start, or after it was terminated) tells the deployment on register, which drops that project's old slots and requests. A project started from a carried state (continue-as-new) doesn't register. The reverse case, a deployment workflow that was replaced, is D13. Why: otherwise slots held by a lost project run would never come back.
- **D12** [gap] FR-16 AC2 ("no leak after a crash"): an item or mint workflow that ends without `item_ended` or `mint_ended` (it failed or was terminated) frees its slots and waits, and their deployment tokens, when the project run that started it sees its child future end. One started by an earlier project run (before a continue-as-new) isn't watched, so its slots stay held until the project starts fresh (D6), as its WIP slot does. Why: the project only learns of a child's end from the child or its own future; reconciling against running workflows needs a visibility query the core queue doesn't make today.
- **D13** [gap] FR-16 AC2, TECHNICAL-SPEC §6.1: on every full supervisor pass the project asks the deployment again for its request in flight and every deployment slot it holds (`slot_request` with the same token). A deployment that still knows a token answers idempotently (grants a held token again, which the project ignores, and doesn't queue a token twice); a replaced deployment workflow (terminated, or failed and started again by `server start`) learns them back, so a queued request is granted and held slots count toward its limit. If the deployment can't be signalled, the request in flight falls back to D5. Why: the deployment's state is lost when its workflow is replaced, and the project's `Asking` would otherwise never be answered.
- **D7** [gap] NFR-6 AC1, §6 paragraph 2: the board's wait text is `waiting for an agent-run slot`, in the item's wait reason, and in the reason of the running mint's planning row. Why: the issue gives the text; the specs don't say where a mint's wait shows.
- **D8** [gap] TECHNICAL-SPEC §13, v0.2 plan D7: the deployment config's `[limits] agent_runs` range is 1 to 32 (default 4); the schema allowed up to 100. Why: plan D7 sets 1 to 32.
- **D9** [gap] TECHNICAL-SPEC §6.2: `DeploymentWorkflow` continues as new after 1000 signals, as well as when Temporal suggests it. Why: the tests need a way to make it continue as new, and the limit keeps its history short either way.
- **D10** [gap] TECHNICAL-SPEC §6.3 "workflow code changes": the slot path is behind `workflow.GetVersion("agent-run-slots")` in item and mint runs (and the deployment's event limit in `DeploymentWorkflow`), and only requests that say they will release (`Slots`) take a slot. An item run started on older code keeps admitting without slots until it continues as new. Why: the recorded histories must replay, and an old run never releases a slot it would be given.

## Verification

Workflow tests in Temporal's testsuite: project limit, deployment limit across two projects, mint slot without WIP, release on cancel, time-out and lost worker (crash rerun), on a failed or terminated item or mint workflow, state carried across continue-as-new for both workflows, recorded histories (including the slot histories) replay. API board test for the wait text; `cmd` test for the deployment limit sent by `server start`.

## Risks and open questions

- Slots held by an item or mint workflow started by an earlier project run, which ends without telling the project, stay held until the project restarts fresh (D12).

## Outcome

Done as planned: project and deployment slots, `wait_slot`, release on every stage end, mint slots without WIP, the board wait, `limits.agent_runs` wired into the project config, `[limits] agent_runs` sent to the deployment by `server start`, its schema range 1 to 32, and TECHNICAL-SPEC §13.

Deviation: `wait_slot` is sent only when a stage really waits, which needed a `slot_queued` signal from the deployment (D11). No follow-up issues filed.

Review round 1 (PR #211): every comment led to a change, none pushed back.
- R2: recorded three histories on the testsuite dev server (`TestT8_RecordSlotHistories`): a project run that is granted a slot, queues for a second (`slot_queued`, `wait_slot`) and continues as new with both carried; its next run, which grants the carried waiter on release; and a deployment run with the `agent-run-slots` version marker, grants, a queued request and its event-limit continue-as-new. `TestT16_ReplayRecordedHistories` replays them under their original workflow IDs (slot tokens name the project's ID).
- R3: an item workflow that fails or is terminated frees its slots when the project sees it end (D12). The child-end coroutines (item and mint) now hand the ID to the main loop over a channel: calling `workflowEnded` from the coroutine blocked on the main context and failed the project when the ended workflow held a deployment token.
- R4: the full supervisor pass asks the deployment again for the request in flight and the held slots (D13).
- R5, R6: tests for `slot_queued`, lowering the deployment limit, a grant while paused, `server start`'s signal-with-start of the limit (now `startServerWorkflows`), and fresh-only registration.
