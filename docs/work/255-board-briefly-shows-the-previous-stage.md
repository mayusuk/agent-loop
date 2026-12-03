# Work plan: Board briefly shows the previous stage while the next stage's run is queued (from #239 D5)

**Issue:** [#255](https://github.com/mayusuk/agent-loop/issues/255) (bug)
**Branch:** `issue/255-board-briefly-shows-the-previous-stage`
**Base:** `origin/main @ db20aa6` (checked before branching)
**Status:** Done

## Summary

The decision record and the start of the run it schedules are written in one SQLite transaction, so `agent-loop board` never shows the previous stage with the next stage queued (FR-11 AC1). Owner ruling on #239 D5.

## Context

Root cause: the item workflow's `RecordDecision` activity ran after the stage task was started, and the task's `RunStarted` activity wrote the `stage_runs` row separately. The board query reads `items.state` and the unfinished run with no host as the queued stage, so a run start that landed first showed (old state, new queued stage).

## Approach

`projection.StartRunWithDecision` writes the decision (as `RecordDecision` does, idempotent) and the run in one transaction. The `RunStartedWithDecision` activity carries the decision that scheduled the stage; `stageRun` uses it behind `workflow.GetVersion("run-start-with-decision")`, so recorded histories (which have no marker) keep the old `RunStarted` call and replay. The run is still recorded at admission, so the daily count and queued-stage timing are unchanged. The workflow's own `RecordDecision` that follows is then a no-op. Mint stages keep `RunStarted`.

## Steps

- [x] Projection: `StartRunWithDecision` and a test of the board.
- [x] Workflow: `RunStartedWithDecision`, version gate, test that each run start comes with its decision.
- [x] Recorded histories still replay.

## Acceptance criteria

- FR-11 AC1: the board row moves straight from the old stage to the queued next stage (`TestFR11AC1_RunStartMovesTheBoardRowWithItsDecision`, `TestFR11AC1_RunStartComesWithItsDecision`).

## Decisions

- **D1** [gap] FR-11 AC1: the run's start is written with its decision at admission, not at decision time. Why: writing it at decision time would count runs refused at the daily limit and leave rows that never end.
- **D2** [gap] FR-11 AC1: stages of the mint workflow are not changed: their decisions don't go through the item board path. Why: out of the issue's scope.

## Verification

`go test -race ./internal/projection ./internal/workflows` (includes replay of `testdata/histories`); the standard checks.

## Risks and open questions

None.

## Outcome

Done as planned. Run start and decision share one transaction behind a GetVersion gate; recorded histories replay. No follow-ups.

Review round 1: R1 added `TestFR11AC1_RunStartMovesTheBoardRowWithItsDecision`; R2 added tests for the already-recorded, invalid-run and rollback paths; R3 recorded `item_claim_to_merge_run_start.json` for the new GetVersion path (the old history stays for workflows from before it). No pushbacks.
