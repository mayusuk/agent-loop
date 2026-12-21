# Work plan: Move pinned workflows to the current build when the server starts

**Issue:** [#530](https://github.com/mayusuk/agent-loop/issues/530) (feature)
**Branch:** `issue/530-move-pinned-workflows-to-the-current`
**Base:** `origin/main @ dba91a4` (checked before branching)
**Status:** Done

## Summary

When `agent-loop server start` comes up on build B, before it starts the project workflows, it lists the open item, mint and materialise workflows pinned to another build, replays each one's recorded history against B's workflow code, and moves those that replay to B with a pinned versioning override. One that doesn't replay stays on its build: the server prints it with the event that diverged and the owner's options, and notifies the owner once. A second start moves and notifies nothing again. Closes #510.

## Context

- Owner decision on #510 (2026-12-20): move pinned workflows on start after a replay check; not drain, not AutoUpgrade. PRODUCT-SPEC FR-12 AC5 "Upgrades", D49 (a). TECHNICAL-SPEC §6.3 "Upgrades", §6.4 "Build wait", §11 `server start` row. Plan `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md` T4, D1, D2.
- #529 (merged) gives `api.TemporalWorkflows.Pinned` (open item, mint and materialise workflows with their pinned build, from visibility plus describe) and `api.Stranded`; a workflow whose replay fails keeps showing `build <id>` on the board through it.
- `cmd/agent-loop/serverstart.go`: starts the core-queue worker, `setCurrentVersion`, then `startServerWorkflows`. The move goes between them: after B is the current version (an override needs B to exist), before the project workflows start.
- `internal/workflows/replay_test.go` replays recorded histories with `worker.NewWorkflowReplayer` + `RegisterWorkflows`. A divergence comes back as `[TMPRL1100] nondeterministic workflow: history event is <Type>: (...), replay command is <Command>: (...)`, with no event ID.
- SDK v1.45: `client.UpdateWorkflowExecutionOptions` with `PinnedVersioningOverride{Version: WorkerDeploymentVersion{DeploymentName, BuildID}}`; `client.GetWorkflowHistory` iterator.
- Notifications: `notify.New(dep.Notifiers, ...)` builds the deployment's `ports.Notifier` (desktop on macOS; the tracker channel is a no-op).
- #531 records the cross-version corpus and adds the tier 1 upgrade test; this issue only makes the replay check testable.
- Rules: tests never call real Temporal unless `AGENT_LOOP_LIVE=1` (the dev-server test is live); tests named after the requirement (FR-12 AC5).

## Approach

1. **`internal/workflows/upgrade.go`.** `FetchHistory(ctx, c, id, run)` reads a run's whole history. `ReplayCheck(h, exec)` replays it against this build's `RegisterWorkflows`, and on failure returns a `*ReplayError` whose `Event` names the history event that diverged and the replay command it met (parsed from the SDK's mismatch message), or the first line of any other replay error. `MoveToBuild(ctx, c, id, run, build)` sets a pinned override to `agent-loop:<build>`.
2. **`api.PinnedWorkflow`** gets `RunID`, so the history read, the replay and the override all name the same run.
3. **Projection.** A `workflow_moves` table records each move and each refused move: workflow ID, run ID, from build, to build, time, outcome (`moved` or `replay_failed`) and the diverging event. `RecordMove` returns whether the row is new (key: workflow ID, from build, to build, outcome), which gates the once-only notification.
4. **`cmd/agent-loop/upgrade.go`.** `movePinned` lists the pinned workflows (types `ItemWorkflow`, `MintWorkflow`, `MaterialiseWorkflow` only), and for each one pinned to a build other than B: fetch, replay, move. It prints `moved <workflow> from <old> to <new>` or the refusal with the event and options, records the outcome, and notifies on a new refusal. An error reading or moving one workflow is printed and that workflow is left for the next start; an error listing them fails the start.
5. **`server start`** runs `movePinned` after `setCurrentVersion` and before `startServerWorkflows`, with the deployment's notifier.
6. **Live test** (`AGENT_LOOP_LIVE=1`): an item started on build A is paused (an owner command signal), A's workers stop, B's start and become current. The owner's resume then waits, since the item gets no workflow task; after the replay check and the move to B, the waiting resume reaches it and it merges.

## Steps

- [x] 1. `ReplayCheck`, `ReplayError`, `FetchHistory`, `MoveToBuild` in `internal/workflows/upgrade.go`, with a replay test on a recorded history and on a changed copy. Tests first.
- [x] 2. `PinnedWorkflow.RunID`; projection `workflow_moves` and `RecordMove`. Tests first.
- [x] 3. `movePinned` in `cmd/agent-loop/upgrade.go`: moves, refusals, output, records, once-only notification, idempotent second start, auto-upgrade types never moved. Tests first with fakes.
- [x] 4. `server start` runs it before the project workflows start.
- [x] 5. Live dev-server test `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild`.

## Acceptance criteria

- Temporal testsuite or dev-server test: an item started on build A and blocked on a signal is moved to build B on start, and then gets workflow tasks and reacts to the signal. Named after the upgrade AC (FR-12 AC5).
- A history that fails replay against B is not moved. The start prints the item and the event, the owner gets one notification, and the board shows `build A` (T3).
- A second `server start` on B makes no further override calls and sends no notifications.
- Mint and materialise workflows are moved the same way as items.
- `ProjectWorkflow` and `DeploymentWorkflow` (AutoUpgrade) are never overridden.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.3 "Upgrades", §10: a move or refused move is recorded in a new projection table, `workflow_moves` (workflow ID, run ID, from build, to build, time, outcome `moved` or `replay_failed`, diverging event), not in `decisions`. Why: a decision's number belongs to the workflow that wrote it, so a row the server wrote could collide with the workflow's next decision; and mint and plan workflows have no item to log under. Showing moves in `agent-loop log` is left open.
- **D2** [ambiguity] TECHNICAL-SPEC §6.3 "notifies the owner once per workflow and build": read as once per workflow, its pinned build and the server's build. A later release that also can't take the workflow over notifies again; a second start of the same release doesn't. The row is recorded before the notification is sent, so a failed notification is printed and not retried (at most once).
- **D3** [gap] TECHNICAL-SPEC §6.3: the "event that diverged" is the history event type and the replay command it met, as the SDK reports them (for example `history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity RecordDecision)`); for any other replay error, its first line. Why: the SDK's error carries no event ID.
- **D4** [gap] TECHNICAL-SPEC §6.3, §11 `server start`: a move prints `moved <workflow> from <old> to <new>` on stdout. A refusal prints, also on stdout and on every start while it lasts, `can't move <workflow> from build <old> to <new>: its history doesn't replay on <new>: <event>. Run an agent-loop <old> worker until it ends, or abort it (agent-loop item abort <item>).` For a mint or plan workflow, which has no abort command, the sentence ends after "until it ends.". The notification carries the same text, with reason `build_replay_failed`, the workflow's project, and the item key for an item.
- **D5** [gap] TECHNICAL-SPEC §6.3: a failure to list the pinned workflows stops `server start` (exit 1), so an upgrade never silently strands items; a failure to read, replay-check (other than a divergence) or move one workflow is printed as a warning on stderr (`agent-loop server start: warning: can't check|move <workflow> ...: <error>. It stays on build <old>; the next start tries again.`), that workflow is left on its build without a notification, and the next start tries again.
- **D6** [gap] TECHNICAL-SPEC §6.3: the move runs after this build is made the deployment's current version and before the project workflows get their config signal. Why: a pinned override to B needs B's version to exist. Server start builds the deployment's notifier for this and doesn't print its warnings (desktop off outside macOS), since the worker already prints them.
- **D7** [open] TECHNICAL-SPEC §14 tier 1: `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild` isn't in the release gate's tier 1 list; #531 adds `TestLiveTemporal_Upgrade` there and can take this one in or replace it.

## Verification

Standard checks. The live test runs with `AGENT_LOOP_LIVE=1 go test ./internal/workflows -run TestLiveTemporal_FR12AC5` against a dev server it starts; run it once locally before shipping.

## Risks and open questions

- Versioning overrides are a public preview API; the live test fails if the override stops making the workflow run on B.
- A workflow that continues as new between the history read and the override: the override names the read run ID, so it fails for the old run and the next start retries.

## Outcome

Done as planned. `internal/workflows/upgrade.go` has `FetchHistory`, `ReplayCheck` (a `*ReplayError` naming the diverging event, D3) and `MoveToBuild` (pinned override). `api.PinnedWorkflow` carries its run ID. The projection logs moves and refusals in `workflow_moves` (D1). `cmd/agent-loop/upgrade.go` `movePinned` moves the workflows that replay, prints and records each move, refuses the others with the event and options and notifies once (D2, D4), and leaves a workflow it can't read or move for the next start (D5). `server start` runs it after making its build current and before the project workflows get their config (D6).

Tests: `TestFR12AC5_ReplayCheck*`, `TestFR12AC5_DivergedEventNamesExtraAndMissingCommands`, `TestFR12AC5_FetchHistoryReadsTheWholeRun`, `TestFR12AC5_MoveToBuildSetsAPinnedOverride` (SDK mock client), `TestFR12AC5_RecordMoveLogsEachMoveOnce`, `TestFR12AC5_ServerStartMovesPinnedWorkflows` (moves, refusal, one notification, second start, auto-upgrade types, board's `build 0.4.0`), `TestFR12AC5_ServerStartLeavesAWorkflowItCantReachForTheNextStart`, `TestFR12AC5_RefusalNamesTheWorkflowsProject`, `TestFR12AC5_TemporalMoverReplaysTheRunItMoves`, and the live `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild`, which passed locally on a dev server (`AGENT_LOOP_LIVE=1`, 12 s).

Deviations: none. Not covered by a unit test: the few lines in `runServerStart` that build the notifier and call `movePinned`, since `server start` needs a real Temporal server. No follow-up issues; the cross-version corpus and the tier 1 upgrade test are #531, and showing moves in `agent-loop log` is D1's open part.
