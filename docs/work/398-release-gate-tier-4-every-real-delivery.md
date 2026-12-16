# Work plan: Release gate tier 4: every real-delivery item escalates at merge with untrusted_commit

**Issue:** [#398](https://github.com/mayusuk/agent-loop/issues/398) (bug)
**Branch:** `issue/398-release-gate-tier-4-every-real-delivery`
**Base:** `origin/main @ 7bf370b` (checked before branching)
**Status:** Done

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

- [x] Test (fails before the fix): the live harness's adapters, opened on a fresh projection, trust a commit the coder pushed in its run; with the adapters tier 4 built before, it was `ruleset_changed`. Add `liveGitHubAdapters` and use it in both harnesses.
- [x] Name the trust causes in the decision rule of an untrusted escalation, and log them in the trust activities, with tests.

## Acceptance criteria

- Find the cause and fix it (product code or gate/test config, whichever is wrong per the specs).
- A test reproduces it without live services.
- The escalation's status comment or log names the trust cause(s).

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 tier 4: the real-delivery harness records the owner's read of the rulesets in the server's projection before it files any seed issue, as tier 3 does (#359), through one helper both harnesses share. Why: the gate gives each server a fresh projection and the server has no owner token, so without the record every ruleset is unverified and `ruleset_changed` is the correct verdict (#101 D1); the trust check stays as it is.
- **D2** [gap] FR-13 AC5, TECHNICAL-SPEC §8.1 cause 1 and §8.3 (decision log): the rule of an untrusted escalation ends in ` (causes: <cause>, ...)`, the code host's trust causes in its order. Why: `untrusted_commit` covers four causes and nothing recorded which one held.
- **D3** [gap] INTEGRATION-SPEC §9.8 (logging): the `TrustCheck` and `CheckMerge` activities log a warning `trust check found untrusted commits` with `change`, `causes` and `commits` whenever the report has a cause, before the owner's approvals apply. Why: the gate keeps only the server and worker logs (the projection goes with the run directory).
- **D4** [open] INTEGRATION-SPEC §10 status comments, FR-10 AC1: the escalation comment and its `status` record name only the reason `untrusted_commit` and the commits, not the trust cause, so the owner can't tell from the comment what to fix (for `ruleset_changed` with an unverified bypass list: run `agent-loop project validate --owner-login`). Not changed here: it needs a records schema and comment-text decision.

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live gate is not run here (the owner runs it).

## Risks and open questions

- The records are written once, when the test starts. A ruleset changed during the run is unverified again, which is correct behaviour.

## Outcome

Done as planned. Root cause: `realDelivery` (tier 4) never called `recordOwnerRulesets`, which #359 added only to the tier 3 scenario harness, so the server's host on its fresh projection marked every ruleset unverified and escalated every coder commit at merge (`ruleset_changed`, reason `untrusted_commit`). Both harnesses now build their adapters with `liveGitHubAdapters`, which records the owner's read; `TestIssue398_...` reproduces the old setup's `ruleset_changed` and shows the helper clears it, with the githubtest server. The decision rule and the server/worker logs now name the trust causes (`TestFR13AC5_UntrustedEscalationRuleNamesTheTrustCauses`, `TestFR13AC5_TrustActivitiesLogTheUntrustedCauses`). The live gate was not run here; the owner reruns tier 4. No follow-up issues besides the spec follow-up for D4.
