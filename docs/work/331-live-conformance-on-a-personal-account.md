# Work plan: Live conformance on a personal account: C10 AdminNotOwner can't make an admin, C17 adds an uninstalled app to a bypass list

**Issue:** [#331](https://github.com/mayusuk/agent-loop/issues/331) (bug)
**Branch:** `issue/331-live-conformance-on-a-personal-account`
**Base:** `origin/main @ ff9816f` (checked before branching)
**Status:** Done

## Summary

Live conformance on a personal-account repository: C10 AdminNotOwner is recorded as impossible there and passes (no t.Skip); C17 adds an installed, non-bypass app (the reviewer app) as the new bypass actor.

## Context

Root cause: on a User-owned repository GitHub refuses admin for anyone but the owner (422), and refuses a bypass actor that is not an installed app. The driver did both. Adapter trust logic is unchanged.

## Approach

`conformance.Env.OwnerIsUser` (set by the live harness from GET /repos owner.type); c10 AdminNotOwner logs and returns when it is set. `githubtest.Driver.BypassAppID` is the app `add_bypass`/`revert` use (default 777777 for the stub); the live harness sets it to the reviewer app ID.

## Steps

- [x] Env.OwnerIsUser and the C10 branch, with a fake test for both owner types.
- [x] Driver.BypassAppID, live harness wiring, stub test.

## Acceptance criteria

- User owner: AdminNotOwner reports not-possible and passes; Organization runs as written.
- C17 picks an installed, non-bypass app.
- The fake passes every case; no adapter trust change.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §9.8 trust causes: AdminNotOwner cannot occur on a personal-account repository, since only the owner can be admin; the live case records that and passes without t.Skip, and runs as written on an Organization. Why: gate repos stay personal. Owner: owner ruling 2026-12-13, gate repos stay on the personal account; C10 AdminNotOwner is impossible there and passes without t.Skip; C17 uses an installed, non-bypass gate app.
- **D2** [gap] INTEGRATION-SPEC §11 C17: the added bypass actor is an app installed on the repository and absent from that ruleset's list (the reviewer app, in none of the three rulesets). Why: GitHub refuses an uninstalled integration.

## Verification

Live tier not run (needs AGENT_LOOP_LIVE=1).

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned.
