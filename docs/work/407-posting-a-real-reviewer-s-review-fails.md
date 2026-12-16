# Work plan: Posting a real reviewer's review fails with 422 and the item escalates as worker_lost

**Issue:** [#407](https://github.com/mayusuk/agent-loop/issues/407) (bug)
**Branch:** `issue/407-posting-a-real-reviewer-s-review-fails`
**Base:** `origin/main @ e0be7eb` (checked before branching)
**Status:** Done

## Summary

The GitHub adapter put file-level findings (a path in the diff with no line, or a line outside the diff) into the create-review call's `comments` with `subject_type: "file"`, which that endpoint doesn't accept, so GitHub answered 422 and the review was never posted. Such a review is now made pending, its file-level threads are added with GraphQL `addPullRequestReviewThread` (`subjectType: FILE`), and it is then submitted, so it is still one review. A permanent error while posting a handler's result is now a `failed` run instead of a crash that ends as `worker_lost`, and a 422's `errors` detail is in the error text.

## Context

- Gate run `20261216-131236-5beca9f`, item e2e-project #36 / PR #37. The kept reviewer results (`~/Library/Caches/agent-loop/workspaces/results/item_agent-loop-e2e-project_36_1_review_1_{2..5}/result.json`) each have a finding at `main.go:20`. PR #37's diff has `main.go` hunks at new lines 8–16, 21–29 and 40–44, so line 20 is outside the diff and `place` returns `placeFile`. Every review run with that finding failed with `POST .../pulls/37/reviews: 422`; items 12 and 28 (also a finding at `main.go:20`) failed the same way, and every review with only in-diff lines or no findings was posted.
- `internal/adapters/github/reviews.go` `PostReview` sends file-level findings as `{"path", "subject_type": "file", "body"}` inside `POST /pulls/{n}/reviews` `comments`. GitHub documents `subject_type` only for `POST /pulls/{n}/comments`; a create-review comment needs `line` (or `position`). The `githubtest` stub accepted `subject_type` there, so no test caught it, and the conformance suite (C1) posts only an inline finding.
- INTEGRATION-SPEC §5.2 / I8 / I16: a path in the diff with no line, or a line outside the diff, is a resolvable file-level thread whose text starts with `path:line`; §5.2 and §6.3: the worker posts **one** review, and `ReviewRecords` ties a finding's thread to the review it was posted with.
- `client.classify` keeps only GitHub's `message` ("Unprocessable Entity"), not its `errors` list, so the log never said why.
- `stageRun` (`internal/workflows/item.go`) treats every `RunStage` error as a crash (`StageCrashed`, TECHNICAL-SPEC §6.5), so three 422s became `worker_lost` ("the worker was lost during the stage three times"). §6.5 defines a crash as a lost heartbeat or a run that couldn't be made; a code host refusing the result for good is neither.

## Approach

1. **githubtest stub**: model GitHub faithfully. A create-review comment needs a `line` in the diff (`subject_type` is ignored there). Add pending reviews (no `event`): visible only to their author, one per user per pull request, their threads hidden until submitted; `POST /pulls/{n}/reviews/{id}/events` submits one, `DELETE /pulls/{n}/reviews/{id}` deletes one; GraphQL `addPullRequestReviewThread` adds a `LINE` or `FILE` thread to the caller's pending review. 422 responses carry an `errors` list as GitHub's do.
2. **Adapter `PostReview`**: a review with no file-level finding is posted in one call as now. One with file-level findings first deletes any pending review of the reviewer on the change (left by an interrupted run), creates the review pending (body, commit, inline comments), adds each file-level thread with `addPullRequestReviewThread`, and submits it with the event. A rerun after the submit finds the review by its key as now.
3. **Client**: `StatusError` keeps GitHub's `errors` detail and prints it.
4. **Workflows**: in `runStage`, an error from posting a valid result that is a permanent port error (`ErrConflict`, `ErrPermission`, `ErrNotFound`) makes the run `failed` with reason `the worker could not post the result: <error>` (and the run's cost), not a crash. Transient, rate-limit and cancellation errors stay crashes.
5. **Conformance C1**: the repeated `PostReview` also carries a finding on a line outside the diff and one with a path and no line; each gets a thread tied to the review.

Files: `internal/adapters/github/{client.go,reviews.go}`, `internal/adapters/github/githubtest/{pulls.go,graphql.go,server.go,driver.go}`, `internal/workflows/stage.go`, `conformance/codehost.go`, tests beside them.

## Steps

- [x] Tests that fail because of the bug: the stub rejects `subject_type` in a create-review comment; `TestPostReviewPlacement` and conformance C1 with an out-of-diff finding fail with 422.
- [x] Stub pending reviews, submit, delete and `addPullRequestReviewThread`; adapter posts file-level findings through a pending review; crash-between-steps test.
- [x] `StatusError` carries GitHub's `errors` detail.
- [x] A permanent error posting a result is a `failed` run, not `worker_lost` (workflow test).

## Acceptance criteria

- A test with the githubtest driver reproduces an out-of-diff inline finding: the review posts, with the finding as a file-level thread whose text starts with its location, in the one review.
- A non-transient 422 while posting maps to a `failed` run (not `worker_lost`); no live services.
- The 422 body's detail is in the error.
- Decisions recorded.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §5.2, I8, I16: GitHub's create-review endpoint takes no file-level comments, so a review with a file-level finding is created pending, gets each file-level thread through GraphQL `addPullRequestReviewThread` (`subjectType: FILE`) and is then submitted with its event; it stays one review. A pending review of the reviewer left on the change by an interrupted run is deleted before a new one is made (GitHub allows one pending review per user per pull request). A review with no file-level finding is still one REST call. Why: keeps "one review" and the thread-to-review tie that `ReviewRecords` relies on; the issue's suggestion of moving the finding to the review text would lose its resolvable thread (I8).
- **D2** [gap] TECHNICAL-SPEC §6.5, FR-16 AC1: an error posting a valid handler result that the code host classes as permanent (`ErrConflict`, `ErrPermission`, `ErrNotFound`) makes the run `failed`, with reason `the worker could not post the result: <error>`, so it uses an attempt and escalates as `retries_exhausted`; it is not a crash and never becomes `worker_lost`. Transient and rate-limit errors, and cancellation, stay crashes (rerun with the same attempt). Why: §6.5 defines a crash as a lost heartbeat or a run that couldn't be made; a refused write is neither, and a new session may produce a result that posts.
- **D3** [gap] INTEGRATION-SPEC §8 (error classes): a GitHub error's `errors` detail (each entry's `message`, or `resource.field code`) is appended to the error text after GitHub's `message`. Why: the 422 in the gate run said only "Unprocessable Entity".
- **D4** [gap] INTEGRATION-SPEC §8 (error classes): a GraphQL error of type `UNPROCESSABLE` (GitHub refusing a mutation's input, such as `addPullRequestReviewThread` on a path it cannot resolve) is `ErrConflict`, as a REST 422 is; other unknown types stay `ErrTransient`. Why: a rerun sends the same input and is refused the same way, so per D2 the run is failed, not a crash that ends as `worker_lost` (review R1 on #409).

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. No live run (not allowed for this task); the live check is the next gate run, whose real reviewer may again post a finding outside the diff.

## Risks and open questions

- The pending-review path (`addPullRequestReviewThread` with `subjectType: FILE`, then `POST .../events`) is verified only against the stub; GitHub documents both. It is used only for reviews that have a file-level finding, which always failed before, so in-diff reviews keep the path that works live.

## Outcome

- Root cause confirmed from the kept run dirs and PR #37's diff: every failing review carried a finding at `main.go:20`, outside the diff, which the adapter sent as a `subject_type: file` comment inside the create-review call. The stub now refuses that as GitHub does, which reproduced the gate's exact error (`POST .../pulls/N/reviews: 422 Unprocessable Entity`) in `TestPostReviewPlacement` and conformance C1.
- Reviews with a file-level finding go through a pending review, `addPullRequestReviewThread` (`FILE`) and a submit; reviews without one keep the single call. `TestI16_FileLevelFindingInterruptedPost` covers a post interrupted before the submit.
- `StatusError` prints GitHub's `errors` list; a permanent error posting a result is a `failed` run (`TestFR16AC1_RefusedPostIsAFailedRunNotACrash`).
- Conformance C1 now posts a finding on a line outside the diff and one with a path and no line, within C1's existing definition (no new case ID). The driver's `ReviewComments` now needs a line in the diff (it is only called with one).
- No deviations from the approach. No follow-up issues; the live check is the next tier-4 gate run.
- Review round 1 (#409): R1 fixed (GraphQL `UNPROCESSABLE` is `ErrConflict`, D4; `TestI16_RefusedFileThreadIsAConflict`), R2 fixed (`TestFR16AC1_RefusedPostAfterCancelIsACrash`), R3 fixed (`TestI8_InDiffReviewIsOneCreateCall`; the stub records each GraphQL call's operation). No pushbacks.
