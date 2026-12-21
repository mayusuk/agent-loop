# Work plan: Live tier 2 flake: test driver file write gets 409 'does not match' after a push (C12)

**Issue:** [#509](https://github.com/mayusuk/agent-loop/issues/509) (bug)
**Branch:** `issue/509-live-tier-2-flake-test-driver-file`
**Base:** `origin/main @ 11c60df` (checked before branching)
**Status:** Done

## Summary

The live harness's GitHub driver (`githubtest.Driver`) writes files through the contents API by reading the file's blob SHA and then `PUT`ting with it. Right after an earlier push GitHub can still serve the old blob, so the write is refused with 409 "does not match", and now and then the contents API answers a 5xx. Both failed tier 2 on the v0.4.0 gate run. `Push` and `PushFiles` now re-read the file and retry such a write, a bounded number of times, without writing twice when a write that got a 5xx had in fact landed. The product's GitHub adapter is not touched.

## Context

- Issue #509: C12 failed with `PUT /contents/conformance.txt ... 409 "conformance.txt does not match <sha>"` (`tracker.go:377`, through `Driver.Push`), and C22 with a 500 from `PUT /contents/plans/c22-.../plan.md` (`conformance/plan.go:36`, through `Driver.PushFiles`). A rerun passed, so neither is a product bug.
- **Root cause:** `Driver.Push` (`internal/adapters/github/githubtest/driver.go`) and `Driver.PushFiles` do one `GET /contents/<file>?ref=<branch>` for the SHA and then one `PUT /contents/<file>`. The GET is retried on 5xx (#444), but the PUT goes through `callRepoRead`, which makes a write once (TECHNICAL-SPEC §14 "The harness's GitHub reads": writes are not retried because they carry no idempotency key). So a stale SHA (409 "does not match") or a 5xx on the PUT fails the case at once.
- A contents `PUT` is conditional on the SHA it carries: a second `PUT` with the same SHA after a landed first one is refused with 409 rather than applied twice. That, plus re-reading the file before each retry and checking whether it already has the content that was sent, is the idempotency guard the spec says plain writes lack.
- Existing patterns: `createRef` retries 422 "Reference update failed" with a bounded backoff (#323 D3); `callRepo` retries the ruleset-timeout answer (#383); `callRepoRead` retries reads with waits doubling from `ReadRetryStep` and the injectable `sleep` (#444). Tests: `readretry_test.go` uses an `httptest` stub and `SetSleep`.
- Tests must not call GitHub: the new tests use an `httptest` stub of the contents API.

## Approach

In `internal/adapters/github/githubtest/driver.go`, one helper used by both `Push` and `PushFiles`:

`writeContents(as, repo, branch, path, message, build func(old string) string) (ports.Commit, error)`

1. Read the file (`GET /contents/<path>?ref=<branch>`, which keeps its own read retries). Build the new content from the old (Push prepends its line; PushFiles ignores the old content).
2. `PUT /contents/<path>` with the SHA when the file exists.
3. On a 409 whose body says "does not match", a 5xx, or no answer: wait (doubling from `ReadRetryStep`, through `sleep`), re-read the file and try again, up to 4 tries in all. Any other error ends at once, as today.
4. After a 5xx or no answer, the write may have landed. If the re-read file already holds exactly the content last sent, the write is taken as done and the branch tip is returned instead of writing again.
5. When every try fails, the last error is returned with `(after N tries)` added, as reads do.

`Push` still numbers its push once (`d.pushes++` outside the retries), so a retried push writes the same line.

## Steps

- [x] 1. Failing tests (`internal/adapters/github/githubtest/writeretry_test.go`) against an `httptest` contents stub: a 409 "does not match" then success re-reads and retries (`Push` and `PushFiles`); a 5xx then success retries; a 5xx whose write landed is not written twice; every PUT refused fails after 4 tries with the last error and `(after 4 tries)`; another 4xx (422) is not retried. The retry tests fail on the base, which makes one PUT.
- [x] 2. `writeContents` with the bounded retry and the landed check; `Push` and `PushFiles` use it. Tests pass.
- [x] 3. Outcome, Decisions review, `verify --plan`.

## Acceptance criteria

- A 409 `does not match` on a driver file write re-reads the SHA and retries, up to a bounded number of attempts, before failing the case.
- A 5xx on a driver contents write is retried within the same bound.
- A fake-server test covers both retries (the first PUT refused, the retry succeeding) and the bound (every PUT refused fails with the last error).

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 "The harness's GitHub reads": the driver's contents writes (`Push`, `PushFiles`) are retried on a 409 whose body says "does not match", a 5xx, or no answer, 4 tries in all, waiting 1 s, 2 s and 4 s (the read retry's waits, from `ReadRetryStep`), re-reading the file before each retry. Other errors are not retried. When every try fails, the last error is reported with `(after N tries)`. Why: the issue asks for "a few times with a short backoff" and a bound; reusing the read retry's numbers keeps one backoff policy in the driver.
- **D2** [gap] TECHNICAL-SPEC §14 "The harness's GitHub reads" must be amended: it says the driver retries no write ("since the driver's writes carry no idempotency key"), and issue #509 (the owner's) asks for contents writes to be retried. The sentence should except the driver's contents writes (`PUT /contents`, used by `Push` and `PushFiles`), which are conditional on the blob SHA they replace, so a repeat of a landed write is refused with 409, not applied. On top of that, the content sent by every PUT that got a 5xx or no answer is kept for the rest of the retries; when a later read of the file holds any of it, that write landed, and the driver returns the branch tip without writing again, even if a stale read and a 409 came in between. A PUT whose content is what the file already held is never taken as landed, since the content can't tell a landed write from one that did not land: it is written again, at worst making a second commit with no change, so the caller always gets a new commit (the blob SHA can't tell them apart either, being the content's hash). Why: a retried push must not add a second commit or a second line, which the cases that count lines and commits would see (review R1, R3).
- **D3** [gap] TECHNICAL-SPEC §14: when a lost write is found to have landed, the commit returned is the branch tip read after it, not the write's own commit (the lost response had it). Why: the contents read has no commit, and the driver is the only writer to a case's branch at that moment.

## Verification

Unit tests only (`go test ./internal/adapters/github/githubtest/`). The live tier 2 is the owner's to run; the fix is for its flake, so the next gate run is where it shows.

## Risks and open questions

- The landed check compares the whole file. If a 5xx write did not land but the file already had the same content (PushFiles writing unchanged content), the retry is skipped and the tip returned; the file has the content asked for either way.
- The tip returned after a landed write could lag like other reads; the cases that use the commit gate on it, so a stale tip would show as a gate mismatch. Rare (needs a 5xx that landed), and recorded as D3.

## Outcome

`Push` and `PushFiles` in `internal/adapters/github/githubtest/driver.go` now write through `writeContents`, which retries a contents `PUT` refused with 409 "does not match", answered with a 5xx, or not answered, 4 tries in all (waits 1 s, 2 s, 4 s), reading the file afresh before each retry, and does not write again when a lost write is found to have landed. Tests in `writeretry_test.go` cover both retries for both writes, the fresh SHA, the landed write, the bound with the last error, and the errors that are not retried.

Deviations: none from the approach.

Review round 1: R1 (a landed 5xx write could be written again after a stale read and a 409) fixed by keeping every lost write's content for the rest of the retries, with a test of that sequence; R2 added tests for a write that gets no answer, landed and not; R3 rewrote D2 to say §14's "no write is retried" sentence must be amended. No pushbacks.

Review round 2: R4 (a PushFiles of unchanged content whose 5xx did not land was taken as landed and returned the old tip) fixed: a PUT that would not change the file is not taken as landed, with a test. No pushbacks. The live tier 2 was not run (it needs the owner's credentials). No follow-up issues filed.
