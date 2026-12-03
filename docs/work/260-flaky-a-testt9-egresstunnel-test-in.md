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

In `internal/runners/dockerfiles/tunnel.js`, CLOSE uses `destroySoon()` (flush, then close) instead of `destroy()`. After CLOSE the socket is paused and dropped from `socks`, so its peer feels backpressure and nothing it writes is framed (`s.closing` also makes the data handler ignore reads). A flush deadline (D1) destroys a socket that can't flush. Tests (`internal/runners/tunnel_test.go`) preload a stub with `node -r`: `TestT9_EgressTunnelCloseFlushesQueuedData` corks the socket so the data is certainly queued at CLOSE; `TestT9_EgressTunnelCloseBoundsAHalfOpenSocket` makes writes never finish and checks the deadline, the pause and that nothing is framed. Each waits on an OPEN(2) barrier, so there is no retry and no skip.

## Steps

- [x] Reproduce with -race and high -count.
- [x] Fix CLOSE handling in tunnel.js.
- [x] Show 250+ passing runs.

## Acceptance criteria

- TestT9_EgressTunnel* pass 200+ runs under -race, with no assertion loosened.

## Decisions

- **D1 (spec gap, TECHNICAL-SPEC T9 "Limits and refusals"):** after a CLOSE frame, a socket that hasn't flushed within 30 s (`flushMs`) is destroyed, and any data it still queued is dropped. 30 s matches the other limits in that list. `AGENT_LOOP_TUNNEL_FLUSH_MS` overrides the value, for tests: a non-number or 0 falls back to 30000, a negative value fires after about 1 ms. Both sides read it, and the listen side runs through `docker exec` in the handler's container, so a run environment that sets it changes the listen side's limit. The worker never sets it. Spec follow-up: add this limit to T9 "Limits and refusals".

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

CLOSE now flushes queued data before closing, pauses the socket, and bounds the flush at 30 s (D1). No other follow-ups.
Review round 1: R1 added TestT9_EgressTunnelCloseFlushesQueuedData. R2 fixed: after CLOSE the socket is paused and its reads are not forwarded, with the flush deadline; TestT9_EgressTunnelCloseBoundsAHalfOpenSocket.
Review round 2: R1 fixed: the flush test corks the socket through a `node -r` stub, with an OPEN(2) barrier; on the old `destroy()` it failed 20 of 20 runs. R3 fixed: the half-open test uses a stub whose writes never finish, and checks the deadline (closes at about 1.5 s, not before 1 s), backpressure and that the peer's marker is not framed, with no retry and no skip. Measured: deadline removed 3 of 3 fail (10 s timeout); pause removed 3 of 3 fail; pause and guard both removed 3 of 3 fail; the `s.closing` guard alone is redundant while the pause is in (reads stop), so removing only it passes; kept as a second line. R4 fixed: D1. R5 fixed: this plan.
