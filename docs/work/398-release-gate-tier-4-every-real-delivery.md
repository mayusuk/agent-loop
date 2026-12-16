# Work plan: Release gate tier 4: every real-delivery item escalates at merge with untrusted_commit

**Issue:** [#398](https://github.com/mayusuk/agent-loop/issues/398) (bug)
**Branch:** `issue/398-release-gate-tier-4-every-real-delivery`
**Base:** `origin/main @ 7bf370b` (checked before branching)
**Status:** Draft

## Summary

Tier 4's real-delivery test never recorded the owner's read of the rulesets in the server's fresh projection, so the server's host marked every ruleset unverified and every coder commit untrusted (`ruleset_changed`). The trust check is right (INTEGRATION-SPEC §9.8, #101 D1); the test setup was wrong. Tier 4 now records the owner's read the way tier 3 already does (#359), and an untrusted verdict now names its causes in the decision log and in the server's log.

## Context

- The server builds its host without an owner client (`cmd/agent-loop/wire.go` `newGitHubAdapters`). The loop app's token can't see a ruleset's bypass list, so `fillBypass` (`internal/adapters/github/trust.go`) fills it from the owner's records in the projection; with no record the ruleset is `unverified`, and `Trust` adds `ruleset_changed` to every commit (#101 D1).
- The gate gives every run its own deployment config and an empty `projection.db` (`internal/releasegate/runconfig.go`). Nothing writes the records there: tier 0's `project validate` uses its own config and no `--owner-login`.
- Issue #359 hit the same thing in tier 3 and fixed it in the scenario harness: `recordOwnerRulesets` (`cmd/agent-loop/scenario_live_test.go`) saves the owner's read into the server's projection before any item is filed. Tier 4's `realDelivery` (`cmd/agent-loop/real_delivery_live_test.go`) builds its adapters with `newGitHubAdapters` but never calls it. That is why tier 3 merges and tier 4 doesn't.
- Evidence: e2e-project issue 12's escalation (`reason: untrusted_commit`, commit 6a254d3, review rounds 0) came from the server's `CheckMerge` (server.log); the rulesets are older than the commit and no non-owner is admin, which rules out `pushed_before_ruleset` and `admin_not_owner`; tier 0 validate reports no missing ruleset, which rules out `ruleset_missing`. That leaves `ruleset_changed` from `st.unverified`.
- `untrusted_commit` is the fallback reason (`internal/core/trust.go` `trustReason`); neither the comment nor any log named the cause.

## Approach

1. Tier 4 setup: one helper, `liveGitHubAdapters`, builds the loop's adapters on the live projection and records the owner's ruleset read; both live harnesses (scenario, tier 3; delivery, tier 4) use it, so a live harness can't forget it again.
2. Diagnostics: the merge-time and pre-stage untrusted escalations put the trust causes in the decision record's rule (`internal/core`), and the `TrustCheck` and `CheckMerge` activities log the causes and commits of an untrusted report (`internal/workflows/adapter.go`), which lands in server.log / worker log.

## Steps

- [ ] Test (fails before the fix): the live harness's adapters, opened on a fresh projection, trust a commit the coder pushed in its run; with the adapters tier 4 built before, it was `ruleset_changed`. Add `liveGitHubAdapters` and use it in both harnesses.
- [ ] Name the trust causes in the decision rule of an untrusted escalation, and log them in the trust activities, with tests.

## Acceptance criteria

- Find the cause and fix it (product code or gate/test config, whichever is wrong per the specs).
- A test reproduces it without live services.
- The escalation's status comment or log names the trust cause(s).

## Decisions

None.

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live gate is not run here (the owner runs it).

## Risks and open questions

- The records are written once, when the test starts. A ruleset changed during the run is unverified again, which is correct behaviour.

## Outcome

_Filled in before shipping._
