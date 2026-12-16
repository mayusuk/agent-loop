# Work plan: Release gate tier 4: the e2e-project profile has no gate, so TestRealDelivery_Live skips and the gate fails on a missing delivery.json

**Issue:** [#386](https://github.com/mayusuk/agent-loop/issues/386) (bug)
**Branch:** `issue/386-release-gate-tier-4-the-e2e-project`
**Base:** `origin/main @ 7fae2f3` (checked before branching)
**Status:** Draft

## Summary

Tier 4 now gets `gates = ["ci"]` in its profile, and a wrong delivery profile fails the subtest instead of skipping it.

## Context

Root cause: the e2e-project starter profile has no `gates` (INTEGRATION-SPEC 9.7: they default to the base branch's required checks, which init reports). The live test read the literal `prof.Gates` and skipped on empty, so tier 4 did nothing and the gate failed later on a missing delivery.json.

## Approach

`writeConfig` sets `gates = [CIStatus]` for every Claude variant. `checkDeliveryProfile` returns (msg, skip): only the other-runner mismatch skips; any other mismatch is t.Fatal.

## Steps

- [x] Set gates for Claude variants; make profile mismatches fatal; unit tests.

## Acceptance criteria

- Tier 4 profile gates on ci.
- A profile problem fails with a clear error, not a skip.

## Decisions

- **D1** [ambiguity] INTEGRATION-SPEC 9.7 / PRODUCT-SPEC FR-7 AC3: an empty profile `gates` is valid (the base branch's required checks apply), so the fix names `gates = ["ci"]` in both the run profile the gate writes (runconfig.go) and the e2e-project template (`testdata/e2e-project/.agent-loop.toml`, which reset re-pushes to agent-loop-e2e-project). Why: the delivery must not depend on branch rules, and the run profile alone is not enough if the template is read on its own.
- **D3** [conflict] TECHNICAL-SPEC §14 `base_branch`: it defaults to the repository's default branch, but an empty value makes the worker's workspace fail with "branch name is empty" (every stage escalates as worker_lost). That is a product bug tracked in #389. The gate's run profile and the e2e-project template name `base_branch = "main"` as a workaround until #389 is fixed; the gate keeps a `base_branch` the base profile already sets.
- **D2** [gap] LIVE-SCENARIO tier 4: the other-runner mismatch stays a skip, because one server runs one runner and each runner has its own subtest.

## Verification

Live: `release-gate-bootstrap.sh run --tiers 0,4`.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Tier 4 profile now has gates and base_branch; the live run then reached the handler and failed with "OAuth token revoked" (401), a credential problem for the owner. The worker log is now kept in the run directory.
