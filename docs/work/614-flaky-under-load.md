# Work plan: Flaky under load: TestProcessesLeftBehindAreStoppedWhenTheHandlerExits overruns its 3 s bound

**Issues:** [#614](https://github.com/mayusuk/agent-loop/issues/614), [#615](https://github.com/mayusuk/agent-loop/issues/615) (bugs)
**Branch:** `issue/614-flaky-under-load`
**Base:** `origin/main @ e05127b` (checked before branching)
**Status:** Done

## Summary

Tests of the local runner (#614) and of the starter handler's `claude` package (#615) failed on a busy machine because they gave the fake handler or fake `claude` a fixed time to start. They now wait for the event they need. Product behaviour doesn't change.

## Context

- Root cause: the machine's process start time, not the product. Making the fakes start 4 s late gives the issues' exact errors every time: `Run waited 4.5s for a process left behind`, `no child pid`, `err = time limit reached, want claude's own exit status`, `err = context canceled, ...`.
- #614: the 3 s bound measured how long processes take to start. `TestNFR7AC1_ProcessesThatLeftTheGroupAreStopped`, next to it, has the same fault (a 2 s time limit and a 6 s bound) and fails the same way.
- #615: the stop came 0.5 s or 1 s after the start, whether or not the fake had got that far. `TestD5_UsageKeptWhenRunTimesOut` has the same fault.
- `Options.StopAt` is fixed before `claude` starts, so a test can't tie it to an event without a hook. `Local.after` (#547) is the precedent.

## Approach

- `internal/runners/local_test.go`: use the `waits` hook to check what the runner waits for. For a process left behind, the process sleeps for an hour, the time limit is 1 min and the grace is 2 min, so any wait for the process or the grace shows.
- `handlers/internal/claude/claude.go`: an unexported `Options.withDeadline`, nil outside tests. The tests' version ends the context when an event happens: the fake is about to sleep, has printed its output, or has exited. One new test keeps the real stop time covered.
- `internal/runners/docker.go` and `docker_test.go` are left alone (open PR #617).

## Steps

- [x] #614: local runner tests
- [x] #615: `claude` package tests

## Acceptance criteria

- #614: the test proves the runner doesn't wait for the process, without a wall-clock limit that a busy machine can reach.
- #615: the tests wait for the event they need, and still fail if the behaviour breaks.

## Decisions

None.

## Verification

- Fakes that start 4 s late: every old test above fails, every new one passes.
- Each guarded behaviour broken in a copy of the code, and the new tests fail each time. `claude`: a stop after exit reported as a time limit or cancellation; the group not signalled; no SIGKILL after the grace; the stop time ignored; usage lost at the stop. Local runner: the runner waits for the group; the supervisor or the runner waits out the grace; nothing left behind is killed; processes outside the group not killed.
- Copies run at once with `-race` and added load (12 cores): runner tests, old 10 of 10 copies failed, new 0 of 10; `claude` tests, old 33 of 40 failed, new 0 of 40 (load average up to 89).

## Risks and open questions

- `TestFR18AC4_ExitBeforeStopTime...` still needs the stop to land within the 5 s grace after `claude` exits (it was a window of about 2 s that also included the start). If it is ever missed, the test says so.
- `TestFR18AC4_TimeLimitIsFailed` in `handlers/internal/stage` also gives its fake a fixed time (about 5 s) to commit. It isn't in either issue and hasn't been seen to fail, so it is unchanged.

## Outcome

Done as planned. The failures were in the tests, not the product: the only product change is the unexported `Options.withDeadline` hook. No user-visible change, so no user docs change. No follow-up issues.
