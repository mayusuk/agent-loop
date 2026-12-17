# Work plan: Bootstrap actions step leaves the other Claude credential in the release-gate environment

**Issue:** [#303](https://github.com/mayusuk/agent-loop/issues/303) (bug)
**Branch:** `issue/303-bootstrap-actions-step-leaves-the-other`
**Base:** `origin/main @ 4c20b1d` (checked before branching)
**Status:** Done

## Summary

`scripts/release-gate-bootstrap.sh actions` uploads the Claude credential stored locally but left the other one in the `release-gate` environment, where a stale `CLAUDE_CODE_OAUTH_TOKEN` still wins over a newly uploaded `ANTHROPIC_API_KEY`. The step now deletes the environment secret of each Claude credential that isn't stored locally, tolerating "not found", so the environment mirrors the local choice.

## Context

- docs/LIVE-SCENARIO.md §0 (Actions environment): the environment holds `CLAUDE_CODE_OAUTH_TOKEN` and/or `ANTHROPIC_API_KEY`; the gate (TECHNICAL-SPEC §14, tier 4) uses the token when both are present.
- Work plan #300 D2: the `actions` step uploads whichever credential is stored. D3: the `claude` step keeps only one locally.
- Root cause: `step_actions` skips (`continue`) the credential that isn't stored and never removes it from the environment, so a previously uploaded token outlives a local switch to an API key.
- Tests: `tools/release-gate/bootstrap_script_test.go` runs the sourced script against a fake `gh` (`fakeActionsGH`).

## Approach

In `step_actions`, after the uploads, for each of `claude_code_oauth_token` and `anthropic_api_key` that isn't stored locally, run `gh secret delete <ACTIONS NAME> --env release-gate --repo <repo>`. A failure whose output says 404 / Not Found is ignored (the secret was never there); any other failure stops the step naming the secret. When both are stored locally, both are uploaded and nothing is deleted (unchanged). The fake `gh` learns `secret delete`, with an env switch to answer 404 or another error.

## Steps

- [x] Test (fails on the bug): the actions step deletes the other credential's environment secret in both directions, tolerates "not found", stops on another error, and deletes nothing when both are stored.
- [x] Fix `step_actions`; update LIVE-SCENARIO §0 and #300's D2 (work plan and spec issue #301).

## Acceptance criteria

- `actions` deletes the other credential's environment secret (`gh secret delete <NAME> --env release-gate`), tolerating "not found".
- A fake-gh test in `tools/release-gate/bootstrap_script_test.go` covers both directions.
- #300's work plan D2 (and the spec issue) updated to say the step mirrors the local choice.

## Decisions

- **D1** [gap] LIVE-SCENARIO §0 (bootstrap `actions` step): a `gh secret delete` that fails with HTTP 404 / "Not Found" is treated as already deleted; any other failure stops the step with an error naming the secret, after the uploads. Why: the issue asks to tolerate "not found" only; silently ignoring other errors would leave the stale credential in place unnoticed.
- **D2** [gap] LIVE-SCENARIO §0: when both credentials are stored locally (possible only by hand, since the `claude` step keeps one), both are uploaded and neither is deleted, as before. Why: mirroring the local state; the gate then prefers the token, as it does locally.

## Verification

`$WF verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. No real `gh secret` call is made: tests use the fake `gh`.

## Risks and open questions

None.

## Outcome

`step_actions` now deletes the environment secret of each Claude credential not stored locally after the uploads (404 / Not Found tolerated, other errors stop the step). Tests `TestI303_ActionsStepDeletesTheOtherClaudeCredential` (both directions, not found, both stored) and `TestI303_ActionsStepStopsWhenTheDeleteFails` use the fake `gh`. LIVE-SCENARIO §0, #300's D2 and spec issue #301's D2 now say the step mirrors the local choice. No deviations, no follow-ups.
