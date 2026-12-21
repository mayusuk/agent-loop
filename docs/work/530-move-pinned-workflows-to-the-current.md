# Work plan: Move pinned workflows to the current build when the server starts

**Issue:** [#530](https://github.com/mayusuk/agent-loop/issues/530) (feature)
**Branch:** `issue/530-move-pinned-workflows-to-the-current`
**Base:** `origin/main @ dba91a4` (checked before branching)
**Status:** In review (round 1 addressed)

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
3. **Projection.** A `workflow_moves` table records each move and each refused move: workflow ID, run ID, project and log item, from build, to build, time, outcome (`moved` or `replay_failed`) and the diverging event. `RecordMove` returns whether the row is new (key: workflow ID, from build, to build, outcome), which gates the once-only notification, and in the same transaction writes a new move as a decision in the item's or mint's log (D1).
4. **`internal/workflows/movepinned.go`** (review round 1: moved out of `cmd/agent-loop` so the live test runs it). `ListPinned` (the listing `api.TemporalWorkflows.Pinned` now wraps) returns the workflows it couldn't describe apart from the pinned ones. `MovePinned` lists the pinned workflows (types `ItemWorkflow`, `MintWorkflow`, `MaterialiseWorkflow` only), and for each one pinned to a build other than B: fetch, replay, move. It prints `moved <workflow> from <old> to <new>` or the refusal with the event and options, records the outcome, and notifies on a new refusal. An error reading or moving one workflow is printed and that workflow is left for the next start; an error listing them fails the start.
5. **`server start`** runs `workflows.MovePinned` after `setCurrentVersion` and before `startServerWorkflows`, with the deployment's notifier.
6. **Live test** (`AGENT_LOOP_LIVE=1`): an item started on build A is paused (an owner command signal), A's workers stop, B's start and become current. The owner's resume then waits, since the item gets no workflow task; after the replay check and the move to B, the waiting resume reaches it and it merges.

## Steps

- [x] 1. `ReplayCheck`, `ReplayError`, `FetchHistory`, `MoveToBuild` in `internal/workflows/upgrade.go`, with a replay test on a recorded history and on a changed copy. Tests first.
- [x] 2. `PinnedWorkflow.RunID`; projection `workflow_moves` and `RecordMove`. Tests first.
- [x] 3. `MovePinned` (first in `cmd/agent-loop/upgrade.go`, now `internal/workflows/movepinned.go`): moves, refusals, output, records, once-only notification, idempotent second start, auto-upgrade types never moved. Tests first with fakes.
- [x] 4. `server start` runs it before the project workflows start.
- [x] 5. Live dev-server test `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild`.
- [x] 6. Review round 1: moves logged as decisions (R1), describe failures as warnings (R2), failure-path tests (R3), live test through `ListPinned` and `MovePinned` (R4), recheck after the override (R5).

## Acceptance criteria

- Temporal testsuite or dev-server test: an item started on build A and blocked on a signal is moved to build B on start, and then gets workflow tasks and reacts to the signal. Named after the upgrade AC (FR-12 AC5).
- A history that fails replay against B is not moved. The start prints the item and the event, the owner gets one notification, and the board shows `build A` (T3).
- A second `server start` on B makes no further override calls and sends no notifications.
- Mint and materialise workflows are moved the same way as items.
- `ProjectWorkflow` and `DeploymentWorkflow` (AutoUpgrade) are never overridden.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.3 "Upgrades" ("logs a decision"), §10, FR-11 AC2: a move, and a refused move, is a row in `decisions`, so `agent-loop log` shows it: event `build_moved` (action `moved from build <old> to <new>`) or `build_move_refused` (action `stays on build <old>: <event>`), the item's last recorded state as both states, no rule, an empty tracker state and no stage result. It goes in the log of the item key for an item workflow, and of the mint ID for a mint (its `NextMintID` result in the history) or materialise workflow (`Plan.MintID` in its input), as planning decisions do; a mint whose history has no mint ID yet is logged nowhere. The server writes it with claim 0, which no workflow uses (claims and mint numbers start at 1), numbered after that workflow's earlier claim-0 rows, so it never takes a number the workflow writes, and the item's board row isn't touched. `workflow_moves` (workflow ID, run ID, project, item, builds, time, outcome, event) stays: its key makes each move one decision and each refusal one notification (D2). Review round 1 (R1): the first version kept moves out of `decisions`.
- **D2** [ambiguity] TECHNICAL-SPEC §6.3 "notifies the owner once per workflow and build": read as once per workflow, its pinned build and the server's build. A later release that also can't take the workflow over notifies again; a second start of the same release doesn't. The row is recorded before the notification is sent, so a failed notification is printed and not retried (at most once).
- **D3** [gap] TECHNICAL-SPEC §6.3: the "event that diverged" is the history event type and the replay command it met, as the SDK reports them (for example `history event ActivityTaskScheduled (activity Renamed), replay command ScheduleActivityTask (activity RecordDecision)`); for any other replay error, its first line. Why: the SDK's error carries no event ID.
- **D4** [gap] TECHNICAL-SPEC §6.3, §11 `server start`: a move prints `moved <workflow> from <old> to <new>` on stdout. A refusal prints, also on stdout and on every start while it lasts, `can't move <workflow> from build <old> to <new>: its history doesn't replay on <new>: <event>. Run an agent-loop <old> worker until it ends, or abort it (agent-loop item abort <item>).` For a mint or plan workflow, which has no abort command, the sentence ends after "until it ends.". The notification carries the same text, with reason `build_replay_failed`, the workflow's project, and the item key for an item.
- **D5** [gap] TECHNICAL-SPEC §6.3: a failure to list the pinned workflows stops `server start` (exit 1), so an upgrade never silently strands items. A workflow the list returns but that can't be described is a warning (`agent-loop server start: warning: can't read <workflow>: <error>. If it is pinned to another build, it stays there; the next start tries again.`) and the others still move (review round 1, R2); the board and `host check` still fail on it, since they can't say what waits without it. A failure to read, replay-check (other than a divergence) or move one workflow is printed as a warning on stderr (`agent-loop server start: warning: can't check|move <workflow> ...: <error>. It stays on build <old>; the next start tries again.`), that workflow is left on its build without a notification, and the next start tries again.
- **D6** [gap] TECHNICAL-SPEC §6.3: the move runs after this build is made the deployment's current version and before the project workflows get their config signal. Why: a pinned override to B needs B's version to exist. Server start builds the deployment's notifier for this and doesn't print its warnings (desktop off outside macOS), since the worker already prints them.
- **D7** [open] TECHNICAL-SPEC §14 tier 1: `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild` isn't in the release gate's tier 1 list; #531 adds `TestLiveTemporal_Upgrade` there and can take this one in or replace it.
- **D8** [gap] TECHNICAL-SPEC §6.3: a worker of the old build that still runs (another host not yet upgraded) can add to the history between the replay check and the override. After the override, server start reads the history again and finds the override's `WorkflowExecutionOptionsUpdated` event: right after the checked events, nothing changed; otherwise (or with no such event) the whole history is replayed again. If that fails, the workflow is moved back to its old build with an override and refused as in D4; if it can't be read again, the move stands with a warning (`can't check <workflow> again after moving it to build <new>`). Why: it costs one history read per move and closes the gap for every task the old build completed before the override. A task the old build had started before the override and completes after the second read is not caught; it fails on B as a workflow task failure that the next start doesn't see. Review round 1 (R5).

## Verification

Standard checks. The live test runs with `AGENT_LOOP_LIVE=1 go test ./internal/workflows -run TestLiveTemporal_FR12AC5` against a dev server it starts; run it once locally before shipping.

## Risks and open questions

- Versioning overrides are a public preview API; the live test fails if the override stops making the workflow run on B.
- A workflow that continues as new between the history read and the override: the override names the read run ID, so it fails for the old run and the next start retries.

## Outcome

Done as planned. `internal/workflows/upgrade.go` has `FetchHistory`, `ReplayCheck` (a `*ReplayError` naming the diverging event, D3) and `MoveToBuild` (pinned override). `api.PinnedWorkflow` carries its run ID. The projection records moves and refusals once in `workflow_moves` and as decisions in the item's or mint's log (D1). `internal/workflows/movepinned.go` `MovePinned` moves the workflows that replay, prints and records each move, refuses the others with the event and options and notifies once (D2, D4), leaves a workflow it can't describe, read or move for the next start (D5), and checks each moved history again after the override (D8). `server start` runs it after making its build current and before the project workflows get their config (D6).

Tests: `TestFR12AC5_ReplayCheck*`, `TestFR12AC5_DivergedEventNamesExtraAndMissingCommands`, `TestFR12AC5_FetchHistoryReadsTheWholeRun`, `TestFR12AC5_MoveToBuildSetsAPinnedOverride` (SDK mock client), `TestFR12AC5_RecordMoveLogsEachMoveOnce`, `TestFR12AC5_MoveIsADecisionInTheItemsLog`, `TestFR12AC5_ServerStartMovesPinnedWorkflows` (moves, refusal, one notification, log entries, second start, auto-upgrade types), `TestFR12AC5_ServerStartLeavesAWorkflowItCantReachForTheNextStart`, `TestFR12AC5_RefusalNamesTheWorkflowsProject`, `TestFR12AC5_TemporalMoverReplaysTheRunItMoves`, `TestFR12AC5_MoveGoesInTheMintsLog`, `TestFR12AC5_ListPinnedKeepsDescribeFailuresApart`, `TestFR12AC5_FailedNotificationIsPrintedAndNotRetried`, `TestFR12AC5_FailedRecordIsAWarning`, `TestFR12AC5_WorkflowThatChangedOnItsOldBuildIsMovedBack`, and the live `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild`, which passed locally on a dev server (`AGENT_LOOP_LIVE=1`, 18 s).

Deviations: none. Not covered by a unit test: the few lines in `runServerStart` that build the notifier and call `MovePinned`, since `server start` needs a real Temporal server. No follow-up issues; the cross-version corpus and the tier 1 upgrade test are #531.

Review round 1 (PR #561): changes for all five findings. R1: moves and refused moves are decisions in the item's or mint's log (D1 rewritten, no longer a departure). R2: a workflow that can't be described is a per-workflow warning (`ListPinned` returns failures apart, D5). R3: tests for a failed notification (`TestFR12AC5_FailedNotificationIsPrintedAndNotRetried`) and failed records (`TestFR12AC5_FailedRecordIsAWarning`). R4: `MovePinned`, `TemporalMover` and `ListPinned` moved to `internal/workflows/movepinned.go`, and the live test now goes through `ListPinned` (item listed on A with its run, then on B) and `MovePinned` (move printed, logged, second start does nothing); passed locally on a dev server. R5: the history is read again after the override and the workflow moved back if the old build's late events don't replay (D8, `TestFR12AC5_WorkflowThatChangedOnItsOldBuildIsMovedBack`). No pushbacks.
