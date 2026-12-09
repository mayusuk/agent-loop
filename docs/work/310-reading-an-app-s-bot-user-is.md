# Work plan: Reading an app's bot user is unauthenticated and hits GitHub's 60-an-hour IP limit

**Issue:** [#310](https://github.com/mayusuk/agent-loop/issues/310) (bug)
**Branch:** `issue/310-reading-an-app-s-bot-user-is`
**Base:** `origin/main @ de81695` (checked before branching)
**Status:** Done

## Summary

`GitHubApps.Account` reads the app's bot user with a short-lived installation token of that app instead of anonymously, and caches the result per process.

## Context

Root cause: `GET /users/<slug>[bot]` was sent with no Authorization, so it shared GitHub's 60-an-hour per-IP limit. The user API rejects app JWTs but accepts installation tokens. `cmd/agent-loop/wire.go` already reads the bot user with the loop token, so only `Account` (project validate, dry run, release gate) needed the fix.

## Approach

In `internal/secrets/githubapp.go`: Account checks a per-process cache, reads `/app`, mints an installation token (stored installation ID, else first of `GET /app/installations`), reads the bot user with it, revokes the token, caches the result.

## Steps

- [x] Failing tests: token on bot read, cached, no-installation error, rate-limit reset time.
- [x] Fix Account.

## Acceptance criteria

- Bot-user lookup authenticated with an installation token; no installation gives an error saying so.
- Cached per process.
- Tests show the token and a 403 rate limit surfacing with its reset time.

## Decisions

- **D1** [gap] INTEGRATION-SPEC 9.1: With no installation, Account fails with an error saying the app has no installation yet (ErrNotFound), with no anonymous fallback. Why: the issue asks for it.
- **D2** [gap] INTEGRATION-SPEC 9.1: The bot-user read mints a metadata:read-only installation token (an extra token beyond the loop's read-only one named in INTEGRATION-SPEC 12.3) (stored installation ID, else the first listed), revoked right after the read. Why: the user API needs no particular permission and the lookup has no repository to scope to.

## Verification

Standard checks plus the Linux and no-cgo darwin builds.

## Risks and open questions

None.

## Outcome

Done as planned.