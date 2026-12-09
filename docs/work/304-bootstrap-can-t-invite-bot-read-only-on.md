# Work plan: Bootstrap can't invite BOT read-only on a personal account's repositories

**Issue:** [#304](https://github.com/mayusuk/agent-loop/issues/304) (bug)
**Branch:** `issue/304-bootstrap-can-t-invite-bot-read-only-on`
**Base:** `origin/main @ b22f4b7` (checked before branching)
**Status:** Draft


## Summary

`scripts/release-gate-bootstrap.sh people` failed on a personal account with `Cannot assign <bot> permission of read (Validation Failed)`: it invited BOT with `permission=pull`, which GitHub accepts only on organization-owned repositories. It now asks for read access only when the owner is an organization, and otherwise invites BOT without a permission (write).

## Context

- Found by the owner running the bootstrap (#297) on a personal account.
- GitHub: a personal account's repositories have no collaborator roles; the `permission` field of `PUT /repos/{owner}/{repo}/collaborators/{user}` is only valid for organizations.
- The gate's `checkAccounts` only needs BOT to have access (docs/LIVE-SCENARIO.md §0).

## Approach

The invites move into `invite_people`, which reads the owner's type (`gh api users/<owner> --jq .type`) and adds `-f permission=pull` for BOT only on an organization. docs/LIVE-SCENARIO.md says so.

## Steps

- [x] `invite_people` with the owner-type check.
- [x] Test with a fake gh for a user and an organization.
- [x] Docs.

## Acceptance criteria

- BOT is invited read-only on an organization and without a permission on a personal account.
- A fake-gh test covers both owner types.
- docs/LIVE-SCENARIO.md describes both.

## Decisions

- **D1** [gap] docs/LIVE-SCENARIO.md "The HUMAN and BOT accounts": on a personal account BOT is a write collaborator, since GitHub has no read-only collaborators there. Why: the gate only checks BOT has access, and both repositories are throwaway; the alternative (an organization) would add setup for every owner.

## Verification

- TestI304_BotInviteFitsTheOwnerType.

## Risks and open questions

None.

## Outcome

Done as planned.
