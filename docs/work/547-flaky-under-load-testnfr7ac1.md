# Work plan: Flaky under load: TestNFR7AC1_DockerHandlerThatNeverExitsIsKilledAndRemoved overruns its time bound

**Issue:** [#547](https://github.com/mayusuk/agent-loop/issues/547) (bug)
**Branch:** `issue/547-flaky-under-load-testnfr7ac1`
**Base:** `origin/main @ 9213da7` (checked before branching)
**Status:** Done

## Summary

The docker runner's never-exits test bounded the whole of `Run` at 5 s, but most of `Run` is launching the docker CLI about ten times, which has no bound on a busy machine. The test now checks what the runner waits for and the order of its docker calls. The search also found a real runner fault: a `docker kill --signal TERM` that is slow or never returns put SIGKILL off, or stopped it being sent at all. That is fixed too.

## Context

- PRODUCT-SPEC NFR-7 AC1, FR-16 AC1; TECHNICAL-SPEC §6.5 (time limit); #164 D8.
- The unit test uses the test binary as a fake `docker`, so Docker Desktop plays no part in the failure. `Run` starts it one call after another: seven times before the handler starts (rm, create, cp, start, exec, create, cp) and two or three times to stop and remove it. Each start of the race-enabled binary took 0.1 to 0.6 s at a load of about 25.
- Proof, timestamps of each call (`ignore-term`):

  | | handler started | limit to end of stop | Run returned | bound |
  |---|---|---|---|---|
  | loaded Mac, no delay (load ~25) | 2.34 s | 1.64 s | 4.17 s | 5 s |
  | fake docker sleeps 0.5 s per call | 4.56 s | 2.54 s | 7.69 s | 5 s, fails |

  `hang` with the 0.5 s delay: started at 6.05 s, returned at 8.44 s, fails. The delay alone reproduces the issue's 5.15 to 7.83 s. The 1 s limit itself was kept in every run.
- Second race: the 1 s limit could pass before the fake handler had set up its signal handling or written its pid.
- Runner fault: `Docker.stop` started the grace only when the TERM call returned, and TERM and KILL shared one context of grace + 1 minute. A TERM call that hung used it all up, so `docker kill` was never run and the container ran on until `docker rm -f`, over a minute after its limit.
- The local sibling, `TestNFR7AC1_HandlerThatNeverExitsIsStoppedWithItsChildren`, has the same fault: a 4 s bound around git, supervisor and handler launches, and a limit that can pass before the pid file is written.

## Approach

- `Docker` and `Local` get an unexported `after` hook for the limit and stop timers (nil is `time.After`). The tests record each wait, still in real time, and hold the limit until the handler is ready. They assert the exact waits (limit, grace, ...), that TERM then KILL then rm happen in order, and that nothing is left.
- `Docker.stop` starts the grace when it asks for SIGTERM, runs that call beside the timer, and gives SIGKILL its own one-minute context.
- Every docker CLI call gets a 1 s `WaitDelay` (`pipeWait`), so a `docker` that is a wrapper script around a hung CLI can't hold up SIGKILL or the removal. A call that succeeded stays a success when something it started still holds its output.
- A late stop is caught by a race, not a clock: once the limit is over, SIGKILL and the removal must be done before a 5 s sleep and ten launches of the fake docker, which a busy machine slows down too.
- `docker_test.go` stays small: #573 is worked separately.

## Steps

- [x] Tests that fail because of the runner fault and don't depend on machine speed, with the runner fix.

## Acceptance criteria

- The two never-exits tests pass however slow process launches are, and still prove NFR-7 AC1: stopped at the limit, container or processes gone.
- SIGKILL follows the grace even when the SIGTERM call never returns.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.5: "`docker kill -s TERM`, then `docker kill` after the grace (…, as the local runner)" is read as: the docker runner's grace runs from the moment it asks for `docker kill -s TERM`, not from when that call returns, and a TERM call still running at the end of the grace is stopped before `docker kill`. Why: a slow or hung daemon call must not extend a run past its limit plus the grace; the local runner already counts this way. A handler whose SIGTERM is delivered late gets less of the grace.

## Verification

- New tests with every fake docker call delayed by 1 s: pass (`Run` takes about 11 s).
- New tests on the old `stop`: `term call never returns` fails with "no docker kill after the grace" after 74 s.

- Temporary changes to `docker.go`, each caught by the test's own assertion:

  | Change | Failing cases |
  |---|---|
  | TERM runs synchronously with its own 20 s context | both hung-TERM cases |
  | `endTerm` sleeps 20 s before it cancels TERM | all four |
  | no `WaitDelay` in `Docker.docker` | wrapped hung TERM |
  | no `WaitDelay` on the attached, relay and tunnel calls | wrapped hung TERM |

## Risks and open questions

- The race allows a stop about 5 s plus ten launches late, and doesn't cover the time before the limit starts. The live test keeps a one-minute bound against real Docker.

## Outcome

Done as planned. `TestDockerRunStoppedWhenCancelled` got a one-minute grace, since the grace can now end a slow SIGTERM call.

Not changed: two other wall-clock bounds in `local_test.go` (3 s for a process left behind, 6 s in the `setsid` test) have the same weakness, but neither has been seen to fail.

Review round 1: R1 (late SIGKILL not caught) and R2 (no `WaitDelay`) led to changes; D1 is now a reading of §6.5, not a gap. R3 is the CI merge condition and needs no change.
