# Work plan: Release gate tier 1: TestLiveTemporal_ComposeStack binds 127.0.0.1:7233, which the owner's real Temporal stack holds

**Issue:** [#320](https://github.com/mayusuk/agent-loop/issues/320) (bug)
**Branch:** `issue/320-release-gate-tier-1-testlivetemporal`
**Base:** `origin/main @ 5388e3b` (checked before branching)
**Status:** Done

## Summary

The live Compose test now publishes Temporal on a free loopback port instead of 7233, so it cannot collide with the owner's real stack, and registers `down -v` before `up`.

## Context

Root cause: the test copied compose.yaml verbatim (127.0.0.1:7233) and dialled 7233.

## Approach

`prepareComposeStack` (rewrites the port mapping in the copy; product compose.yaml unchanged) and `freeLoopbackPort` in live_temporal_test.go; a no-Docker unit test in live_compose_prep_test.go.

## Steps

- [x] Helper, test, cleanup-before-up.

## Acceptance criteria

- Free loopback port, dialled by the test; cleanup before up; helper with a unit test that fails without the rewrite.
- Also waits for the default namespace (auto-setup creates it after the port opens), which the old fixed-port run masked.

## Decisions

None.

## Verification

Live command run with the owner's stack holding 7233:
`AGENT_LOOP_LIVE=1 AGENT_LOOP_COMPOSE=1 go test -race -count=1 -run TestLiveTemporal_ComposeStack ./internal/workflows/`
Result: `ok ... 13.082s`; no `agent-loop-livetest` containers left. Re-run after review round 1. The live test does not run in CI (it needs Docker and AGENT_LOOP_COMPOSE=1); the release gate's tier 1 runs it.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned.

Review round 1: R1 fixed (one shared port helper for mapping and dial address, unit test asserts the exact mapping and dial address); R2 fixed (live command and result recorded above). No pushbacks.
