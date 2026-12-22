# Work plan: Flaky in release.yml: TestT9_DockerRunNetworkAllowsOnlyTheAllowlist dial side reads nothing

**Issue:** [#573](https://github.com/mayusuk/agent-loop/issues/573) (bug)
**Branch:** `issue/573-flaky-in-release-yml-testt9`
**Base:** `origin/main @ 9213da7` (checked before branching)
**Status:** Done

## Summary

`TestT9_DockerRunNetworkAllowsOnlyTheAllowlist` sometimes saw a tunnel side read "". The fake docker created its record file before writing it, and the run's normal teardown could kill the fake in between. The fake now renames the record into place whole. No product change.

## Context

The fake tunnel side kept the line it read with `os.WriteFile`, which creates the file and then writes it. The fake `start` (mode `tunnel`) exits as soon as both files exist. `Docker.start` then cancels the tunnel's context, which SIGKILLs both `docker exec` fakes. A kill between the create and the write leaves an empty file, so the test reports `read ""`. CI's failure took 0.99 s, so it was not the fake `start` giving up after its 5 s wait.

The issue's guess, a single read racing the listener's write, is wrong: `ReadString` blocks until a newline or EOF, and the listen side prints its line before it does anything else.

The product: `Docker.tunnel` joins the two sides with OS pipes and copies nothing itself, and it is cancelled only when the handler's container has ended or the run is stopped. TECHNICAL-SPEC T9 says both sides end then. Bytes still in the tunnel at that point can be dropped, but the handler they belong to is gone. The close of one connection during a run was #260's bug (`tunnel.js` destroyed a socket with queued data). That fix is still in place, and this test's fake doesn't run `tunnel.js`, so it is a different pattern.

## Approach

`fakeTunnel` in `internal/runners/docker_test.go` writes to a `.tmp` name and renames it, so a file that exists is complete. The test still asserts the same things.

## Steps

- [x] Reproduce the failure by widening the window.
- [x] Rename the record into place, and show the widened window no longer fails.

## Acceptance criteria

- The test doesn't race, and still proves that each side's stdout reaches the other's stdin.

## Decisions

None.

## Verification

All with `go test -race`, on this test only. The rows with a pause, an unjoined tunnel or the old fake are temporary edits, not committed.

| Case | Result |
|---|---|
| Old fake, 300 ms pause between the create and the write | 10 of 10 fail, with the issue's message |
| New fake, same pause before the rename | 10 of 10 pass |
| New fake, `dial.Stdin` not joined to the listen side in `docker.go` | 10 of 10 fail, so the test still catches a broken tunnel |
| Old fake, no pause, under load | 275 of 275 pass: the natural window is too small to hit here |
| New fake, no pause, under load | 150 of 150 pass |
| `TestT9_FakeTunnelRecordIsReplacedWhole`, new fake | 20 of 20 pass |
| `TestT9_FakeTunnelRecordIsReplacedWhole`, old fake | 20 of 20 fail |

## Risks and open questions

The CI failure itself was not caught in the act. The cause is inferred from the code, the failure's timing and the widened window giving the same message.

## Outcome

Done as in Approach.
Review round 1: R2 fixed: the assertion reports the read error, so a record that was never written no longer looks like an empty one. R3 fixed: `TestT9_FakeTunnelRecordIsReplacedWhole` checks without a sleep that the record is replaced, not written in place. This plan had wrongly said such a test would need a sleep.
