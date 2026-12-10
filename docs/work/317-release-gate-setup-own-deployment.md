# Work plan: Release-gate setup runs agent-loop init against the owner's real deployment and secrets

**Issue:** [#317](https://github.com/mayusuk/agent-loop/issues/317) (bug)
**Branch:** `issue/317-release-gate-setup-own-deployment`
**Base:** `origin/main @ dcd0cae`
**Status:** Done

## Summary

`release-gate setup` ran `agent-loop init --yes` without `--config`, so init used the owner's real deployment and secrets. The gate now always writes and uses its own deployment config, and refuses to let init create apps.

## Context

`tools/release-gate/main.go` passed `--config` only when the user gave one. Without it init registered the dummy projects in `~/.config/agent-loop/deployment.toml`, created new apps by the manifest flow, stored their keys in the owner's `secrets.env`, and set rulesets to let them bypass, so tier 0 failed with `ruleset_missing`. The tier runs, `init --check` and `project validate` already pass `--config` (generated per-run configs); `reset` runs no agent-loop command.

## Approach

- `gateDeployment` writes `<work-dir>/deployment.toml` with the gate's secrets backend and file, projection database and socket under the work dir, no projects.
- `setup` uses it unless `--config` is given; `initRepo` refuses an empty config.
- `requireSharedApps` fails before init if the shared apps' ids and keys are not in the gate's secrets, so init cannot reach app creation.
- Re-running setup repairs rulesets with another app's bypass: init's `--yes` repair already removes extra bypass actors (`TestFR1AC5_RulesetsRepairDrift`).

## Steps

- [x] Tests: every agent-loop call carries `--config`, initRepo refuses none, own deployment, apps required.
- [x] Implement `gateDeployment`, `requireSharedApps`, wiring.
- [x] docs/LIVE-SCENARIO.md: the gate never touches the owner's deployment, and cleanup.

## Acceptance criteria

See the issue: own config for every agent-loop command, a test that fails without `--config`, rulesets repaired by re-running setup, docs.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 (release gate): the gate's deployment config is `<work-dir>/deployment.toml`, with projection `<work-dir>/projection.db` and socket `<work-dir>/api.sock`. Why: the spec does not say where it lives; the work dir already holds the clones.
- **D2** [gap] TECHNICAL-SPEC §14: setup stops before init when the shared apps are missing from the gate's secrets, instead of init creating apps; `--config` still overrides the path. Why: no `init` flag forbids app creation, and adding one would change product behaviour; the check is on the gate's side.
- **D3** [gap] TECHNICAL-SPEC §14: the gate's deployment config is regenerated from the flags on every setup run, so a hand edit to `<work-dir>/deployment.toml` does not survive and the projects the last init registered are dropped, then re-registered by the next init. Why: the file holds nothing the flags and the clones do not; keeping it would let a stale secrets path or socket outlive a changed `--secrets`. An explicit `--config` is the way to keep a hand-written one.
- **D4** [gap] TECHNICAL-SPEC §14: with an explicit `--config`, setup checks the shared apps in the secrets that config names, not the `--secrets` flags, because that is what init reads. Why: checking the flags' store could pass while init finds no apps and creates them (review R7). `--work-dir` is made absolute, so the config's relative paths are not doubled (R3).

## Outcome

Setup, and every agent-loop command the gate runs, use the gate's own deployment config. Tests: `tools/release-gate/ownconfig_test.go`.

Review round 1: R1, R2 (tests drive `setupInit`, tier 0's agent-loop checks and `ExecServer` and fail with the wiring removed), R3 (absolute work dir), R4 (docs: the Keychain is the owner's), R5 (D3), R6 (base ruleset repair test), R7 (D4) led to changes; R8 fixed the real-delivery harness flake (ci set before the close, one warmed fakeclaude build, 30s deadlines). No pushbacks.
