# Work plan: TestFR6AC2_AddressThresholdFromTheProfile hits Temporal's deadlock detector on a busy machine

**Issue:** [#651](https://github.com/mayusuk/agent-loop/issues/651) (bug)
**Branch:** `issue/651-testfr6ac2`
**Base:** `origin/main @ 249e971` (checked before branching), rebased onto `d16b919`
**Status:** Done

## Summary

The first workflow test in `internal/workflows` failed on a busy machine because the Temporal SDK read and hashed the whole test binary inside the test's first workflow task. The package's `TestMain` now gives the SDK a fixed checksum, so there is nothing to hash. Product behaviour doesn't change. One sentence of TECHNICAL-SPEC about the release gate's profiles is also corrected (PR #652, finding R4).

## Context

- Root cause: a worker with no build ID identifies itself by the MD5 of its executable, computed once per process (`getBinaryChecksum` in the SDK, v1.45.0). The test environment asks for it when a workflow first schedules an activity, on the workflow's own goroutine, so Temporal's 1 s deadlock detector counts it. The `-race` test binary is 62 MB.
- Measured with a copy of the SDK that times every workflow task: 98% of the CPU time of the slow task is the read and the hash (125 to 170 ms of CPU, 140 to 750 ms of real time). It is the only task over 100 ms in a run of the whole package, and no other uses more than about 15 ms of CPU.
- So whichever test first schedules an activity pays, not this test in particular. Run alone, any other test of the package would.
- Production isn't affected. A real worker computes the checksum when it starts, before it takes a task, and agent-loop's workers set a build ID (`WorkerOptions`). No workflow code does heavy work here.
- #547, #614 and #615 removed a dependence on real time instead of raising a limit. This does the same.

## Approach

- `internal/workflows/loop_token_test.go` (`TestMain`): call `worker.SetBinaryChecksum`, the SDK's own option. It covers every test of the package, the only one that uses the workflow test environment.
- The detector keeps its 1 s limit, so a real deadlock still fails a test as before.
- `internal/workflows/checksum_test.go`: a test that doesn't depend on time. It runs a copy of the test binary that deletes itself and then runs a workflow with one activity. If the SDK still wants to hash the binary, it can't open it and the workflow fails.
- No file that PR #647 edits is touched in `internal/workflows`.

## Steps

- [x] A test that fails because the SDK reads the test binary in a workflow task
- [x] Set the checksum in `TestMain`
- [x] TECHNICAL-SPEC: the contract the release gate's profiles declare

## Acceptance criteria

- The test doesn't depend on how fast the machine is (as in #614, #615).

## Decisions

None.

## Verification

- Six copies of `TestFR6AC2_AddressThresholdFromTheProfile` at once at background priority (`taskpolicy -b`), with `-race`, twice, at a load average of about 35 on 12 cores: before, 12 of 12 copies failed with the issue's exact error; with the checksum set, 0 of 12, and the longest workflow task took 0.14 s.

## Risks and open questions

- A machine that stalls one ordinary workflow task for a full second would still trip the detector. The longest seen under the load above was 0.14 s, so the limit is left alone.

## Outcome

Done as planned. The failure was in the tests, not the product: no product code changed, and no user docs or changelog entry are needed. The TECHNICAL-SPEC sentence now matches `internal/releasegate/runconfig.go`, which writes `contract.Version` on every stage of the scripted, Claude and starter profiles and on `mint` in the mint profile, and the e2e seed's `1.1` (review R2). `docs/LIVE-SCENARIO.md` had the same old version (review R3). No follow-up issues.
