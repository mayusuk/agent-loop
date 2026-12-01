# Work plan: Add MaterialiseWorkflow

**Issue:** [#159](https://github.com/mayusuk/agent-loop/issues/159) (feature)
**Branch:** `issue/159-add-materialiseworkflow`
**Base:** `origin/main @ f9e5c0a` (checked before branching)
**Status:** Done

## Summary

Adds `MaterialiseWorkflow` (`plan/<project>/<plan-key>`), which turns an owner-merged plan proposal into ready task items, their native dependencies and one tracking item, as the loop identity and with no handler (FR-17). The project supervisor detects the owner's merge of a proposal, or of a plan fix while the plan is in `materialise_escalated`, decides it with `DecidePlan` and starts the workflow.

## Context

- PRODUCT-SPEC FR-17 AC1–AC8, FR-12 AC4 (plan-proposal rows), FR-13 AC7, §6 planning states, D33.
- INTEGRATION-SPEC §6.1 (`task`, `plan` records and their lookup from the plan's merge time), §7 (task list and how items are created), §8.2 (`CreateItem`, `AddDependency`), §8.3 (`PlanAt`, #156).
- TECHNICAL-SPEC §6.1 (`MaterialiseWorkflow`), §9 (idempotency keys), §10 (`plans`).
- Plan `2026-11-25-v0-2-minter-materialise-and-multiple.md`: Approach "Materialise", T6, D5.
- Builds on: `core.DecidePlan` (#155; D1 `materialised`, D4, D6, D9, D11), `CodeHost.PlanAt` (#156 D1–D4), `tasklist.ValidateTasks` (#154), the `#17` → `17` ref mapping (#166 D3), `MintWorkflow` and the project's planning state (#158 D2, D4, D11).
- Rules: the core stays pure; every write has an idempotency key; tests use the fake and Temporal's testsuite.

## Approach

**Project supervisor (`project.go`, `projectmint.go`, `supervisor.go`).**
- `Poll` reports merges of the open proposals it is given (`PollReport.PlanEvents`), with the plan's `PlanAt` commit. When the plan's latest change is already a later change, the poll also reports that change as a plan fix, so a fix merged right after the proposal isn't missed.
- `Poll` also watches the plans in `materialise_escalated` (`PollRequest.Watch`): it reads `PlanAt` for each and reports a plan fix when the latest commit differs from the one the plan last saw (`ProjectState.PlanSeen`).
- The project decides each event with `DecidePlan`. A `Materialise` action starts `MaterialiseWorkflow` as an abandoned child; an escalation (non-owner merge) is carried out by the project itself (marker, notification, decision record). A plan stays in `ProjectState.Plans` while it materialises or waits for the owner, so `MintAllowed` refuses with `materialise_unfinished`.
- The workflow signals `plan_ended` with its plan state and the commit it read. A `materialised` plan leaves `Plans`; a `materialise_escalated` one stays and is watched.

**MaterialiseWorkflow (`materialisewf.go`).** One workflow run per materialise run (like `MintWorkflow`): it asks the project for admission (held by a pause, takes no daily unit), runs the `Materialise` activity on the core queue, and decides its result with `DecidePlan` until the plan is `materialised` or `materialise_escalated`. A crash reruns the same attempt, a timeout escalates, `failed` retries under FR-16 AC1.

**Materialise activity (`materialise.go`).** Reads `PlanAt(<plans_dir><key>)`; checks the merger is an owner; validates the whole list with `ValidateTasks` (shared with the mint check); then creates each task item in dependency order (`task` record, type marker), adds its native dependencies, sets `ready`, and finally creates the tracking item (`plan` marker, `plan` record). Every write has a key derived from the plan workflow ID and task key, and `CreateItem` looks back from the proposal's merge time, so a restart creates nothing twice.

**Notifications (`adapter.go`).** A plan notification names the plan and the problem, and tells the owner to merge a fix or abandon the plan.

## Steps

- [x] Materialise activity: read, approve, validate, create in order, track (with tests).
- [x] `MaterialiseWorkflow` and plan notifications (with tests).
- [x] Project supervisor: proposal merges, plan-fix detection, start and end of materialise (with tests).
- [x] Outcome, verify, ship.

## Acceptance criteria

- FR-17 AC1 and AC4: a proposal that is still open, or that was closed unmerged, creates nothing. Only an owner-merged proposal starts materialise.
- FR-17 AC2: each task becomes one ready item with its type and dependencies. The tracking item has `plan`, no type and no `ready`, and the supervisor never picks it.
- FR-17 AC3 and FR-12 AC2: killing the worker mid-materialise and restarting creates every item exactly once (Temporal testsuite with the fake adapter).
- FR-17 AC6: an invalid list creates nothing and escalates, naming the problem.
- FR-17 AC8: an owner-merged fix restarts materialise with a new attempt count. A fix merged by a non-owner escalates again. Already-created items aren't duplicated.
- FR-17 AC5: no handler runs, and every write is by the loop identity.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.1 (`MaterialiseWorkflow` lives "from approval to done or abandon"): the workflow ID `plan/<project>/<plan-key>` is kept for the plan's whole life, but each workflow run covers one materialise run, from its start to `materialised` or `materialise_escalated`, as `MintWorkflow` does (#158 D2). While the plan waits for the owner, the project holds its state (`ProjectState.Plans`), detects the fix and starts the next run. Reading: one run per materialise run keeps fix detection in the supervisor, which already polls the code host, and needs no long-lived waiting workflow; the abandon path (T7) acts on the project's state.
- **D2** [gap] FR-17 AC8, D33: a plan fix is detected by the supervisor's poll, which reads `PlanAt` for each plan in `materialise_escalated` and reports a fix when the latest commit differs from the commit the plan last saw (the one materialise read, or the one the proposal merge brought in). Its merger decides: an owner starts materialise, anyone else (or a direct push, with no merged change) escalates again. A plan whose seen commit is unknown (its run crashed before reading the plan) takes the current commit as seen without acting on it. Why: the specs say a merged fix restarts materialise but not how it is found; the change feed gives no file list.
- **D3** [gap] FR-17 AC8, FR-12 AC4: when the poll reports a proposal merge and the plan's latest change on the base is already a later change, that change is reported right after the merge as a plan fix, so it is decided once the merge has been. Why: a fix merged within one poll interval of the proposal would otherwise be missed or taken as the proposal.
- **D4** [gap] FR-17 AC8, #155 D6: for a change to the plan pushed straight to the base branch (no merged change), the escalation names the commit SHA as the merge. Why: `PlanEscalation.Merge` names a change, and a direct push has none.
- **D5** [ambiguity] Issue #159 ("Escalations … comment why"), #155 D11: escalations mark the proposal `needs-owner` and notify, and post no comment, as #155 D11 settled. The notification names the plan, the reason and, for an invalid list, the first problems, and says to merge a fix to the plan directory or abandon the plan. Reading: `CodeHost` has no method for a loop comment on a change, and #155 D11 records that FR-10 AC1 asks for the marker and the notification only.
- **D6** [gap] INTEGRATION-SPEC §7, FR-17 AC2: a task item is created without `ready`, then its native dependencies are added, then `ready` is set. Why: created ready, it could be picked in the moment before its dependencies exist. A rerun writes dependencies and `ready` only to an item still in that first step, open with only its type marker (D13).
- **D7** [gap] TECHNICAL-SPEC §9, FR-17 AC3: materialise's keys are `plan/<project>/<plan-key>:task:<task-key>`, `…:dep:<task-key>:<blocking item>`, `…:ready:<task-key>` and `…:tracking`. They don't carry the run or attempt, so every run, and every restart after a fix, finds the items an earlier one created. `NewItem.Since` is the proposal's merge time (INTEGRATION-SPEC §8.2 "the plan's merge time").
- **D8** [gap] INTEGRATION-SPEC §7, FR-17 AC2: the tracking item's title is `Plan <plan-key>`, its body names the plan directory and the proposal and lists each task key with its item, and its `plan` record lists the tasks of the list materialise read. Items an earlier run created for tasks a fix later removed are left as they are and not listed. Why: §7 says the record lists every task item but not what the item says.
- **D9** [gap] FR-17 AC7, TECHNICAL-SPEC §6.5: a materialise run whose plan directory is not on the base branch (`PlanAt` not found) is `failed`, so it is retried. A port error the activity's own retries don't absorb, or a lost worker, is a crash, rerun with the same attempt (D42); the time limit is `stages.materialise`'s (#155 D9). Why: the specs define `failed` for materialise but not what causes it.
- **D10** [gap] TECHNICAL-SPEC §6.3, #155 D15: a materialise run asks the project for admission like a non-agent stage: a pause holds it, and it takes no daily-limit unit or WIP slot. Why: FR-10 AC3 pauses hold every stage start; FR-16 AC3 counts agent runs only.
- **D11** [gap] INTEGRATION-SPEC §8.3 (#156 D4): a plan file `PlanAt` returns without content (over 1 MiB) counts as larger than 64 KiB when it is a task body, and makes the list invalid when it is `tasks.yaml`. Why: the validator otherwise sees an empty file.
- **D12** [open] FR-12 AC4, FR-17 AC9, #155 D12, #158 D11: the `RecordPlan` record a reject or abandon writes on the proposal or tracking item, and its format, are still not written here; T7 (#160) owns abandon and the tracking-item close.
- **D13** [gap] FR-17 AC3, AC5, AC8 (review R3, R4): a rerun or a restart after a fix leaves an item an earlier run finished as it is: its title, body, type, dependencies and markers. An item counts as finished when it is closed or has any marker other than its type (materialise sets `ready` last, and the loop or the owner set the others later). An item a lost run created but didn't finish (open, only its type marker) is finished from the list this run reads, the fix included: its dependencies, then `ready`. Why: AC5 says materialise doesn't change task content, and AC8 only promises that created items keep their task keys; the spec never asks a fix to rewrite them. A finished item may already be claimed or closed, and §5.1 has the loop remove `ready` when it claims, so setting `ready` or adding dependencies again would undo that.
- **D14** [gap] TECHNICAL-SPEC §9 ("Markers are set-to-value"), review R4: the GitHub adapter's `SetMarker` keeps ignoring its idempotency key. A label carries no key to look up, and §9 defines a marker write as set-to-value, so the key can't tell a retry from a new write. Materialise therefore never relies on it to keep `ready` off a claimed or closed item; it checks the item instead (D13).

## Verification

Temporal testsuite with the fake adapter for every acceptance criterion; activity tests for ordering, keys and validation.

## Risks and open questions

- #161 changes ProjectWorkflow admission in parallel; this work touches only the poll, the plan events and the materialise start and end.

## Outcome

- Added the `Materialise` activity (`internal/workflows/materialise.go`), `MaterialiseWorkflow` (`materialisewf.go`), the supervisor's merge and plan-fix detection and the materialise start and end (`projectplan.go`, `supervisor.go`, `project.go`), and plan notifications (`adapter.go`). The mint plan check and materialise share `validateTasks` and the `#17` mapping (`externalRef`).
- The fake gained `CreatedItems()`, a test helper that lists items with their text, record, markers and dependencies.
- Deviation: the workflow ends at `materialise_escalated` instead of waiting there (D1); the project holds the plan and detects the fix. No proposal comment is posted (D5).
- Follow-ups: none filed; D12 is T7's.
