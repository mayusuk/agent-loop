# Work plan: TestD53_AStoppedBuildLeavesNothing sometimes fails in the first full test run on a busy machine

**Issue:** [#700](https://github.com/mayusuk/agent-loop/issues/700) (bug)
**Branch:** `issue/700-testd53-astoppedbuildleavesnothing`
**Base:** `origin/main @ 0e8e45b` (checked before branching)
**Status:** Draft

## Summary

`TestD53_AStoppedBuildLeavesNothing` could stop the fake `docker build` before it was ready for SIGTERM, and gave it only 300 ms to react. On a busy machine it then failed with "docker build got no SIGTERM". The test now waits for the fake to be ready and no longer depends on how fast it reacts. Separately, the tunnel tests' `startTunnel` gets the same wait for Node as the egress proxy's helper (finding R1 of the review of #711). Only test code changes.

## Context

- The assertion that fails is `docker build got no SIGTERM` (`internal/runners/docker_build_test.go`): the fake never wrote `build-term`. It was caught in 4 of 96 runs, with 48 copies of the test side by side at macOS background priority. Nothing else failed in them.
- Root cause: the test assumes the fake CLI handles SIGTERM quickly, and nothing makes sure of it. There are two gaps, and each gives exactly this failure:
  - **Handler not ready.** The fake starts its plugin first and calls `signal.Notify` after it. The test cancels as soon as the plugin has written its PID. A SIGTERM that arrives in between ends the fake at once.
  - **Grace too short.** The fixture's `KillGrace` is 300 ms. `dockerGroup` ends the CLI with SIGKILL after it, whether or not the fake has got as far as writing `build-term`.
- Proof, with a temporary copy of the test file (`go test -overlay`) and one test process: a 400 ms delay before `signal.Notify`, and separately a 400 ms delay between the signal and the write, each fail with that assertion and no other.
- In 96 more runs with timestamps, none failed, but one had its handler ready 60 ms after the test decided to cancel, and the slowest reaction took 109 ms of the 300. So the first gap's order does happen. The 4 failures themselves had no timestamps, so which gap each one hit isn't known.
- The product isn't at fault: `dockerGroup` sends the whole group SIGTERM, and SIGKILL after the grace, as TECHNICAL-SPEC §7.2 says. A real CLI that is stopped before it handles SIGTERM just ends.
- The issue's other suspect, the 2 s for the plugin to end after the build returns, wasn't seen failing. It is real time for the kernel and init to end a killed process, so it can be longer at no cost.
- `startTunnel` (`internal/runners/tunnel_test.go`) polls for the `ready` file for about 10 s, doesn't notice an exit, and reports only "the tunnel didn't listen".

## Approach

Test code only.

`docker_build_test.go`:

- The fake installs its SIGTERM handler before it starts the plugin, so the plugin's PID file means that the fake is ready.
- The test gets two cases, because one grace can't serve both: a long grace is needed so that a slow fake isn't killed, and a short one so that a plugin that ignores SIGTERM doesn't hold the test up.
  - The plugin ends on SIGTERM, grace one minute: the CLI got SIGTERM, and both are gone.
  - The plugin ignores SIGTERM, grace 300 ms: the plugin is gone, so the group got SIGKILL. It doesn't check `build-term`, since the CLI may be killed first.
- The plugin gets 30 s to be gone, and is killed if the test fails, so a failure leaves no process behind.

`tunnel_test.go`, as its own commit: a `runTunnel` that returns an error, as `runEgress` does. The wait ends on the `ready` file, the exit of either side, or one minute, and the error carries both sides' stderr.

## Steps

- [x] Stop the build only when the fake is ready, and don't time its reaction
- [x] `startTunnel` waits for Node as `startEgressWith` does, with a test for an exit (R1 of #711)

## Acceptance criteria

- The cause is named, with the assertion that failed.
- The test passes 50 times in a row under load, and still fails when a stopped build leaves its plugin running or gets no SIGTERM.
- From R1 of #711: `startTunnel` waits as long as `startEgressWith`, ends the wait when a side exits, and gives the cause.

## Decisions

None.

## Verification

_Filled in with the results._

## Risks and open questions

- If a stopped build gets no SIGTERM, the first case takes about two minutes to fail. It passes in about a second.

## Outcome

_Filled in before shipping._
