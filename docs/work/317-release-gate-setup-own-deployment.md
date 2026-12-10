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

## Outcome

Setup, and every agent-loop command the gate runs, use the gate's own deployment config. Tests: `tools/release-gate/ownconfig_test.go`.
