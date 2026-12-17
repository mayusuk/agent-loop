# Work plan: Release gate tier 4: one GitHub 500 in the credential-leak check's reads fails a delivered real-delivery run

**Issue:** [#444](https://github.com/mayusuk/agent-loop/issues/444) (bug)
**Branch:** `issue/444-release-gate-tier-4-one-github-500-in`
**Base:** `origin/main @ 1f706aa` (checked before branching)
**Status:** Done

## Summary

The live tests' GitHub driver (`githubtest.Driver`) now retries a read (a REST `GET`) that GitHub answers with a 5xx or a secondary rate limit, a few times with growing backoff, so one transient error no longer fails a delivered tier 4 run. A persistent error still fails, naming the request, the status and the tries; any other 4xx is not retried.

## Context

Root cause: the tier 4 credential-leak check (`postedTextsOf` in `cmd/agent-loop/real_delivery_live_test.go`) reads every issue's comments, PRs, reviews and review comments through `githubtest.Driver.Call`. `callRepoOnce` turns any status >= 300 into an error at once, and `callRepo` retries only GitHub's ruleset timeout. So one GitHub 500 among the many reads fails the whole run (gate run `20261216-182802-ccdaaf0`).

The product's GitHub adapter classifies 5xx as `ports.ErrTransient` and 429, or 403 with `Retry-After` / an exhausted limit, as `ports.ErrRateLimited` (`internal/adapters/github/client.go` `classify`, `retryAt`); the worker's activities retry transient errors a few times with a delay (`internal/workflows/activities.go` `retry`) and Temporal retries with backoff (TECHNICAL-SPEC §6.5). The driver reuses that classification for reads. TECHNICAL-SPEC §14 (tier 4) and §15 do not cover the harness's own GitHub reads.

## Approach

In `internal/adapters/github/githubtest/driver.go`:

- `callRepoOnce` returns a `*callError` that keeps the status and the `Retry-After` wait; its text is unchanged, so existing string checks (`createRef`, the ruleset timeout) still work, and it unwraps to `ports.ErrPermission` as before.
- A new `callRepoRead` wraps `callRepoOnce` for `GET`: it retries a 5xx, a 429, or a 403 that is a secondary rate limit (a `Retry-After` header or "secondary rate limit" in the body), up to `ReadTries` tries (4 when zero) with backoff `ReadRetryStep` × 2^(try-1) (1s when zero), or the `Retry-After` wait if longer, capped at 60s. After the last try the error is the last one with `(after N tries)` added.
- `callRepo` calls it inside the existing ruleset-timeout loop. Writes are unchanged.

## Steps

- [x] Tests (fail before the fix): a read that gets 500 then 200 passes; 5xx on every try fails naming the request, status and tries; 404 and a non-limit 403 are tried once; 429 and a secondary-limit 403 are retried; a `POST` 500 is not retried.
- [x] Retry transient reads in `githubtest.Driver`.

## Acceptance criteria

- A leak-check read that gets 500 then 200 passes (test with an HTTP stub).
- A read that gets 5xx on every try fails, naming the request and the status.
- A 4xx other than rate limiting is not retried.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 (tier 4): the live harness's GitHub driver retries reads (REST `GET`) only, on a 5xx, a 429, a 403 that is a secondary rate limit (`Retry-After` set or "secondary rate limit" in the body), or no answer at all (a connection error; added in review R2): 4 tries, backoff 1s, 2s, 4s, or the `Retry-After` wait if longer, capped at 60s. A 403 for an exhausted primary limit (`X-RateLimit-Remaining: 0` without `Retry-After`) is not retried, because its reset can be an hour away. Why: the issue asks for "a few times with backoff" without numbers; writes, GraphQL queries included (they are POSTs to `/graphql`, sent through the same path as mutations), are not retried because the driver's writes have no idempotency key, and the leak check that failed reads only over REST.
- **D2** [gap] TECHNICAL-SPEC §14: a read that fails every try reports the last error with "(after N tries)" added, e.g. `githubtest: GET /issues/104/comments?per_page=100 as mayusuk: 500 ... (after 4 tries)`. Why: the issue asks for the request and the status; the try count shows the retry ran.

## Verification

`go test -race -count=1 ./internal/adapters/github/githubtest/`. The live gate is not run here (a gate run is in progress); the change only touches the driver's error path.

## Risks and open questions

A persistent outage now takes up to about 7s longer per read to fail. Stub tests that inject failures go through the adapter, not the driver, so their run time is unchanged.

## Outcome

`githubtest.Driver` retries reads (REST `GET`) on a 5xx or a secondary rate limit, as planned; `callRepoOnce` now returns a `callError` with the same text. Tests in `internal/adapters/github/githubtest/readretry_test.go` cover the three acceptance criteria, the rate-limit cases and that writes are not retried. No deviations; no follow-up issues.

Review round 1: R1 (tests) led to an injectable wait and `TestIssue444_ReadRetryWaits`, which checks the doubling backoff, a longer `Retry-After` and the 60s cap. R2 (design) led to retrying reads that get no answer (`TestIssue444_ReadConnectionErrorRetried`); GraphQL queries stay unretried, as D1 says.
