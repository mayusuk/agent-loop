# Work plan: GitHub adapter: a merge with an old pin returns not_mergeable when GitHub answers 405 'Base branch was modified' first (live C7)

**Issue:** [#434](https://github.com/mayusuk/agent-loop/issues/434) (bug)
**Branch:** `issue/434-github-adapter-a-merge-with-an-old-pin`
**Base:** `origin/main @ df2cc43` (checked before branching)
**Status:** Done

## Summary

A pinned merge that GitHub refuses with 405 now checks the change's branch tip before mapping the refusal: if the tip is no longer the pin, the outcome is `head_moved` (C7), not `not_mergeable`. A refusal while the tip still matches the pin keeps today's handling.

## Context

- INTEGRATION-SPEC §8.4 / §9.7 `Merge`: 409 "Head branch was modified" is `HeadMoved`, 405 is `NotMergeable`. C7 (§11): a merge with an old pin returns `HeadMoved`.
- #385 (7fae2f3) added a pre-check in `Host.Merge`: if the pull request's `head.sha` is not the pin, answer `HeadMoved` without calling GitHub. The conformance driver (not the adapter) retries 405 "Base branch was modified" for C13.
- Root cause: for a moment after a push GitHub's pull request still shows the old `head.sha` (work plan #339 D2, `SetPullLag` in the stub). In the v0.2.0 gate run the pre-check read the stale head, saw it equal to the old pin, and sent the PUT; GitHub answered 405 "Base branch was modified" (not 409), which `mergeOutcome` maps to `not_mergeable`. The branch itself (`GET /branches/{ref}`) was already at the new head.
- Reproduced with the HTTP stub: `SetPullLag(true)`, push, inject 405 "Base branch was modified" on the merge PUT, merge with the old pin → `not_mergeable`.

## Approach

`internal/adapters/github/host.go` `Host.Merge`: when the merge PUT ends in a 405 (after the existing bare-405 retry), read the head branch's tip (`GET /branches/{head.ref}`, same repository only; a fork head re-reads the pull request). If the tip is not the pin, return `HeadMoved`; otherwise keep `mergeOutcome` (405 → `NotMergeable`). A 409 is already `HeadMoved`. A failed tip read other than 404 is returned as the error, so the activity retries. Conformance C7 also asserts that an old pin is `HeadMoved` while the new head's gates have not passed yet (head moved wins over not mergeable), which the fake adapter and the stub already order that way.

## Steps

- [x] Failing tests in `internal/adapters/github`: old pin under pull lag + 405 "Base branch was modified" is `head_moved`; pin at the head under 405 stays `not_mergeable` (no extra behaviour).
- [x] Fix `Host.Merge`: read the branch tip after a 405 refusal.
- [x] Conformance C7: old pin before the new head's gates pass is `head_moved` (fake and stub).

## Acceptance criteria

- A pinned merge refused with 405 "Base branch was modified" while the head has moved returns `head_moved` (HTTP stub test, `TestC7_...`).
- A pinned merge refused with 405 while the head still matches the pin keeps the #385 behaviour (`not_mergeable`).
- The fake adapter and the conformance case cover the ordering, as far as the suite can express it.

## Decisions

- **D1** [ambiguity] INTEGRATION-SPEC §9.7 Merge / C7: "405 is NotMergeable" is read as "405 while the head is still the pin". After a 405 the adapter reads the head branch's tip, and a tip that is not the pin is `HeadMoved`. Why: GitHub can answer 405 "Base branch was modified" before it checks `sha`, and the pull request's `head.sha` lags a push, so neither answer alone shows a moved head (C7 says an old pin is `HeadMoved`).
- **D2** [gap] INTEGRATION-SPEC §9.7 Merge: the tip read after a 405 uses `GET /branches/{head.ref}` for a same-repository head and re-reads the pull request for a fork head; a 404 branch (deleted head) keeps `NotMergeable`, any other read failure is returned as an error (retried by the activity), not mapped to an outcome. Why: the spec does not say how the adapter learns the current head.
- **D3** [gap] INTEGRATION-SPEC §11 C7: the conformance suite has no hook to make a code host refuse in a chosen order or lag its reads, so the GitHub-specific ordering (405 before 409, stale `head.sha`) is tested against the HTTP stub only. C7 gains the generic part: an old pin is `HeadMoved` even while the change is not mergeable at its new head. Why: the suite's Driver is code-host-neutral.

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`. No live run (not allowed for this task).

## Risks and open questions

One extra GET on a 405 refusal only; no change on the success path.

## Outcome

`Host.Merge` reads the head branch's tip (a fork head: the pull request again) after a 405 refusal and answers `HeadMoved` when it is not the pin; a pin still at the head keeps `NotMergeable`, a deleted branch keeps `NotMergeable`, and a failed read is an error. Tests against the HTTP stub: `TestC7_Issue434_*` (lagging pull + 405, pin at the head + 405 with a single PUT, branch read 502, branch 404, fork head). Conformance C7 now also merges the old pin before the new head's gates pass and wants `head_moved`; the fake and the stub pass it. No live run was made (not allowed for this task), so the live C7 fix is proven against the stub only. No follow-up issues.
