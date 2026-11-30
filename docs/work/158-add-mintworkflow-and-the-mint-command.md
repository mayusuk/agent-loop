# Work plan: Add MintWorkflow and the mint command

**Issue:** [#158](https://github.com/mayusuk/agent-loop/issues/158) (feature)
**Branch:** `issue/158-add-mintworkflow-and-the-mint-command`
**Base:** `origin/main @ 628f3dd` (checked before branching)
**Status:** Done

## Summary

Adds `MintWorkflow` (`mint/<project>`), driven by `core.DecidePlan`, and the owner's `agent-loop mint <project>`. The command goes through the `Mint` API call to an Update on `ProjectWorkflow`, which checks `core.MintAllowed` against the project's planning state and starts the workflow, or answers with the refusal reason. The mint run takes a daily-limit unit but no WIP slot, is retried and rerun after a crash as FR-16 AC1 and D42 say, escalates to `mint_escalated` with a notification, and is recorded in a new `plans` projection table. The board shows a running or escalated mint.

## Context

- Plan `docs/plans/2026-11-25-v0-2-minter-materialise-and-multiple.md`, task T5 and D6. TECHNICAL-SPEC §6.1 (`MintWorkflow`: one per mint run, its ID guarantees one minter), §6.3 (admission), §6.5 (time limits, crashes), §10 (`plans`), §11 (`agent-loop mint` → `Mint`).
- PRODUCT-SPEC FR-9 AC1, AC5, AC6; FR-10 AC1, AC4; FR-11 AC1; FR-16 AC1, AC3; FR-18 AC1; §6 (planning edges), D5.
- Built on: T2 (`DecidePlan`, `MintAllowed`; #155 D7, D8, D10, D14, D15), T4 (`NextMintID`, the mint stage in `RunStage`, `StageRequest.MintID`; #157 D2, D3), the item workflow's admission and stage run (`internal/workflows/item.go`), `ProjectWorkflow` (`project.go`).
- Agent-run slots (T8, #161) aren't in yet, so admission is `granted` or `waiting_limit`.

## Approach

- **ProjectWorkflow** gains planning state, carried across continue-as-new: `Minting` (the running mint's workflow and run ID), `LastMint` (the plan of the last mint that didn't propose: `mint_escalated`, `complete`, or refused) and `Plans` (plans with a proposal: `plan_proposed` now, and materialise states once T6 lands). An Update `mint` checks, in order, that the minter is enabled and then `MintAllowed` (paused project or deployment, running minter, planning states, daily limit). If allowed, it starts `MintWorkflow` as a child (ID `mint/<project>`, conflict *fail*, reuse *allow duplicate*, parent close *abandon*) with `LastMint` as its prior plan state (#155 D8). A start refused by the workflow ID answers `minter_running` (FR-9 AC6). A signal `mint_ended` from the mint carries its final plan state and clears `Minting`. Continue-as-new waits for running Update handlers. Admission requests marked `Mint` count a daily-limit unit like an agent stage, aren't put in the day-boundary wait list and are held by a pause like any other.
- **MintWorkflow**: `NextMintID` once, then `MintRequested`, then each `RunStage` action runs as admission (refused → `DailyLimitReached`), `RunStarted`, `RunStage` on the mint stage's capability queue with `StageRequest.MintID`, `RunFinished`, and the event back to `DecidePlan`. Timeouts and crashes map as in the item workflow. Actions: `Notify` (a mint notification), `MarkProposal` (label on the proposal), `RecordDecision` (decision plus `plans` row), `Wait`, `EndPlan`. It ends when no run is pending: `plan_proposed`, `mint_escalated`, `complete` or refused, always signalling `mint_ended`.
- **Projection**: a `plans` table keyed by project and mint ID; `RecordPlanDecision` writes the decision (workflow `mint/<project>`, the mint number as claim, the mint ID as item) and the plan row in one transaction.
- **API and CLI**: a `Mint` RPC; `Workflows.Mint` sends the Update. A refusal is `FailedPrecondition` naming the reason. `agent-loop mint <project>` prints the workflow ID or the reason; the "(v0.2)" mark goes. The board's project row gains the mint (`minting` or `mint_escalated` with its reason, and open proposals), printed in the project's header.

## Steps

- [x] Projection `plans` table and `RecordPlanDecision`, with tests.
- [x] `MintWorkflow`, the project's planning state, the `mint` Update and the `mint_ended` signal, with Temporal testsuite tests.
- [x] `Mint` API call, `agent-loop mint`, the board's mint line, help text, with tests.
- [x] Outcome, verify, ship.

## Acceptance criteria

- FR-9 AC1: `agent-loop mint` refuses, with its reason, during an open proposal, a running or escalated materialise, another mint, a paused project, or a reached daily limit. It never starts on its own.
- FR-9 AC6: a second start while a mint runs is refused by the workflow ID.
- FR-16 AC3: a mint run uses a daily-limit unit and doesn't take a WIP slot.
- FR-10 AC4 and FR-18 AC1: `needs_owner` and exhausted retries go to `mint_escalated` and notify. `mint` again leaves `mint_escalated`.
- FR-11 AC1: `agent-loop board` shows a running mint.
- NFR-1: a worker crash during mint reruns it with the same attempt number (Temporal testsuite).

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.1, §11, FR-9 AC1: the `Mint` API call is a Temporal Update `mint` on `ProjectWorkflow`, which checks `MintAllowed` against the planning state it holds and starts `MintWorkflow` as its child, so the check and the start can't race another mint or a plan change. The Update handler is set before the workflow first blocks and waits until the state is built, so a mint sent as the project starts isn't rejected as unknown (found by the live check, review R7). The Compose stack's dynamic config turns workflow Update on, and the live Temporal check sends one. Why: §11 says only that `Mint` starts the workflow or says why not; a check in the API from a query could race the project's state.
- **D2** [gap] TECHNICAL-SPEC §6.1 ("one per mint run"), #155 D8: `MintWorkflow` ends when its mint run ends: at `plan_proposed`, `mint_escalated`, `complete`, or refused by the daily limit. It signals `mint_ended` with the plan state to the project, which keeps a proposed plan in `Plans` and any other in `LastMint`. A later `mint` passes `LastMint` to the new workflow, so a plan in `mint_escalated` or `complete` continues (decision numbers and keys carry on) with a new mint ID from `NextMintID`. Why: one workflow per run keeps the ID guard of FR-9 AC6 meaningful, and "mint again leaves `mint_escalated`" then needs the state outside the ended workflow.
- **D3** [gap] FR-9 AC1, AC2: `mint` is refused with `minter_disabled`, checked before the FR-9 AC1 reasons, when the profile has no `source_of_truth` or no `mint` stage command. Why: "`source_of_truth`: none (minter disabled)" (TECHNICAL-SPEC §13) names no refusal.
- **D4** [gap] FR-9 AC6: `ProjectWorkflow` counts a minter as running from the start it made until a `mint_ended` signal from that same run (matched by run ID), and a start Temporal refuses for the running `mint/<project>` workflow is `minter_running` too. A mint workflow that ends without signalling, failed or not, clears the flag when the project sees its child end (same project run only). Because a mint can also end unseen (terminated, timed out, or its signal lost after the project continued as new), the flag alone never refuses: when `minter_running` from the flag is the only reason `MintAllowed` gives, the Update tries the start, and the workflow ID refuses it (`minter_running`) only while `mint/<project>` really runs; a refused start keeps the earlier flag. Why: the ID is the guarantee, the flag keeps the refusal reason exact, and a lost signal must not refuse every later mint (review R4).
- **D5** [gap] FR-16 AC3, TECHNICAL-SPEC §6.3: a mint run asks the project for admission like an agent stage (a daily-limit unit, held by a pause, §6 paragraph 2). It isn't one of the project's items: it takes no WIP slot and isn't woken at the day boundary, because a refusal ends the mint (#155 D10). Its stage run is recorded in `stage_runs` with the mint ID as the item, so the day's count rebuilt from `stage_runs` includes it.
- **D6** [gap] TECHNICAL-SPEC §10 (`plans`): `plans` has one row per mint, keyed by project and mint ID, with the plan key, state, proposal, created items (JSON), escalation or refusal reason, decision number and update time. A mint that continues an escalated plan writes a new row for its mint ID; the old row keeps the state its mint ended in. A planning decision goes in `decisions` with workflow ID `mint/<project>`, the mint number as the claim and the mint ID as the item, so `agent-loop log mint-<n>` shows it. Why: §10 lists the columns but no key, and a plan has no key until mint is done.
- **D7** [gap] FR-9 AC1, TECHNICAL-SPEC §11: a refused `mint` exits 1 and prints `agent-loop mint: mint refused (<reason>): <explanation>`; a started one prints `Started mint/<project>` and exits 0. The API answers a refusal with `FailedPrecondition`. Why: the spec says only that the command says why.
- **D8** [gap] FR-11 AC1, FR-10 AC1: the board shows a project's planning in its header line: `minting` while a mint runs, `mint_escalated (<reason>, mint-<n>)` for a mint waiting for the owner, and `plan_proposed (<plan key>, mint-<n>, proposal <ref>)` for each open proposal (the API's `ProjectBoard.plans`). Why: FR-11 AC1 says the board shows minting in progress, not how; the full plans view is T7.
- **D9** [gap] FR-11 AC3, FR-10 AC1: mint notifications name the mint (`Mint mint-<n>: …`) instead of an item, with the escalation reason text when there is one, and for `mint_refused` and `complete` a fixed sentence. The notification's reason is the escalation reason, or the event (`mint_refused`, `complete`) otherwise. Why: the notifier's item messages assume an item.
- **D10** [ambiguity] FR-9 AC1, FR-16 AC3: "its daily limit is reached" includes the daily spend limit (`limits.daily_spend`), as for items: the refusal reason is `daily_limit` for either. Reading: FR-16 AC3 makes the spend limit part of the daily limit.
- **D11** [gap] FR-9 AC1, FR-12 AC4, FR-17 AC1: the project keeps a proposed plan in its planning state as `plan_proposed`, and its supervisor poll reports closes without merging of those proposals (`PollRequest.Proposals`, `PollReport.ProposalsClosed`). The project decides each with `DecidePlan`: a close by an owner or another human account rejects the plan (#155 D5), so the decision and the `plans` row record `plan_rejected`, the plan leaves the planning state and `mint` is allowed again; a close by the coder, reviewer or loop identity is recorded as ignored and the plan stays proposed. The `RecordPlan` record on the proposal is not written yet: its format is T6/T7's (#155 D12). Owner merges of a proposal stay for T6 (#159), so until then a merged proposal keeps `mint` refused with `open_proposal`. Why: `DecidePlan` already handles the close, and without it the first proposal refuses every later mint; the main agent ruled this sequencing on review R5 (no product change).

## Verification

Standard checks; `go test -race -count=1 -run 'TestFR9|TestFR16AC3_Mint|TestFR10AC4_Mint|TestFR18AC1_Mint|TestNFR1_Mint|TestFR11AC1_Mint' ./internal/workflows/ ./internal/api/ ./cmd/agent-loop/ ./internal/projection/`.

## Risks and open questions

- T6 must move a plan in `Plans` through materialise and remove ended plans (D11).
- Updates need a Temporal server with workflow Update enabled (on by default in current servers and the dev server).

## Outcome

Done as planned:
- `internal/projection/plans.go`: the `plans` table and `RecordPlanDecision` (decision plus plan row in one transaction).
- `internal/workflows/mintwf.go`: `MintWorkflow`, its admission, the `RecordPlanDecision` activity. `item.go`'s stage run is factored into `stageRun`, shared by items and mints, with the same commands in the same order (the replay tests pass).
- `internal/workflows/projectmint.go`: the `mint` Update and the `mint_ended` signal on `ProjectWorkflow`; `project.go` carries the planning state and waits for Update handlers before continue-as-new.
- `Mint` RPC, `agent-loop mint`, the board's planning waits, and `MintEnabled` from the profile.

Deviation: a mint that ends before its start returns to the Update handler (its `mint_ended` signal comes first) frees the minter at once; found by the FR-9 AC6 test (D4). No follow-up issues filed; D11 is T6/T7's scope.

Review round 1 (PR #201): every comment led to a change, none pushed back. R1-R3: tests for the mint time limit, the fourth crash, `complete` then `mint`, and the spend limit. R4: a stale minter flag no longer refuses (D4). R5: a proposal closed by a human rejects the plan in T5 (D11, sequencing ruled by the main agent). R6: the `daily_limit` text names runs or spend. R7: the live check sends the mint Update, which found and fixed an Update rejected as the project starts (D1). R8: plans ordered by mint number.
