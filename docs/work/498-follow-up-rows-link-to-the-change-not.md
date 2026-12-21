# Work plan: Follow-up rows link to the change, not the finding (raw thread node ID shown)

**Issue:** [#498](https://github.com/mayusuk/agent-loop/issues/498) (bug)
**Branch:** `issue/498-follow-up-rows-link-to-the-change-not`
**Base:** `origin/main @ dba91a4` (checked before branching)
**Plan:** [docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md](../plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md) (release 0.5.0, tracking #526)
**Status:** Done

## Summary

A follow-up's rows (FR-8 AC1) link every finding to the top of the change and then print the review thread's node ID as plain text (`PRRT_…`), which can't be clicked. Each row now links straight to the finding's comment on the code host. A finding with no thread links to the change. No node ID is written into the body.

## Context

- PRODUCT-SPEC FR-8 AC1 and D14: the follow-up lists each finding's ID, score, status and **link** only. INTEGRATION-SPEC §6.6: `| F5 | 3 | partially_addressed | <link> |`.
- **Root cause.** `core.FollowUpRow.Comment` holds the finding's thread ref (`ports.ThreadRef`, a GraphQL node ID on GitHub), set from `ReviewRecord.Threads` in `internal/workflows/review.go` and `supervisor.go`. `Activities.FileFollowUp` (`internal/workflows/adapter.go`) has no URL for that thread, so it writes `"<change URL> (thread <id>)"`. The `CodeHost` port gives no way to get a link to a finding: `ReviewRecord` carries only `Threads map[FindingID]ThreadRef`.
- The GitHub adapter already reads each finding thread's first comment `url` (`findingThread.url` in `internal/adapters/github/pulldetail.go`, used for the status table), so it can return it without another API call. The `githubtest` stub returns that `url` as `https://github.com/<o>/<r>/pull/<n>#discussion_r<id>`.
- The fake adapter's change URL is `fake://pulls/<ref>`; it has no thread URL yet.
- Port changes need a conformance case (INTEGRATION-SPEC §11, issue acceptance), and the fake must pass the same suite.

## Approach

1. **Port.** `ports.ReviewRecord` gains `Links map[FindingID]string`: the code host's URL of each finding's thread (its first comment), for every finding in `Threads`. Additive; no method is added.
2. **GitHub adapter.** `ReviewRecords` fills `Links[fid] = ft.url` next to `Threads[fid]`.
3. **Fake adapter.** `ReviewRecords` fills `Links[fid] = "fake://pulls/<change>#thread-<T>"` for each finding with a thread.
4. **FileFollowUp** (an activity, so it may read the host) calls `Host.ReviewRecords(change)` and links each row by its finding ID to `Links[id]`. A finding with no link (no thread, or a host that gave none) links to the change URL. The thread ref is never written. Core state and `FollowUpRow` are unchanged, so no workflow history changes shape.
5. **Conformance.** New case C26: after `PostReview` with a finding on a changed line, `ReviewRecords` gives that finding a non-empty link that is neither the change's URL nor its thread ref, and a finding with no path has no link.

## Steps

- [x] 1. Failing test: `TestFR8AC1_FollowUpRowsLinkToTheFinding` (adapter test: a threaded finding links to its comment, a finding with no thread links to the change, no thread ref in the body) fails on the current code.
- [x] 2. Port field `ReviewRecord.Links`; GitHub and fake adapters fill it; conformance case C26 with its row in the suite's table.
- [x] 3. `FileFollowUp` links rows from `ReviewRecords`; step 1's test passes; the scenario 11.1 step 2 test checks the row has no thread ref.
- [x] 4. Outcome, Decisions, `wf.py verify --plan`.

## Acceptance criteria

- Every follow-up row for a finding with a thread links to that finding's comment on the code host.
- A finding with no thread links to the change (or the review).
- No raw node IDs appear in the body.
- Test `TestFR8AC1_...` checks the link for both cases. Add a conformance case if the port contract changes.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §8.3 (`ReviewRecord`): the port carries a finding's link as `ReviewRecord.Links map[FindingID]string`, the URL of the finding's thread (its first comment), for each finding in `Threads`. Why: the spec gives `FileFollowUp` no way to link a finding; GitHub already returns the URL with the threads, so no new method or API call is needed.
- **D2** [ambiguity] INTEGRATION-SPEC §6.6, issue #498: a finding with no thread (posted in the review body) links to the change URL, not to the review. Why: the issue allows either; the review that first posted a body-only finding can't be told apart reliably from later reviews that only list it in their status table, so the change is the dependable link.
- **D3** [gap] FR-8 AC1: `FileFollowUp` reads the links from `ReviewRecords` when it files the follow-up, rather than storing them in the item's state. A finding the host gives no link for links to the change. Why: keeps core state and workflow history unchanged; the activity already reads the host.
- **D4** [gap] INTEGRATION-SPEC §11: new conformance case C26: `ReviewRecords` gives a threaded finding a link that is not the change URL or the thread ref, and a finding with no path no link. Why: the issue asks for a conformance case when the port changes.
- **D5** [gap] Fake adapter: a finding thread's link is `fake://pulls/<change>#thread-<thread ref>`. Why: the fake needs a distinct, stable URL to test against; it mirrors `fake://pulls/<change>`.
- **D6** [open] INTEGRATION-SPEC §11, TECHNICAL-SPEC §14: §11 needs a C26 row (D4), and the §14 live tier 2 row still says `TestLiveConformance` runs "C1 to C24" although the suite now has C1 to C26. C26 runs in the live tier against real GitHub, where the link is the comment's `url` from GraphQL.

## Verification

Standard checks. The GitHub adapter is covered through the conformance suite on the `githubtest` stub (C26); the live tier against real GitHub is not run for this bug.

## Risks and open questions

- Follow-ups already filed keep their old rows; nothing rewrites them.

## Outcome

- `ports.ReviewRecord` has `Links map[FindingID]string`; the GitHub adapter fills it with each finding thread's first comment `url` (already read with the threads), the fake with `fake://pulls/<change>#thread-<T>`.
- `Activities.FileFollowUp` reads `ReviewRecords` for the change and links each row by finding ID; a finding with no link links to the change. The `(thread <id>)` text is gone.
- Tests: `TestFR8AC1_FollowUpRowsLinkToTheFinding` (failed before the fix with `fake://pulls/5 (thread T7)`), conformance C26 on the fake and the `githubtest` stub, a GitHub link assertion in `TestPostReviewPlacement`, and scenario 11.1 step 2 now checks the row links to the thread.
- Deviations: none from the approach. `core.FollowUpRow.Comment` is kept (only its doc comment changed) so the activity's input keeps its shape.
- Follow-ups: none filed; the spec rows (D4, D6) go in the spec follow-up issue.
- Review round 1: R1 (a threaded finding with no host link falls back to the change URL) and R2 (a failing `ReviewRecords` files nothing, and the retry files one follow-up) both led to new tests in `internal/workflows/adapter_test.go`; no code change was needed and nothing was pushed back.
