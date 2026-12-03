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

`RunningMint.StageRunID` set in `projectWF.reply` on a granted mint admission; `projection.RunQueued(project, runID)` replaces `StageQueued`; the board uses both. New fields are `omitempty`, and no commands or activities change, so histories replay.

## Steps

- [x] Test: stale mint-1 row and a held mint-1 with no run shows no wait.
- [x] Record the admitted run ID; look up by run ID.

## Acceptance criteria

- A held mint reusing a terminated mint's ID shows no capable_host wait.
- A mint with its own queued run still shows the wait.

## Decisions

- **D1** [gap] FR-14 AC2, #254 D2 (spec issue #256): the mint's planning row finds the queued mint run by the admitted run ID, `AdmitRequest.RunID`, which the project records in `RunningMint.StageRunID` when it grants the run (not at the request). The row shows no wait until then, so also while held, waiting for a slot or at the daily limit. Why: mint IDs are provisional and a terminated mint's ID is reused, so a lookup by mint ID could find the terminated mint's unended host-less row. This replaces #254 D2's lookup by mint ID.
- **D2** [open] FR-14 AC2: the run ID is built from the workflow ID, mint ID, stage, attempt and start count, so a reused mint ID gives the new mint's first run the same run ID as the terminated one's. Its start is then a no-op on the existing row. Why: making run IDs unique would change workflow histories; left as is, since after the grant the existing row stands for the same run.

## Verification

Full local checks; replay of internal/workflows/testdata/histories (part of go test).

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned.
