# Work plan: Egress proxy tests fail when Node takes over 5 seconds to start on a busy runner

**Issue:** [#708](https://github.com/mayusuk/agent-loop/issues/708) (bug)
**Branch:** `issue/708-egress-proxy-tests-fail-when-node-takes`
**Base:** `origin/main @ d04dfb1` (checked before branching)
**Status:** Done

## Summary

The tests that run the egress proxy failed when Node took more than about 5 seconds to start. Their helper now waits up to a minute, stops waiting as soon as the proxy exits, and puts the proxy's stderr in the failure. Only test code changes.

## Context

- Root cause: `startEgressWith` (`internal/runners/egress_test.go`) checks for the proxy's `ready` file about 200 times, 25 ms apart, then fails with "the egress proxy didn't start". So a start of over 5 s fails whatever test called it.
- A Node preload that blocks for 6 s before `egress.js` loads gives the same failure, in 5.23 s, as the two in CI (5.21 s and 5.09 s).
- In the CI job the proxy was slow, not broken: the helper passed Node's stderr through, and the job's log has no Node error.
- The old loop also couldn't see a proxy that had exited, for example because another process took its port. It waited the full 5 s and gave the same message.
- The product's own limit, `ProxyStartLimit` (15 s, TECHNICAL-SPEC §7.2), isn't involved: these tests run `egress.js` directly.

## Approach

`internal/runners/egress_test.go` only:

- `runEgress` holds the start and the wait, and returns an error, so that a test can check how a failed start is reported. `startEgressWith` calls it and fails the test on an error. Its callers don't change.
- The wait ends on the first of: the `ready` file, the process's exit, or one minute.
- The error for an exit and the error for the time limit differ, and both carry the proxy's stderr. Stderr from a proxy that did start is logged if its test fails.

## Steps

- [x] A test with a proxy that takes 6 s to start, which fails because of the bug
- [x] Wait up to a minute, end early when the proxy exits, and report its stderr, with a test for the exit

## Acceptance criteria

The issue lists none. From its suggested fix:

- A start that takes longer than 5 s doesn't fail a test.
- A proxy that exits before it listens fails the test at once, not at the time limit.
- The failure shows the proxy's stderr, and tells a proxy that can't start from a slow one.

## Decisions

None.

## Verification

- Before the fix, the slow-start test failed with the issue's error after 5.23 s. After it, the test passes in 6.1 s.
- The tests that use the proxy or the tunnel passed 3 times in a row with `-race`. They were not run under heavy load, because live tests were running on the same laptop.
- The time-limit branch has no test, since one would take a minute. It was checked once by hand with the limit cut to 2 s: the test failed with "the egress proxy didn't start within 2s" and the proxy's stderr, and no Node process was left.

## Risks and open questions

- The slow-start test adds about 6 s to the package, which takes about 110 s.
- `startTunnel` (`tunnel_test.go`) waits 10 s for Node in the same way. It hasn't been seen failing and the issue doesn't name it, so it is left alone.

## Outcome

Done as planned, in `internal/runners/egress_test.go` only. Product behaviour doesn't change, so there is no change to the user docs, the specs or the changelog. No follow-up issues were filed.
