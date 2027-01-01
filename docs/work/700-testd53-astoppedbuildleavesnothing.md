# Work plan: TestD53_AStoppedBuildLeavesNothing sometimes fails in the first full test run on a busy machine

**Issue:** [#700](https://github.com/mayusuk/agent-loop/issues/700) (bug)
**Branch:** `issue/700-testd53-astoppedbuildleavesnothing`
**Base:** `origin/main @ 0e8e45b` (checked before branching), rebased onto `51b85b7`
**Status:** Done

## Summary

`TestD53_AStoppedBuildLeavesNothing` could stop the fake `docker build` before it was ready for SIGTERM, and gave it only 300 ms to react. On a busy machine it then failed with "docker build got no SIGTERM". The test now waits for the fake to be ready and no longer depends on how fast it reacts. Separately, the tunnel tests' `startTunnel` gets the same wait for Node as the egress proxy's helper (finding R1 of the review of #711), and the test `TestFR15AC2_TheSlotIsFreeBeforeTheRunsEndIsRecorded` can report its own failure again (finding R1 of the review of #713). Only tests change.

## Context

- The assertion that fails is `docker build got no SIGTERM` (`internal/runners/docker_build_test.go`): the fake never wrote `build-term`. It was caught in 4 of 96 runs, with 48 copies of the test side by side at macOS background priority. Nothing else failed in them.
- Root cause: the test assumes the fake CLI handles SIGTERM quickly, and nothing makes sure of it. There are two gaps, and each gives exactly this failure:
  - **Handler not ready.** The fake starts its plugin first and calls `signal.Notify` after it. The test cancels as soon as the plugin has written its PID. A SIGTERM that arrives in between ends the fake at once.
  - **Grace too short.** The fixture's `KillGrace` is 300 ms. `dockerGroup` ends the CLI with SIGKILL after it, whether or not the fake has got as far as writing `build-term`.
- Proof, with a temporary copy of the test file (`go test -overlay`) and one test process: a 400 ms delay before `signal.Notify`, and separately a 400 ms delay between the signal and the write, each fail with that assertion and no other.
- In 96 more runs with timestamps, none failed, but one had its handler ready 60 ms after the test decided to cancel, and the slowest reaction took 109 ms of the 300. So the first gap's order does happen. The 4 failures themselves had no timestamps, so which gap each one hit isn't known.
- The product isn't at fault: `dockerGroup` sends the whole group SIGTERM, and SIGKILL after the grace. The process group is described in `dockerGroup`'s own comment, because buildx is what cancels the build in the daemon. TECHNICAL-SPEC §6.5 gives the same order, SIGTERM and then a kill after the grace, for the handler's container; the specs have no such rule for a build. A real CLI that is stopped before it handles SIGTERM just ends.
- The issue's other suspect, the 2 s for the plugin to end after the build returns, wasn't seen failing. It is real time for the kernel and init to end a killed process, so it can be longer at no cost.
- The old test also couldn't see whether the plugin got SIGTERM, because its plugin ignored it.
- `startTunnel` (`internal/runners/tunnel_test.go`) polls for the `ready` file for about 10 s, doesn't notice an exit, and reports only "the tunnel didn't listen". The tunnel tests that start a side without it have the same weakness: they give Node 5 s or 10 s to start.
- `TestFR15AC2_TheSlotIsFreeBeforeTheRunsEndIsRecorded` (`internal/workflows/untaken_test.go`) polls for a minute, but its test environment panics after 10 idle seconds. So a slot released too late ended the package's run with a panic, and not with the test's own message.

## Approach

Tests only.

`docker_build_test.go`:

- The fake installs its SIGTERM handler before it starts the plugin, so the plugin's PID file means that the fake is ready.
- The test gets two cases, because one grace can't serve both: a long grace is needed so that a slow fake isn't killed, and a short one so that a plugin that ignores SIGTERM doesn't hold the test up.
  - The plugin ends on SIGTERM, grace one minute: the CLI and the plugin each got SIGTERM, and both are gone.
  - The plugin ignores SIGTERM, grace 300 ms: the plugin is gone, so the group got SIGKILL. It doesn't check `build-term`, since the CLI may be killed first.
- The plugin gets 30 s to be gone, and is killed if the test fails, so a failure leaves no process behind.

`tunnel_test.go`, as its own commit: a `runTunnel` that returns an error, as `runEgress` does. The wait ends on the `ready` file, the exit of either side, or one minute, and the error carries both sides' exit and stderr: one side's exit ends the other, so naming one could name the wrong one. The tests that start a side directly wait for it with `nextConn`, which has the same limit and also ends when the side exits. `wait` has that limit too.

`untaken_test.go`, as its own commit: an idle time-out of one minute for this test, and a poll of up to 30 s. The work plan of #694 still says "up to a minute". It isn't corrected here: the review tooling counts the decisions of every work plan that a PR changes as that PR's own, and #694's D1 is already filed in #712.

## Steps

- [x] Stop the build only when the fake is ready, and don't time its reaction
- [x] `startTunnel` waits for Node as `startEgressWith` does, with a test for an exit (R1 of #711)
- [x] The late-slot test fails its assertion and doesn't panic (R1 of #713)
- [x] Review round 1: the plugin must get SIGTERM, and every tunnel test gives Node a minute

## Acceptance criteria

- The cause is named, with the assertion that failed.
- The test passes 50 times in a row under load, and still fails when a stopped build leaves its plugin running or gets no SIGTERM.
  - How far this is met: 50 of 50 passed in a row under light load, before the review's changes (one process at background priority, with the full check suite beside it for about the first 2 min 45 s of 4 min 34 s) and after them (the same process with no suite beside it). It wasn't repeated under the heavier load that made the old test fail (48 copies side by side), because live tests were running on the same laptop.
- From R1 of #711: `startTunnel` waits as long as `startEgressWith`, ends the wait when a side exits, and gives the cause.
- From R1 of #713: a slot released too late fails the test's assertion, and the package's other tests still run.

## Decisions

None.

## Verification

All with `-race`. The changed product code and delays below were temporary overlays (`go test -overlay`), never in the branch.

- **The old test fails** with either 400 ms delay (see Context). **The new one passes** with the same two delays.
- **It still catches a broken stop.** Without the SIGKILL to the group, "on SIGKILL" fails with `the plugin still runs`. Without the SIGTERM, "on SIGTERM" fails with `docker build got no SIGTERM`. With SIGTERM sent to the CLI alone, it fails with `the plugin got no SIGTERM`.
- **50 passes in a row**, before the review's changes: one process with `-test.count=50` at background priority (`taskpolicy -b`), 50 of 50, in 4 min 34 s. The full check suite ran beside it for about the first 2 min 45 s. A pass took 3.2 s to 19.3 s, against about 1.5 s normally. This load is lighter than the 48 side-by-side copies that made the old test fail. That load wasn't repeated with the new test, because live tests were running on the same laptop.
- **After the review's changes**, the same process passed 50 of 50 again in 3 min 42 s, 2.8 s to 5.8 s a pass, with no suite beside it.
- **Tunnel:** with Node held up for 13 s, the old helper fails after 10.7 s with "the tunnel didn't listen" and the new one passes. With the limit cut to 2 s by hand, the failure shows both sides' stderr. Neither has a permanent test, since a slow start would add over 10 s to the package. The exit test passed 10 times in a row, and the tunnel and egress tests 3 times. With a `node` that starts 11 s late, the three tests that start a side directly failed before the review's change and pass after it.
- **Late slot:** with `slot.release` moved after `RunFinished` in `item.go`, the old test panics after 10 s and the next test never runs. The new one fails with `slots held when each run's end was recorded = [1 1], want none`, and the next test passes. With the product as it is, it passed 10 times.

## Risks and open questions

- If a stopped build gets no SIGTERM, the first case takes about two minutes to fail. It passes in about a second.
- If a slot is released too late, the late-slot test takes about a minute to fail, 30 s for each of its two runs.

## Outcome

Done as planned. The two findings from other reviews were added on request, each as its own commit.

Review round 1 of #716: all three findings led to changes, with no pushbacks. The test now checks that the plugin gets SIGTERM (R1), every tunnel test gives Node a minute to start (R2), and the source of the SIGTERM rule is corrected (R3). The correction to #694's work plan was taken out of this PR.

Product behaviour doesn't change, so the user docs, the specs and the changelog don't either. No follow-up issues were filed.
