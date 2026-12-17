# Work plan: Release-gate: a relative --work-dir brings back init --check's 'already registered'; restore setup hint

**Issue:** [#316](https://github.com/mayusuk/agent-loop/issues/316) (bug)
**Branch:** `issue/316-release-gate-a-relative-work-dir-brings`
**Base:** `origin/main @ 855a353` (checked before branching)
**Status:** Done

## Summary

`release-gate run --work-dir <relative>` failed tier 0's `agent-loop init --check` with "project ... is already registered": the check config registered the clone's profile by the relative path, while init compares it with an absolute one. The gate now makes the work dir absolute wherever it resolves it, and the check config always registers an absolute profile path. Tier 0's init --check on a clone with no profile again says "run release-gate setup" (review R7 of #315).

## Context

- TECHNICAL-SPEC §14 (tier 0 preflight runs `agent-loop init --check` on both clones), docs/LIVE-SCENARIO.md (setup keeps clones under the work dir).
- Root cause R6: `defaultWorkDir` (tools/release-gate/runcmd.go) returned `--work-dir` unchanged. `runGate` passed it to `preflightChecks`, which built `base` from it; `Runner.CheckConfig` (internal/releasegate/runconfig.go) wrote `profile = base` verbatim. `agent-loop init` resolves `--repo-dir` with `filepath.Abs` (cmd/agent-loop/init.go) and refuses a registration whose profile string differs. Setup was not affected: `setupInit` already makes the work dir absolute (since #317).
- Root cause R7: the preflight check calls `UseSharedIdentities(base)` before `CheckConfig`, and it returns the bare `os.ReadFile` error, so the "(run release-gate setup)" hint that `writeConfig` adds was never reached.
- #423 (issue #421) changed where `run` and setup write the deployment config and added the `userCacheDir` test hook. It does not fix either part of this issue: `run` still passed the relative work dir to the preflight checks, and the preflight still called `UseSharedIdentities` first. This work builds on its `userCacheDir` hook.

## Approach

- `defaultWorkDir` returns an absolute path (a given `--work-dir` and the cache default alike), so `run`, setup and reset all see the same absolute clone paths.
- `CheckConfig` registers `filepath.Abs(base)`, so any caller with a relative profile path still gets a registration init accepts.
- The preflight's init --check wraps a `UseSharedIdentities` error as `the sandbox profile: <err> (run release-gate setup)`, the same text `writeConfig` uses.

## Steps

- [x] Tests that fail: a relative `--work-dir` resolves to an absolute one; CheckConfig with a relative base registers an absolute profile and real `init --check` passes with it; tier 0's init --check on a clone with no profile names `release-gate setup`.
- [x] Fix `defaultWorkDir`, `CheckConfig` and the preflight check.

## Acceptance criteria

- `release-gate` makes `--work-dir` absolute before using it (or the check config registers an absolute profile path); a test with a relative `--work-dir` passes tier 0's init --check on a good clone.
- R7's hint is restored, with a test.

## Decisions

- **D1** [gap] docs/LIVE-SCENARIO.md (release-gate flags): a relative `--work-dir` is resolved against the current directory when the gate starts, for setup, reset and run alike; the check config always registers an absolute profile path. Why: init compares registrations with absolute paths, and the spec does not say how a relative work dir is read.

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. The release gate itself is not run.

## Risks and open questions

None.

## Outcome

Done as planned. `defaultWorkDir` returns `filepath.Abs` of the work dir (given or default); `Runner.CheckConfig` registers the absolute profile path; tier 0's init --check wraps a missing profile as `the sandbox profile: ... (run release-gate setup)`. Tests: `TestI316_InitCheckPassesWithARelativeWorkDir` (cmd/agent-loop, real `init --check` from a relative clone path), `TestI316_RelativeWorkDirIsMadeAbsolute` and `TestI316_PreflightInitCheckWithoutAProfileHintsAtSetup` (tools/release-gate), `TestI316_CheckConfigRegistersAnAbsoluteProfile` (internal/releasegate). Each failed before the fix. `setupInit`'s own `filepath.Abs` (from #317) is now redundant but kept. #423 fixed neither part. No follow-up issues.
