# Work plan: Release-gate tier 0 fails on a real setup: per-project app refs and init --check's double registration

**Issue:** [#309](https://github.com/mayusuk/agent-loop/issues/309) (bug)
**Branch:** `issue/309-release-gate-tier-0-fails-on-a-real`
**Base:** `origin/main @ 65864dc` (checked before branching)
**Status:** Done

## Summary

Tier 0 of the release gate failed on a real setup. The gate now points every generated profile, and `agent-loop init`, at the shared app secrets it stores, and `init --check` gets a deployment config that registers no project.

## Context

Failure 1: `init --yes` wrote per-project refs (`secret://github-app/<project>/<role>`) into the clones; the gate stores `github-app/<role>/...`, so `project validate` could not read the apps. Failure 2: `PlainConfig` registers the project under the generated profile.toml, and init refuses a name registered for a different profile than the clone's `.agent-loop.toml`.

## Approach

`writeConfig` overrides `identities` with `SharedIdentityRefs` (owners kept). New `Runner.CheckConfig` writes `deployment-check.toml` without `[projects]`. `agent-loop init` gets `--coder-ref/--reviewer-ref/--loop-ref`, overriding the profile's refs in steps 2 and 8; the gate passes them in setup's init and the preflight init --check.

## Steps

- [x] Failing tests: shared refs in the generated profile, CheckConfig, init ref flags.
- [x] Implement the override, CheckConfig and flags; wire the gate.

## Acceptance criteria

- Tier 0 `project validate` reads the shared secrets for clones with per-project refs, without manual edits.
- `init --check` on a clone runs with a config it can check against, and still checks GitHub, the clone's profile and the secrets.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §11 / release gate: generated run profiles always use the shared refs, replacing whatever the clone's profile names. Why: the gate stores one set of apps for all its repos, and existing clones have per-project refs.
- **D2** [gap] init CLI: new flags `--coder-ref`, `--reviewer-ref`, `--loop-ref` override the profile's identity refs for that run (steps 2 and 8), and set them in a newly written profile. Why: init --check on an existing clone must find the shared secrets, and setup's init must store new apps there.
- **D3** [gap] release gate: `init --check` gets a deployment config with the same secrets backend and no registered project, so init's own validate step is skipped there and `project validate` (separate check) covers it. Why: the generated deployment registers the project under the generated profile, which init rejects.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Reproduced failure 1 (generated profile kept per-project refs) and failure 2 (the registration error) before the fix.