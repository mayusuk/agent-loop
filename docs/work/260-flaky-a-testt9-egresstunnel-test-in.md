# Work plan: Flaky: a TestT9_EgressTunnel test in internal/runners fails now and then under go test -race

**Issue:** [#260](https://github.com/mayusuk/agent-loop/issues/260) (bug)
**Branch:** `issue/260-flaky-a-testt9-egresstunnel-test-in`
**Base:** `origin/main @ 3c8b617` (checked before branching)
**Status:** Done

## Summary

Fix a data-loss race in the egress tunnel (`tunnel.js`) that made `TestT9_EgressTunnelCarriesConnectionsToTheProxyPort` fail now and then: a close frame destroyed a socket that still had queued data.

## Context

Reproduced with `go test -race -count=60 -run TestT9_EgressTunnel ./internal/runners/`: "echoed 3095900 bytes, want 3145728". Root cause: the CLOSE frame handler called `s.destroy()`, which drops bytes still queued in the socket after backpressure. The peer sends DATA, END, CLOSE in order, so CLOSE can arrive while earlier DATA is still unflushed. This is a real bug in the tunnel, not only the test.

## Approach

In `internal/runners/dockerfiles/tunnel.js`, CLOSE uses `destroySoon()` (flush, then close) instead of `destroy()`. The existing test is the regression test; it is unchanged.

## Steps

- [x] Reproduce with -race and high -count.
- [x] Fix CLOSE handling in tunnel.js.
- [x] Show 250+ passing runs.

## Acceptance criteria

- TestT9_EgressTunnel* pass 200+ runs under -race, with no assertion loosened.

## Decisions

None.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

CLOSE now flushes queued data before closing. No follow-ups.
Review round 1: R1 added TestT9_EgressTunnelCloseFlushesQueuedData (fails on the old destroy()). R2 fixed: after CLOSE the socket is paused and its reads are not forwarded, and a flush deadline (30 s, `AGENT_LOOP_TUNNEL_FLUSH_MS` for tests) destroys a socket whose peer never reads; TestT9_EgressTunnelCloseBoundsAHalfOpenSocket.
