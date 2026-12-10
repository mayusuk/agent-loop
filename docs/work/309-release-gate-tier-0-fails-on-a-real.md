# Work plan: Release-gate tier 0 fails on a real setup: per-project app refs and init --check's double registration

**Issue:** [#309](https://github.com/mayusuk/agent-loop/issues/309) (bug)
**Branch:** `issue/309-release-gate-tier-0-fails-on-a-real`
**Base:** `origin/main @ 65864dc` (checked before branching)
**Status:** Done

## Summary

Tier 0 of the release gate failed on a real setup. The gate now points every generated profile, and its clones' profiles, at the shared app secrets it stores, and `init --check` gets a deployment config that registers no project.

## Context

Failure 1: `init --yes` wrote per-project refs (`secret://github-app/<project>/<role>`) into the clones; the gate stores `github-app/<role>/...`, so `project validate` could not read the apps. Failure 2: `PlainConfig` registers the project under the generated profile.toml, and init refuses a name registered for a different profile than the clone's `.agent-loop.toml`.

## Approach

`writeConfig` overrides `identities` with `SharedIdentityRefs` (owners kept). New `Runner.CheckConfig` writes `deployment-check.toml` without `[projects]`. `releasegate.UseSharedIdentities` rewrites the identity refs in the clone's profile before setup's init and the preflight init --check. No change to `agent-loop init`.

## Steps

- [x] Failing tests: shared refs in the generated profile, CheckConfig, rewrite of the clone's profile.
- [x] Implement the override, CheckConfig and the rewrite; wire the gate.

## Acceptance criteria

- Tier 0 `project validate` reads the shared secrets for clones with per-project refs, without manual edits.
- `init --check` on a clone runs with a config it can check against, and still checks GitHub, the clone's profile and the secrets.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §11 / release gate: generated run profiles always use the shared refs, replacing whatever the clone's profile names. Why: the gate stores one set of apps for all its repos, and existing clones have per-project refs.
- **D2** [gap] release gate: before `init` (setup) and `init --check` (tier 0), the gate rewrites the `[identities]` coder, reviewer and loop refs of its own clone's `.agent-loop.toml` to the shared refs (`secret://github-app/<role>`), leaving the rest of the file as it is. It repeats on every setup and run, so existing clones with per-project refs heal without manual edits. The change is local: it is not committed or pushed to the dummy repo (the seed push carries no identities, and the rewrite is repeated each run; the gate restores the file before `git pull --ff-only`). Why: the gate stores one set of apps; `agent-loop init` is unchanged. Owner: no product change (2026-12-09)
- **D3** [gap] release gate: `init --check` gets a deployment config with the same secrets backend and no registered project, so init's own validate step is skipped there and `project validate` (separate check) covers it. Why: the generated deployment registers the project under the generated profile, which init rejects.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Reproduced failure 1 (generated profile kept per-project refs) and failure 2 (the registration error) before the fix.