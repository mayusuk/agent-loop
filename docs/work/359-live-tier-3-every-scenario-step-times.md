# Work plan: Live tier 3: every scenario step times out (10h run); step 9's runs are unscripted, and the run keeps no server/worker logs

**Issue:** [#359](https://github.com/mayusuk/agent-loop/issues/359) (bug)
**Branch:** `issue/359-live-tier-3-every-scenario-step-times`
**Base:** `origin/main @ efe64aa` (checked before branching)
**Status:** Done

## Summary

Tier 3 of the live release gate failed every step for three reasons, fixed here. The scenario's server read a fresh projection with no record of the owner's ruleset read, so every coder commit was untrusted and every item escalated at its first trust check. The scenario's cleanup never closed an item (an open item's reason is `open`, not `""`), so escalated items kept both slots and later steps' items stayed unclaimed until the next run's server claimed them, unscripted. The gate kept no logs and ran every remaining run after a failure.

## Context

Evidence from the sandbox repository (read only): items 460 (step 1's A) and 462 (A2) each have one implement commit pushed by the coder app, a clean round-1 review, then an `escalate` record with reason `untrusted_commit` at the merge stage. Items 463, 465, 466 and 467 (B, C, B4, B5; steps 2 to 5) were created in their steps and never claimed there; all six items were still open with `in-progress`+`needs-owner` or `ready` when the next run started, and 463 to 467 were claimed at 09:24 and 10:24 by the step 9 and 11.2 servers, where `lv.scripts` knows nothing of them. That is the "unscripted" lines. The refs match: the worker passes `item.ref` as the issue number, as `newItem` returns it.

Root causes:
1. Trust (INTEGRATION-SPEC section 9.8, work plan #101 D1): the loop app's token can't see a ruleset's bypass list, so the host fills it in from the owner's last read, kept in the projection. Since #356 every run has a fresh state directory and projection, and nothing records the owner's read there (tier 0 records into its own projection). Every ruleset is `unverified`, so every commit has cause `ruleset_changed`.
2. `cmd/agent-loop/scenario_live_test.go` `newItem` cleanup tested `it.CloseReason == ""`; `github.Tracker.Item` reports `ports.CloseOpen`. No item was ever closed.
3. `Runner.runTier` stopped after a failed run only when `runOne` returned an error, not when its tests failed.

## Approach

- `recordOwnerRulesets` in the scenario test records the owner's ruleset read in the run's projection before any item is created (what `init` and `project validate --owner-login` do).
- `stillOpen` fixes the cleanup.
- `live.steps` / `runSteps`: after a step fails, the later steps fail at once without running.
- `Runner.runTier` stops the tier after a run whose tests failed.
- `Runner.LogDir`: after each live run, `*.log` files from the run directory (server, Temporal, the scenario worker, whose log now goes there) and the `go test -json` output are copied, scrubbed, to `release-gate-logs/<run>/` beside the report; `TierResult.Logs` and the report name them.

## Steps

- [x] Tests that fail because of the bugs (`TestIssue359_*`).
- [x] Record the ruleset read and fix the cleanup.
- [x] Fail fast: later steps, and later runs of the tier.
- [x] Keep and report the logs.
- [x] Live run on the sandbox.

## Acceptance criteria

- Tier 3 passes live on the sandbox, with only the step 10 skip (live result in Outcome).
- Unit tests cover the root-cause fixes and the log retention.
- A tier 3 failure no longer costs hours: later steps and runs fail at once.

## Decisions

- **D1** [gap] INTEGRATION-SPEC section 9.8 / TECHNICAL-SPEC section 14: the scenario test, not the gate, records the owner's ruleset read in each run's projection. Why: the sources say the owner records it with `init` or `project validate --owner-login` but not how a gate run with a fresh projection does; the test already acts as the owner.
- **D2** [gap] TECHNICAL-SPEC section 14: after a failed run in a tier, the tier's later runs do not start, and later steps of a scenario fail with "not run". Why: the sources don't say whether a gate continues after a failure; the issue asks for fail fast.
- **D3** [gap] TECHNICAL-SPEC section 14: logs are kept in `release-gate-logs/<run>/` beside the report: every `*.log` of the run directory plus `go-test.json`, scrubbed of secrets. Why: the sources name no log retention.

## Verification

`$WF verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`, and a live run of `scripts/release-gate-bootstrap.sh run --tiers 0,3` on the sandbox.

## Risks and open questions

The live run is the only proof of root cause 1 on real GitHub; the sandbox data matches it but the cause list of the escalation records is not written to the issue comment.

## Outcome

Done as planned. Live run `release-gate-bootstrap.sh run --tiers 0,3` with `AGENT_LOOP_LIVE_STEP_TIMEOUT=45m` on the sandbox: steps 1 and 2 pass (both merged; before, both timed out with `untrusted_commit`), step 3 fails for a different, newly visible reason, and steps 4 to 8 failed at once with "not run" (0s each), the tier stopped (steps 9 and 11.2 did not start), and the tier took 52 minutes, not 10 hours. The report lists the kept server, Temporal, worker and go test logs. Tier 3 does not pass yet, so the issue's last acceptance criterion is not met: step 3 is filed as #360 (the owner's push after the round-limit escalation is judged `pusher_unknown` because the host's push window reaches back over step 2's base-update run). Steps 3 to 8, step 9 and 11.2 have not run live since the fix.

Review round 1 (R1 to R5): R2 changed the workflow to upload `release-gate-logs/` in every tier job; R3 added a test that a failed run keeps its logs (server start failure and test failure); R4 moved the worker logs to `AGENT_LOOP_LIVE_LOG_DIR`, which the gate sets to the run directory (a manual run uses a temporary directory); R5 updated docs/LIVE-SCENARIO.md. R1: the PR body now says `Refs #359`, as #359 stays open until a live tier 3 pass (#360 tracks step 3). No pushbacks.
