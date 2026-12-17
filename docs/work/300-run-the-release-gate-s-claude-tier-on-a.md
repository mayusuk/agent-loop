# Work plan: Run the release gate's Claude tier on a Claude subscription token (CLAUDE_CODE_OAUTH_TOKEN)

**Issue:** [#300](https://github.com/mayusuk/agent-loop/issues/300) (feature)
**Branch:** `issue/300-run-the-release-gate-s-claude-tier-on-a`
**Base:** `origin/main @ ad27b1c` (checked before branching)
**Status:** Done

## Summary

Tier 4 of the release gate signs the agent in with a Claude subscription token (`CLAUDE_CODE_OAUTH_TOKEN`, backend secret `claude_code_oauth_token`) when it is stored, else with `ANTHROPIC_API_KEY`. The owner has no API account. The preflight, the profile generation, the Actions workflow and scripts, the bootstrap script and the docs follow.

## Context

`internal/releasegate/{run,runconfig}.go` hardcoded `AgentSecret = "ANTHROPIC_API_KEY"` and listed `anthropic_api_key` in `SecretNames`. `agent_secrets` already passes any variable (#283). Tests: `internal/releasegate/run_test.go`, `tools/release-gate/{workflow,bootstrap_script}_test.go`.

## Approach

`AgentCredentials` (ordered: OAuth token, API key) replaces `AgentSecret`; `ChooseAgentCredential` picks the first stored and sets `Runner.AgentVar`, which `claudeStages` writes to `agent_secrets`. `CheckSecrets` requires `SecretNames` plus one credential. `SecretValues` scrubs all. Workflow, actions script and bootstrap `claude` step (alias `anthropic`) handle both. Docs updated.

## Steps

- [x] Go: credentials, choice, preflight, scrubbing, tests.
- [x] Workflow, actions script, bootstrap script and their tests.
- [x] Docs: LIVE-SCENARIO, RELEASING, GETTING-STARTED, TECHNICAL-SPEC.

## Acceptance criteria

- Profile `agent_secrets` is the OAuth token with only it or with both, the API key with only that; preflight names both when neither (`TestI300_*`).
- Token never in logs, reports, result JSON or argv (scrub tests, bootstrap test).
- Workflow and bootstrap tests cover the new name.
- No test calls Claude or GitHub.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.3, §14: `SecretNames` stays the list of secrets every run requires and no longer holds the agent credential. A separate ordered `AgentCredentials` list (OAuth token first, then API key) holds the alternatives: `CheckSecrets` needs one of them and names all when none is stored, `SecretValues` scrubs all, and `ChooseAgentCredential` picks the first stored. Why: the issue calls for an optional/alternative secret and `SecretNames` is read as "all required"; putting both in it would require both.
- **D2** [gap] LIVE-SCENARIO §0: the Actions environment holds `CLAUDE_CODE_OAUTH_TOKEN` and/or `ANTHROPIC_API_KEY`; the workflow passes both to every secrets step and the script leaves an unset one out. The bootstrap `actions` step mirrors the local choice: it uploads whichever is stored (both if both) and deletes the other one's environment secret, tolerating "not found" (#303). Why: the workflow test requires every name the gate may read to be passed.
- **D3** [gap] Bootstrap step `claude`: asks "subscription/api" with default subscription; offers `claude setup-token` only when `claude` is on PATH and the owner says yes; `anthropic` is kept as an alias; only explicit answers are accepted (anything else is asked again); storing one credential removes the other, so the one stored is always the one used (review R1, R2). Why: the issue left the prompts open.
- **D4** [gap] `releasegate.AgentSecret` is removed; with no credential stored, tier 4's config fails with a message naming both secrets rather than defaulting to the API key. Why: a default would hide a missing credential.

## Verification

`$WF verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

Done as planned. No follow-up issues.
Review round 1 (#302): R1 to R3 changed the bootstrap `claude` step (explicit answers only, one credential kept) and added tests for it and for the `actions` step; R4 moved a comment. No pushbacks.
