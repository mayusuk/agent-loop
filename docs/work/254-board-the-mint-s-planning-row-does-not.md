# Work plan: Board: the mint's planning row does not show the capable_host wait (FR-14 AC2)

**Issue:** [#254](https://github.com/mayusuk/agent-loop/issues/254) (bug)
**Branch:** `issue/254-board-the-mint-s-planning-row-does-not`
**Base:** `origin/main @ db20aa6` (checked before branching)
**Status:** Done

## Summary

The board's planning row for a running mint now shows `capable_host <caps>` while the mint run waits for a capable host, as item rows do (FR-14 AC2, FR-11 AC4).

## Context

Cause: the capable-host check ran only over item rows. The mint run is recorded as a stage run under the mint ID, not in `items`, and `boardPlans` set only the slot wait.

## Approach

Add `projection.DB.StageQueued(project, stage)` (the newest run of the stage is unended with no host) and use it in `api.Board`: when a mint is running, not waiting for a slot, its run is queued and no healthy host has the `mint` stage caps, set the minting plan row reason to `CapableHostWait`. The slot wait keeps precedence (#161 D7).

## Steps

- [x] Failing test `TestFR14AC2_BoardShowsTheMintsCapableHostWait`, then the fix.

## Acceptance criteria

- Planning row reason is `capable_host agent,x` for a queued mint run with no capable healthy host; empty otherwise.

## Decisions

- **D1** [gap] FR-14 AC2: The slot wait takes precedence over the capable_host wait on the planning row, as on item rows. Why: the slot is taken before the stage queues for a host.
- **D2** [gap] FR-14 AC2, #162 D3: the mint's planning row finds the queued mint run by the mint ID the board shows as `minting`: the project records it in `RunningMint.MintID` when the mint's admission request arrives (before RunStarted, so also while paused or held), and the board reads the newest run recorded under that ID. A mint has no items row. Why: a run left unended by a terminated mint (mint run rows are never marked ended when a mint is terminated: only a worker's RunFinished does that) must not show a wait for a later mint, even when the current mint has no run yet. The row shows no wait until the mint's ID is known. Superseded by #262 D1 and D2: the board finds the run by the admitted run ID in `RunningMint.StageRunID`, not by mint ID.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done. Review round 1: R1 fixed (StageQueued reads the newest run of the board's mint ID), R2 recorded as D2, R3 and R4 tests added, R5 fixed. No pushbacks. Decisions D1 and D2 are filed in spec issue #256.Review round 2: R1 fixed again (the board reads the newest run of the minting mint's ID, recorded from its admission), D2 corrected; R6 is CI pending only.
