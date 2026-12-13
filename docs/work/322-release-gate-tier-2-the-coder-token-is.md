# Work plan: Release gate tier 2: the CODER token is minted with UseCoderPush (pull_requests read), so OpenChange gets 403

**Issue:** [#322](https://github.com/mayusuk/agent-loop/issues/322) (bug)
**Branch:** `issue/322-release-gate-tier-2-the-coder-token-is`
**Base:** `origin/main @ 5bc05de` (checked before branching)
**Status:** Done

## Summary

Tier 2 minted the CODER token with UseCoderPush (pull_requests read), so OpenChange got 403. It now uses UseCoderWorker; the use table is a variable a unit test checks.

## Context

Root cause: tools/release-gate/runcmd.go liveEnv used UseCoderPush for CODER. The conformance suite calls OpenChange as coder (needs pull_requests write) and the driver pushes (contents write); INTEGRATION-SPEC §9.1 coder worker has both.

## Approach

Move the identity/use/role list into package var tier2Uses; liveEnv ranges over it. Test in tools/release-gate/tier2uses_test.go.

## Steps

- [x] Extract tier2Uses, switch CODER to UseCoderWorker, add tests.

## Acceptance criteria

- Unit test asserts the use per identity and fails if CODER uses UseCoderPush.
- Decisions record the use per identity.

## Decisions

- **D1** [ambiguity] INTEGRATION-SPEC §9.1 tier 2 tokens: CODER gets coder-worker (pull_requests write, contents write; OpenChange and driver pushes), REVIEWER keeps reviewer-worker (pull_requests write for reviews, contents read), LOOP keeps loop (issues/pull_requests/contents write, checks/statuses/administration read; covers its adapter writes and status reads). Why: the live harness passes one token per identity to the adapter, so each needs its worker scope, not the handler scope.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. No follow-up issues.
