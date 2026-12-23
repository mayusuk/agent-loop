# Work plan: A tracker cursor that fell out of the events feed is retried forever with no owner notice

**Issue:** [#550](https://github.com/mayusuk/agent-loop/issues/550) (bug)
**Branch:** `issue/550-a-tracker-cursor-that-fell-out-of-the`
**Base:** `origin/main @ 4a6a54a` (checked before branching)
**Status:** Done

Also covers [#574](https://github.com/mayusuk/agent-loop/issues/574) and [#603](https://github.com/mayusuk/agent-loop/issues/603). [#554](https://github.com/mayusuk/agent-loop/issues/554) stays open (see Risks and open questions).

## Summary

When the tracker's change feed no longer reaches back to the stored cursor, a poll now takes a new cursor at the feed's end, re-reads every running item, and tells the owner that events were missed, instead of failing with the same cursor forever (#550). The release guide's manual `status --post` command gets the owner, token and repository it needs (#574). The guide says what going back to 0.5.0 needs, and two files give the conformance suite's range as C1 to C28 (#603).

## Context

- **#550 root cause:** `github.Tracker.Changes` returns `ErrConflict` when the cursor's event is out of the events feed, or the cursor doesn't parse. `Activities.Poll` returns that error with the old cursors, so every retry uses the same cursor. The Poll activity's retry policy has no attempt limit, so `ProjectWorkflow.pass` waits on it and the project stops: nothing is routed or picked, and admissions aren't answered.
- TECHNICAL-SPEC §10 (who owns which state): a lost cursor is replaced by a full reconcile. §6.2 step 3 says what a full reconcile does. PRODUCT-SPEC FR-12 AC1 and AC3, FR-13 AC7 (a label change counts only from an owner account).
- **#574:** `tools/release-gate/status.go` reads the owner from `--owner` or `AGENT_LOOP_GATE_OWNER`, the token from `AGENT_LOOP_GITHUB_OWNER_TOKEN`, and defaults the repository to `<owner>/agent-loop`. The bootstrap script sets them; the documented command doesn't.
- **#603:** checked against the `v0.5.0` tag: no `max_gate_reruns` key, unknown profile keys are refused, and `validatePermissions` reports any permission above its list as the error `app_permission_extra`.

## Approach

- `ports.ErrCursorLost`, which wraps `ErrConflict`: the feed can't continue from this cursor. The GitHub and fake trackers return it. Other conflicts (a 409 or 422 from the API) stay plain `ErrConflict` and aren't taken for a lost cursor.
- `Activities.Poll`, on `ErrCursorLost` from the tracker: read a new cursor with an empty one first, then read the running items, so a change made meanwhile is in the state read or in the next poll. Route the facts the current state proves: item closed, human assigned, blocking item closed. Notify the owner. It is all inside the activity, so workflow histories don't change, and a project already stuck on 0.5.0 recovers when the retried activity runs on the new build.
- Docs and specs: TECHNICAL-SPEC §6.2 and §10, INTEGRATION-SPEC §8.2 and §9.4, GETTING-STARTED §8 and §9, RELEASING, LIVE-SCENARIO, CLAUDE.md, CHANGELOG.

## Steps

- [x] #550: failing tests, then the fix, specs, guide and changelog
- [x] #574: the full manual `status --post` command
- [x] #603: going back to 0.5.0, and the conformance range

## Acceptance criteria

- A poll whose tracker cursor is lost succeeds, returns a usable cursor, reports what the running items' current state proves was missed, and notifies the owner.
- Other errors from the feed still fail the poll, with no reset and no notification.
- The documented `status --post` command runs as written once its placeholders are filled in.
- What the guide says about 0.5.0 matches the `v0.5.0` tag.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.2, §10: a lost tracker cursor is replaced in the poll that finds it, with a full read of the running items, not at the next supervisor interval and not after an escalation. Why: §10 already says a full reconcile replaces cursors; waiting would only add missed events.
- **D2** [gap] TECHNICAL-SPEC §6.2: the read reports what the items' current state proves: closed, assigned to a human, and a blocking item closed. It doesn't infer label changes, because the state doesn't say who made them and only an owner's count (FR-13 AC7). The notification says that every label change made on a running item in that time was missed (pause, resume, abort, release, escalate, unblock) and has to be made again. Missed comments are data only (FR-12 AC4).
- **D3** [gap] TECHNICAL-SPEC §12: the notification is project-level, with reason `tracker_events_missed` and key `project/<project>:tracker_events_missed:<lost cursor>`. A failed notification is logged and doesn't fail the poll, as for the other project notices.
- **D4** [gap] INTEGRATION-SPEC §8, §8.2: `ErrCursorLost` is a kind of `ErrConflict`. An adapter returns it from `WorkTracker.Changes` for a cursor whose position is gone or that it can't read.
- **D5** [open] INTEGRATION-SPEC §9.4: the code host's cursor is a time window that can't fall out of its feed. It fails only when it can't be parsed, for example after its format changes. That still fails the poll; no release has changed the format.
- **D6** [gap] INTEGRATION-SPEC §9.4: when the first page of the events feed doesn't reach the cursor, the adapter reads the feed's last page next and reports a cursor older than it as lost at once. Why: GitHub's feed goes up to 300 pages of 100, and reading them all took 224 s in the review's measurement, close to the poll's 5-minute limit. A cursor still in the feed costs one more request.
- **D7** [gap] INTEGRATION-SPEC §11 C12: the case also checks that the tracker's `Changes` from an unreadable cursor is `ErrCursorLost`. It is in C12, not a new case, because C12 is the case for the feed's cursor. It checks the unreadable cursor only: no driver can age a real event out of the feed.

## Verification

The repository's standard checks, and the cross-platform builds.

## Risks and open questions

- #554 asks to replace "Owner: no ruling yet" in the #524 work plan's D8 when the owner rules on #545 D8. No ruling exists: #545 was closed by the spec fold #606, which settled D8 by spec precedence and says no owner ruling was needed. #554 stays open and its text is unchanged.
- No real rollback to 0.5.0 was run.

## Outcome

Done as planned. `Reconcile`, `Candidates` and `Poll` now share the helpers that read a close, a human assignee and a closed dependency, with no change in what they report. #574 also gives the `run` command its three logins and an output directory outside the work tree, which it needs for the same reason. No follow-up issues filed. #554 stays open: there is no owner ruling to record.

**Review round 1 (PR #611).** All seven findings led to changes: the notice, guide and spec name every missed label action (R1), tests for the notification's key (R2) and for polls that fail after the cursor was replaced (R5), the lost cursor found in two reads (R3, D6), the C12 check (R4, D7), the env-file flags in RELEASING (R6), and `RoleOther` for an assignment read from state (R7).
