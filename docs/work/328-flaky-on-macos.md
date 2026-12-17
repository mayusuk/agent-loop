# Work plan: Flaky on macOS: TestCredentialHelperServerRules, credential-helper exits 1 on 'shutdown: socket is not connected'

**Issue:** [#328](https://github.com/mayusuk/agent-loop/issues/328) (bug)
**Branch:** `issue/328-flaky-on-macos`
**Base:** `origin/main @ 1175ba1` (checked before branching)
**Status:** Done

## Summary

`agent-loop credential-helper` half-closes its socket after sending the request. When the worker's helper server has already answered and closed the connection, macOS's `shutdown(2)` returns ENOTCONN and the helper exited 1, so git got no credentials even though the answer was waiting in the socket. The helper now treats ENOTCONN from the half-close as "the server is done" and reads the answer.

## Context

- TECHNICAL-SPEC §7.3: git gets the push token through a credential helper served by the worker over a per-run Unix socket (`internal/runners/credhelper.go`).
- The exchange: the client (`CredentialHelperMain`) writes `op\n` plus git's attributes, calls `CloseWrite` (shutdown SHUT_WR), then copies the answer to stdout. The server (`credServer.handle`) reads up to the first blank line or EOF, writes the answer and closes.
- **Root cause.** git ends its attributes with a blank line, so the server can read the whole request, answer and close before the client reaches `CloseWrite`. On Linux, `shutdown` on a Unix stream socket whose peer has closed succeeds; on macOS (XNU) it fails with ENOTCONN. The client treated that as fatal (`exit 1: ... shutdown: socket is not connected`), although the answer was already in its receive buffer. Reproduced on macOS: `go test -race -count=3000 -cpu=1,2,8 -run 'TestCredentialHelperServerRules$' ./internal/runners/` failed once in 9000 runs with exactly the CI error.
- The fix belongs on the client side: the server may close as soon as it has a complete request (it has the full request and its answer is written), and it must not depend on the client half-closing. Making the server wait for EOF would only hide the race and would hold connections open for clients that never half-close.

## Approach

- `CredentialHelperMain`: if `CloseWrite` fails with `syscall.ENOTCONN`, carry on and read the answer; any other error is still fatal.
- A test-only hook (`credHelperBeforeCloseWrite`, a no-op in production) runs between writing the request and the half-close, so a test can make the server answer and close first, deterministically.

## Steps

- [x] Test `TestT8_CredentialHelperReadsTheAnswerWhenTheServerClosesFirst`: the server answers and closes before the helper half-closes; the helper must print the answer and exit 0. Fails on macOS before the fix.
- [x] Fix: ignore ENOTCONN from the half-close in `CredentialHelperMain`.

## Acceptance criteria

- A test that reproduces the peer-closed-first ordering deterministically fails before the fix and passes after.
- `go test -race -count=50 -run TestCredentialHelperServerRules ./internal/runners/` passes on macOS.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.3: The credential exchange ends when the server closes after a complete request (blank line or EOF); the helper's half-close is advisory, and ENOTCONN from it (the server already closed, macOS) is not an error: the helper reads the answer and exits 0. Why: the spec doesn't describe the socket exchange's framing, and the server is free to close once it has the request.

## Verification

- The flake reproduction loop above, before and after the fix.
- `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

- On Linux the new test passes before the fix too (Linux's `shutdown` doesn't report a closed peer); it is the macOS CI job that proves it.

## Outcome

Done as planned. `CredentialHelperMain` ignores ENOTCONN from its half-close; other errors stay fatal. The new test failed 20 of 20 runs on macOS before the fix and passes 200 of 200 after; the original flake (1 failure in 9000 runs of `TestCredentialHelperServerRules` with `-count=3000 -cpu=1,2,8`) passes 9000 of 9000 after, and `TestCredentialHelperServesThePushTokenAndNothingForReview` passes 100 of 100. No follow-up issues.
