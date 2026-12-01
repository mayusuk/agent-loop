# Work plan: Add MaterialiseWorkflow

**Issue:** [#159](https://github.com/mayusuk/agent-loop/issues/159) (feature)
**Branch:** `issue/159-add-materialiseworkflow`
**Base:** `origin/main @ f9e5c0a` (checked before branching)
**Status:** Done

## Summary

Adds `MaterialiseWorkflow` (`plan/<project>/<plan-key>`), one long-lived workflow per plan from the owner's approval until the plan is done or abandoned. It turns an owner-merged plan proposal into ready task items, their native dependencies and one tracking item, as the loop identity and with no handler (FR-17). In `materialise_escalated` it stays and waits; the project's poll sends it the plan's latest version, and a version it hasn't seen is a fix it decides with `DecidePlan`.

## Context

- PRODUCT-SPEC FR-17 AC1–AC8, FR-12 AC4 (plan-proposal rows), FR-13 AC7, §6 planning states, D33.
- INTEGRATION-SPEC §6.1 (`task`, `plan` records and their lookup from the plan's merge time), §7 (task list and how items are created), §8.2 (`CreateItem`, `AddDependency`), §8.3 (`PlanAt`, #156).
- TECHNICAL-SPEC §6.1 (`MaterialiseWorkflow`), §9 (idempotency keys), §10 (`plans`).
- Plan `2026-11-25-v0-2-minter-materialise-and-multiple.md`: Approach "Materialise", T6, D5.
- Builds on: `core.DecidePlan` (#155; D1 `materialised`, D4, D6, D9, D11), `CodeHost.PlanAt` (#156 D1–D4), `tasklist.ValidateTasks` (#154), the `#17` → `17` ref mapping (#166 D3), `MintWorkflow` and the project's planning state (#158 D2, D4, D11).
- Rules: the core stays pure; every write has an idempotency key; tests use the fake and Temporal's testsuite.

## Approach

**Project supervisor (`project.go`, `projectplan.go`, `supervisor.go`).**
- `Poll` reports merges of the open proposals it is given (`PollReport.ProposalsMerged`). The project decides each with `DecidePlan`: an owner's merge starts the plan's `MaterialiseWorkflow` with its first run; a non-owner's escalates (marker, notification, decision record, written by the project) and starts the workflow waiting.
- `Poll` also reads `PlanVersion` for each plan in `materialise_escalated` (`PollRequest.Watch`). The project sends each version to the plan workflow (`plan_version` signal) when it differs from the one it last sent.
- The plan workflow tells the project each state change (`plan_state`). A plan stays in `ProjectState.Plans` while it materialises or waits, so `MintAllowed` refuses with `materialise_unfinished`; a materialised one leaves.

**MaterialiseWorkflow (`materialisewf.go`).** One workflow per plan (D1). Each materialise run asks the project for admission (held by a pause, takes no daily unit), reads the plan's version, runs the `Materialise` activity on the core queue, and decides its result with `DecidePlan`. A crash reruns the same attempt, a timeout escalates, `failed` retries under FR-16 AC1. In `materialise_escalated` it waits for `plan_version` signals: a version it hasn't seen is a fix (D2), decided as `PlanFixMerged` (owner: restart with attempt 1; anyone else: escalate again). It continues as new after `PlanEventLimit` versions and decisions. T7 (#160) adds the abandon signal in the wait and the done path in `end()`.

**Materialise activity (`materialise.go`).** Reads `PlanAt(<plans_dir><key>)`; checks the merger is an owner; validates the whole list with `ValidateTasks` (shared with the mint check); then creates each task item in dependency order (`task` record, type marker), adds its native dependencies, sets `ready`, and finally creates the tracking item (`plan` marker, `plan` record). Every write has a key derived from the plan workflow ID and task key, and `CreateItem` looks back from the proposal's merge time, so a restart creates nothing twice.

**Notifications (`adapter.go`).** A plan notification names the plan and the problem, and tells the owner to merge a fix or abandon the plan.

## Steps

- [x] Materialise activity: read, approve, validate, create in order, track (with tests).
- [x] `MaterialiseWorkflow` and plan notifications (with tests).
- [x] Project supervisor: proposal merges, plan-fix detection, start and end of materialise (with tests).
- [x] Outcome, verify, ship.
- [x] Review round 1: long-lived plan workflow (D1), fix detection by signal (D2, D3), finished items left alone (D13, D14), one `#17` mapping, recorded replay histories.

## Acceptance criteria

- FR-17 AC1 and AC4: a proposal that is still open, or that was closed unmerged, creates nothing. Only an owner-merged proposal starts materialise.
- FR-17 AC2: each task becomes one ready item with its type and dependencies. The tracking item has `plan`, no type and no `ready`, and the supervisor never picks it.
- FR-17 AC3 and FR-12 AC2: killing the worker mid-materialise and restarting creates every item exactly once (Temporal testsuite with the fake adapter).
- FR-17 AC6: an invalid list creates nothing and escalates, naming the problem.
- FR-17 AC8: an owner-merged fix restarts materialise with a new attempt count. A fix merged by a non-owner escalates again. Already-created items aren't duplicated.
- FR-17 AC5: no handler runs, and every write is by the loop identity.

## Decisions

- **D1** [conflict] TECHNICAL-SPEC §6.1 (`MaterialiseWorkflow` lives "from approval to done or abandon"), review R2: one long-lived workflow `plan/<project>/<plan-key>` per plan, from approval until the plan is done or abandoned. In `materialise_escalated` it stays alive and waits; when an owner-merged fix to the plan lands (FR-17 AC8) it is told (D2) and runs materialise again for the changed plan, and a non-owner's fix escalates again. A proposal a non-owner merged also starts it, waiting. It continues as new so its history stays bounded, and it is where T7 (#160) records reject, abandon and done. Owner: ruling of 2026-11-30, follow §6.1 as written, replacing the earlier one-run-per-materialise reading; no spec change is needed.
- **D2** [gap] FR-17 AC8, D33: the plan workflow is told of a fix by a signal from the supervisor's poll, not by its own `PlanAt` check. Each poll reads the latest version of every plan in `materialise_escalated` and sends it to that plan's workflow when it differs from the version last sent. The workflow keeps the version it has seen: the commit the last run read (read just before each run, and again from the run's report), or before any read the proposal that brought the plan in, or that the directory was missing. A version that differs from it is a fix, whatever happened to the earlier run (a missing directory, a timeout, a crash): its merger decides, an owner restarts materialise and anyone else (or a direct push) escalates again. Why: the poll already reads the code host every interval, so a waiting plan adds no timer or history of its own until its plan changes; the specs say a merged fix restarts materialise but not how it is found.
- **D3** [gap] FR-17 AC8, FR-12 AC4: a fix merged within one poll of the proposal is not missed. After an owner's merge, the first run reads the plan's latest version, which is that fix. After a non-owner's merge, the waiting workflow has seen only the proposal, so any later version counts as a fix. Why: the poll reports the proposal's merge, not the changes after it.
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

- Added the `Materialise` and `PlanVersion` activities (`internal/workflows/materialise.go`), `MaterialiseWorkflow` (`materialisewf.go`), the supervisor's proposal-merge detection, plan-version polling and the plan workflow start (`projectplan.go`, `supervisor.go`, `project.go`), and plan notifications (`adapter.go`). The mint plan check, materialise and `plan validate` share `validateTasks` and the `#17` mapping (`tasklist.ItemKey`).
- The fake gained `CreatedItems()`, a test helper that lists items with their text, record, markers and dependencies.
- No proposal comment is posted (D5).
- Review round 1: R2 and R1 led to the long-lived plan workflow (D1, owner ruling) with signal-based fix detection that keeps a seen version through missing directories and timeouts (D2, D3). R3 and R4 led to D13: a rerun leaves items an earlier run finished alone. R4's request for key-checked GitHub `SetMarker` was not done: a label carries no key, and TECHNICAL-SPEC §9 makes markers set-to-value (D14). R5 added tests for the missing-directory, timeout, direct-push, continue-as-new, poll and D13 paths, and recorded replay histories of the plan workflow. R6 moved the `#17` mapping to `tasklist.ItemKey`.
- Follow-ups: none filed; D12 is T7's.
