# Work plan: Release gate: tools/release-gate unit tests rewrite the real gate deployment config (keychain), breaking a running gate's init

**Issue:** [#421](https://github.com/mayusuk/agent-loop/issues/421) (bug)
**Branch:** `issue/421-release-gate-tools-release-gate-unit`
**Base:** `origin/main @ 0270dd6` (checked before branching)
**Status:** Done

## Summary

The `tools/release-gate` unit tests ran the CLI with the default work dir, so `go test ./...` rewrote the real gate deployment config (`<user cache>/agent-loop-release-gate/deployment.toml`) with the Keychain backend, and a gate run that re-read that shared file for each reset's `agent-loop init` switched to the Keychain mid-run. The tests now use a temporary cache dir and a guard fails if they touch the real one; `setup`/`reset` write the deployment config only when init is about to run; and `release-gate run` writes its own deployment config in its per-run directory.

## Context

- TECHNICAL-SPEC §14 (release gate tiers, reset before the live tiers), `docs/LIVE-SCENARIO.md` (setup, reset, the gate's own deployment config `<work-dir>/deployment.toml`, issue #317).
- Root cause: `run reset` (and `setup`) call `setupInit` → `gateDeployment(defaultWorkDir(""), backend, envFile)` before any GitHub call, so the deployment config is written even when the reset then fails on the topic check or a dead API. The CLI tests (`TestT3_CLIResetWithoutArgumentsResetsBothRepositories`, `TestR10_...`) pass neither `--work-dir` nor `--config`, so they write the real file with `backend = "keychain"`. `release-gate run`'s reset hook calls the same `setupInit` with `o.workDir` (default: the shared dir), so a running gate re-writes and re-reads a file other processes write too.

## Approach

- `tools/release-gate/runcmd.go`: `defaultWorkDir` reads the cache dir through a package variable (`userCacheDir`, `os.UserCacheDir` in production) that tests replace.
- `tools/release-gate/gate_test.go` (new `TestMain`): points `userCacheDir` at a temp dir for the whole package, snapshots the real default work dir before the run and fails the run if it changed.
- `setupInit`: validates `--secrets`/`--secrets-file` up front but writes the default deployment config on the first init call, so a refused or failed reset (names, owner, topic, API) writes nothing.
- `runTiers`: unless `--config` is given, writes the run's deployment config in its own run directory (`<run dir>/init/deployment.toml`, removed with the run) and passes it to the reset hook as an explicit config; no other process writes it.
- `docs/LIVE-SCENARIO.md`: say where `run` keeps its deployment config.

## Steps

- [x] Tests that fail because of the bug: a refused reset writes no deployment config; the package's tests never resolve the real cache dir.
- [x] Isolate the cache dir in tests (`userCacheDir`, `TestMain` guard).
- [x] `setupInit` writes the deployment config lazily, on the first init.
- [x] `run` writes its own deployment config in its run directory; docs.

## Acceptance criteria

- The `tools/release-gate` tests leave `$(os.UserCacheDir())/agent-loop-release-gate` untouched (test proves it).
- A refused `reset` (repository not in the config) writes no deployment config.
- A gate `run` uses a deployment config no other process writes; a concurrent `go test ./...` can't change the backend of a running gate.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 / LIVE-SCENARIO: `release-gate run` without `--config` writes its init deployment config at `<run dir>/init/deployment.toml` (projection and socket beside it), in the run's temporary directory that is removed when the run ends, not in `<work-dir>/deployment.toml`; `setup` and a standalone `reset` keep `<work-dir>/deployment.toml`. Why: the issue requires a config no other process writes; the run dir is private to the run.
- **D2** [gap] LIVE-SCENARIO (reset): `setup` and `reset` write `<work-dir>/deployment.toml` only when the first `agent-loop init` is about to run, after the name, owner and topic checks; a bad `--secrets`/`--secrets-file` still fails before any GitHub call. Why: the issue asks that a refused reset write nothing.

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. No live gate run (one is in progress on this machine).

## Risks and open questions

- The guard in `TestMain` compares the gate's own files in the real default work dir (`deployment.toml`, `projection.db`, `api.sock`, not the clones) before and after the package's tests; a human running `release-gate setup`/`reset` on the default work dir at the same moment would trip it. That is rare and the failure names the dir.

## Outcome

Done as planned, in one commit since the steps share the same few functions. `TestMain` (`tools/release-gate/cachedir_test.go`) points `userCacheDir` at a temp dir and fails the package run if the real default work dir changed; `TestI421_RefusedResetWritesNoDeploymentConfig` failed on the old `setupInit` (the reset that fails at the topic check wrote `deployment.toml`) and passes now. `release-gate run` uses `runDeployment`, `<run dir>/init/deployment.toml`, for its reset's init. No follow-up issues.

Review round 1: R1 (the guard watched every top-level entry, so a running gate's pulls in the clones could fail the tests) and R2 (no test that a failed `setup` writes nothing) were both fixed: the guard now watches only the gate's own files, with `TestI421_GuardSeesTheGatesFilesNotTheClones`, and `TestI421_FailedSetupWritesNoDeploymentConfig` covers setup. No pushbacks.
