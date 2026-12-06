# Work plan: Board: a mint that reuses a terminated mint's ID shows that mint's stale capable_host wait (follow-up from #257 R7)

**Issue:** [#262](https://github.com/mayusuk/agent-loop/issues/262) (bug)
**Branch:** `issue/262-board-a-mint-that-reuses-a-terminated`
**Base:** `origin/main @ 83b462f` (checked before branching)
**Status:** Done

## Summary

The board looked up the running mint run by mint ID, which is provisional and reused after a terminated mint. It now looks the run up by the admitted run ID, recorded in `RunningMint.StageRunID` when the project grants the mint run.

## Context

Root cause: `StageQueued` read the newest `stage_runs` row for the mint ID. A terminated mint-1 leaves an unended host-less row, and the next mint-1 (held, no run yet) saw it.

## Approach

`RunningMint.StageRunID` set in `projectWF.reply` on a granted mint admission; `projection.RunQueued(project, runID)` replaces `StageQueued`; the board uses both. New fields are `omitempty`; the mint run ID's execution part is behind a `GetVersion` (D2), so histories replay.

## Steps

- [x] Test: stale mint-1 row and a held mint-1 with no run shows no wait.
- [x] Record the admitted run ID; look up by run ID.

## Acceptance criteria

- A held mint reusing a terminated mint's ID shows no capable_host wait.
- A mint with its own queued run still shows the wait.

## Decisions

- **D1** [gap] FR-14 AC2, #254 D2 (spec issue #256): the mint's planning row finds the queued mint run by the admitted run ID, `AdmitRequest.RunID`, which the project records in `RunningMint.StageRunID` when it grants the run (not at the request). The row shows no wait until then, so also while held, waiting for a slot or at the daily limit. Why: mint IDs are provisional and a terminated mint's ID is reused, so a lookup by mint ID could find the terminated mint's unended host-less row. This replaces #254 D2's lookup by mint ID.
- **D2** [gap] FR-14 AC2, INTEGRATION-SPEC §4.1 (`run_id`): a mint stage's run ID names the mint's MintWorkflow execution: `<workflow>#<mint ID>:mint:<attempt>:<starts>@<Temporal run ID>`, set by `MintRequested.Exec` (`PlanState.Exec`) behind `workflow.GetVersion("mint-run-id-per-execution")`. Why: a terminated mint sends no MintEnded, so the next mint reuses its mint ID and, without the execution, its first run's ID. Its RunStarted would then be a no-op on the terminated run's row, which can keep a host, started_at and ended_at, so the board and a DailyCount rebuild would read the wrong row (review R1). A mint that started before the change keeps its recorded run IDs, so it still matches its admission replies on replay. Nothing else parses the run ID: idempotency keys use `<workflow>#<mint ID>:<verb>:<seq>`, and stage_runs and the API look runs up by the whole ID. Materialise run IDs are unchanged. Recorded in `mint_run_id_per_execution.json`. INTEGRATION-SPEC §4.1 gives the planning `run_id` as `<workflow id>#<mint id>:<stage>:<attempt>:<start>`; the spec needs the `@<Temporal run ID>` suffix added for mint runs.

## Verification

Full local checks; replay of internal/workflows/testdata/histories (part of go test), including `mint_run_id_per_execution.json`.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Review round 1: R1 fixed (D2, version-guarded execution in the mint run ID, new replay history), R2 fixed (`TestFR14AC2_GrantingTheMintRunRecordsItsRunID`), R3 fixed (spec issue #256 D2 and the #254 work plan note), R4 fixed (comments).
