# Work plan: Release-gate tier 0 fails on a real setup: per-project app refs and init --check's double registration

**Issue:** [#309](https://github.com/mayusuk/agent-loop/issues/309) (bug)
**Branch:** `issue/309-release-gate-tier-0-fails-on-a-real`
**Base:** `origin/main @ 65864dc` (checked before branching)
**Status:** Done

## Summary

Tier 0 of the release gate failed on a real setup. The gate now points every generated profile, and its clones' profiles, at the shared app secrets it stores, and `init --check` gets a deployment config that registers the project under the clone's own profile.

## Context

Failure 1: `init --yes` wrote per-project refs (`secret://github-app/<project>/<role>`) into the clones; the gate stores `github-app/<role>/...`, so `project validate` could not read the apps. Failure 2: `PlainConfig` registers the project under the generated profile.toml, and init refuses a name registered for a different profile than the clone's `.agent-loop.toml`.

## Approach

`writeConfig` overrides `identities` with `SharedIdentityRefs` (owners kept). New `Runner.CheckConfig` writes `deployment-check.toml` registering the project at the clone's profile. `releasegate.UseSharedIdentities` rewrites the identity refs in an existing clone profile, and `StarterProfile` is written into a fresh clone, before setup's init; the preflight init --check rewrites too. No change to `agent-loop init`.

## Steps

- [x] Failing tests: shared refs in the generated profile, CheckConfig, rewrite of the clone's profile.
- [x] Implement the override, CheckConfig and the rewrite; wire the gate.

## Acceptance criteria

- Tier 0 `project validate` reads the shared secrets for clones with per-project refs, without manual edits.
- `init --check` on a clone runs with a config it can check against, and still checks GitHub, the clone's profile and the secrets.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §11 / release gate: generated run profiles always use the shared refs, replacing whatever the clone's profile names. Why: the gate stores one set of apps for all its repos, and existing clones have per-project refs.
- **D2** [gap] release gate: before `init` (setup) and `init --check` (tier 0), the gate makes its clone's `.agent-loop.toml` carry the shared refs (`secret://github-app/<role>`). A fresh clone has no profile (the sandbox seed is only README.md), and init reads an existing profile's identity refs before it looks for the apps (init.go step 2), so the gate first writes a starter profile (tracker and code_host repo, the shared `[identities]` with the owner, the starter handlers) and init keeps it; this is chosen over rewriting after init because init would already have created apps under per-project refs by then. An existing profile has only its `[identities]` coder, reviewer and loop lines rewritten, the rest as it is, repeated on every setup and run so old clones heal. The change is local and untracked for the sandbox; a tracked profile (the e2e seed, already shared) is restored with `git checkout` before `git pull --ff-only`, only when `git ls-files` says it is tracked. Why: the gate stores one set of apps; `agent-loop init` is unchanged. Owner: no product change (2026-12-09)
- **D3** [gap] release gate: `init --check` gets a deployment config with the same secrets backend and the project registered under the clone's own `.agent-loop.toml` (not the generated profile). init then finds no conflict and no registration drift, validates the clone's profile (now with the shared refs) and checks GitHub and the secrets, so it exits 0 on a good clone and 1 on real drift. Without a registration init would propose "register project" and exit 1; with the generated profile it refuses the name. Why: the generated deployment registers the project under the generated profile, which init rejects.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Reproduced failure 1 (generated profile kept per-project refs) and failure 2 (the registration error) before the fix.

Review round 1 (R1-R5): R1 changed CheckConfig to register the project at the clone's profile (D3); R2 added the starter profile for fresh clones (D2); R3 added tests (cmd/agent-loop/init_gate_test.go runs init --check with the gate's config on a good clone, with drift and unregistered; tools/release-gate/initrepo_test.go covers the wiring); R4 corrected D3; R5 runs `git checkout` only for a tracked profile.
