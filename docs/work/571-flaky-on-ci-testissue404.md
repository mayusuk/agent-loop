# Work plan: Flaky on CI: TestIssue404_ANeedsOwnerHandlerRunIsKept finds its kept result.json missing

**Issue:** [#571](https://github.com/mayusuk/agent-loop/issues/571) (bug)
**Branch:** `issue/571-flaky-on-ci-testissue404`
**Base:** `origin/main @ 9213da7` (checked before branching)
**Status:** Done

## Summary

The release gate could skip a handler run it should have kept: `keepRunOutputs` chose runs by comparing the directory's file system time with the process clock, and Linux stamps files with a clock that runs a few milliseconds behind. It now compares each run directory with a snapshot taken before the run started, so no clock is involved.

## Context

- TECHNICAL-SPEC §14 (run directory and kept logs): the gate keeps the non-`done` handler runs "that changed since the run started".
- **The issue's reading of the log is wrong.** The failed job (156615222103) printed three errors, not one. The first two say the tier's logs were only `[release-gate-logs/tier4-1/go-test.json]`, with neither `result.json` nor `run.log`. So nothing was removed after being kept: `keepRunOutputs` never kept the run.
- **Root cause.** `keepRunOutputs` skipped a directory whose mtime was before `start.Truncate(time.Second)`. Truncating leaves a margin of between 0 and 1 s, depending on where in the second the run started. Linux stamps files with the kernel's coarse clock, which is up to one tick (1 to 10 ms) behind `time.Now()`. A run that starts just after a second boundary and writes its directory within that tick gets an mtime in the previous second, and is skipped.
- **Reproduction.** The unmodified test, built for Linux and run in a container (1 CPU, stopped after 60 s), failed 8 times with the same three messages as CI.
- The fault is in the product code. In a live gate a handler run is written seconds after the start, so it is unlikely there, but the rule was still wrong. In the other direction, a failed run written up to 1 s before the start was kept as this run's.

## Approach

- `runoutputs.go`: `runDirTimes` records the mtime of each directory in `RunsDir` before the server starts. `keepRunOutputs` skips a directory only when it is in that snapshot with the same mtime. Both times come from the file system.
- `run.go`: take the snapshot where `started` was taken.
- Tests: the fixtures in `internal/releasegate` that ignored `os.WriteFile` and `os.Chtimes` errors now fail the test.

## Steps

- [x] Tests that fail because of the bug: a run stamped just before the start's second is kept; a run finished just before the start is not. Then the fix.
- [x] Check the ignored fixture errors in `internal/releasegate`.

## Acceptance criteria

- The test passes deterministically.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §14 (run directory and kept logs): a handler run "changed since the run started" when its directory is new, or its modification time differs from the one recorded just before the run's server starts. No clock is compared. If the results directory cannot be listed at the start, every non-`done` run of the project counts as changed, and the gate says so. Why: the spec does not say how a change is detected, and comparing file times with the process clock lost runs; keeping too much is better than losing a failed run's reason.

## Verification

The Linux stress run above, repeated on the fixed code.

## Risks and open questions

None.

## Outcome

Done as planned. `TestIssue571_ARunStampedJustBeforeTheStartIsKept` sets the clock 1 ms past a second and stamps the run 1 ms before it; `TestIssue571_ARunFinishedJustBeforeTheStartIsNotKept` covers the other direction. Both failed before the fix, the first with CI's symptom. On the fixed code the Linux stress run passed 20,000 of 20,000. `TestIssue571_AnUnlistableResultsDirAtTheStartLosesNoRun` covers D1's fallback.

Every test that uses `keepRunsRig`, and `TestIssue404_AFailedHandlerRunsOutputIsKeptRedacted`, had the same fault and is fixed by the same change. The ignored fixture write errors did not cause the failure; they are now checked throughout `internal/releasegate`.

`wf start`'s baseline failed on two timing tests in other packages (`TestNFR7AC1_DockerHandlerThatNeverExitsIsKilledAndRemoved`, `TestFR6AC2_AddressThresholdFromTheProfile`) while the Mac was under load. A second full run on the same clean commit passed, and so did CI on `main`, so the branch was created by hand.
