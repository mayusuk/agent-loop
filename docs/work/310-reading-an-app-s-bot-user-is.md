# Work plan: Reading an app's bot user is unauthenticated and hits GitHub's 60-an-hour IP limit

**Issue:** [#310](https://github.com/mayusuk/agent-loop/issues/310) (bug)
**Branch:** `issue/310-reading-an-app-s-bot-user-is`
**Base:** `origin/main @ de81695` (checked before branching)
**Status:** Done

## Summary

`project validate` and the dry run read each app's bot user with the loop identity's read-only installation token instead of anonymously. No other token is minted.

## Context

Root cause: `GET /users/<slug>[bot]` was sent with no Authorization, so it shared GitHub's 60-an-hour per-IP limit. The user API rejects app JWTs but accepts any token. `cmd/agent-loop/wire.go` already reads the bot user with the loop token. `GitHubApps.Account` is removed: `openGitHub` reads each app's ID and slug with `App` (the app's JWT, which works for an uninstalled app, so `agent-loop init` can still offer to install it), then reads the three bot users with the loop's read-only lease.

## Approach

In `cmd/agent-loop/project.go`: read the three apps with `App`, issue the loop's read-only lease, then read each `<slug>[bot]` with it. `cmd/agent-loop/init.go` uses `App` instead of `Account`. The stub (`githubtest`) refuses anonymous user reads and records the caller.

## Steps

- [x] Failing tests: bot reads carry the loop token and no other token is minted, no loop installation, uninstalled coder app, rate limit reset time, init re-run with an uninstalled app.
- [x] Fix openGitHub and init.

## Acceptance criteria

- Bot-user lookup authenticated with an installation token; no installation gives an error saying so.
- Cached per process.
- Tests show the token and a 403 rate limit surfacing with its reset time.

## Decisions

- **D1** [gap] INTEGRATION-SPEC 9.1, 12.3: If no loop token can be obtained (the loop app has no installation on the repository), validate and the dry run report `identity_unreadable` naming the loop app to install, and make no bot-user read: there is no anonymous fallback. Why: the issue asks for it.
- **D2** [gap] INTEGRATION-SPEC 9.1, 12.3: `GET /users/<slug>[bot]` accepts any token, so validate and the dry run read all three bot users with the loop identity's read-only installation token, the one 12.3 and 9.1 already allow. No token is minted for the coder or reviewer app, so an uninstalled coder or reviewer app is reported by the permission check, not as an unreadable identity. Why: it stays within the specs without an owner ruling.

## Verification

Standard checks plus the Linux and no-cgo darwin builds.

## Risks and open questions

None.

## Outcome

Done as planned.

Review round 1 (R1-R8): the first design (a metadata:read token minted per app) was replaced by reading the bot users with the loop token (D2). That removed the extra tokens, so R3 (revocation), R4, R7 and R8 no longer apply to the code. R1 and R6 are fixed by reading apps with `App`; R5 has a validate test with the reset time.
