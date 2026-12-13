# Work plan: Live C14: GitHub does not count the reviewer app's approval toward required approving reviews (needs owner ruling)

**Issue:** [#343](https://github.com/mayusuk/agent-loop/issues/343) (bug)
**Branch:** `issue/343-live-c14-github-does-not-count-the`
**Base:** `origin/main @ 7a35a31` (checked before branching)
**Status:** Done

## Summary

The reviewer app gets `contents: write` so GitHub counts its approval toward required approving reviews (owner ruling, option 2, on #343). Only the use that posts reviews carries it; the review handler's token stays `contents: read`. Manifests, §9.1, `validate`, C14 notes and docs follow.

## Context

Probed 2026-12-13: an app with `contents: read` and `pull_requests: write` has its approval ignored, so live C14 can't pass. Owner ruled option 2 on #343. FR-13 AC2 and D45's rejection of `contents: write` change; trust (I10) is unchanged: the reviewer is in no bypass list.

## Approach

`wantPermissions` (hostvalidate.go, also drives `init` and the gate manifests), `secrets/uses.go` reviewer-worker, `tools/release-gate/manifests/reviewer.json` regenerated, INTEGRATION-SPEC §9.1 row (tests read it), conformance `ReviewerCannotResolve` removed (the reviewer app can now resolve; the loop still does, C18), `validate` approvals warning reworded, docs.

## Steps

- [x] Permissions, manifest, uses, validate text, spec rows
- [x] Tests: validate reports a reviewer app with contents: read; uses test splits read/worker
- [x] Docs: upgrade steps for existing installs

## Acceptance criteria

- Reviewer app manifests and §9.1 give contents: write to the approving use only.
- `validate` errors on a reviewer app without it.
- Reviewer in no bypass list (existing trust tests).

## Decisions

- **D1** [conflict] PRODUCT-SPEC FR-13 AC2, D45; INTEGRATION-SPEC §9.1, IQ4(a): the reviewer must stay read-only, yet its approval can't count without write access. Owner: ruled option 2 on #343 (comment 2026-12-13): the reviewer app gets `contents: write`; FR-13 AC2 changes and D45's rejection of it no longer stands.
- **D2** [gap] INTEGRATION-SPEC §9.1: only `reviewer-worker` (posts the review) gets `contents: write`; `reviewer-read` (review handler, GH_TOKEN) stays `contents: read`. Why: least privilege per token; the narrowing of the posting token is unverified (D3).
- **D3** [open] INTEGRATION-SPEC IQ4(a): whether an approval made with a token narrowed to `contents: read` still counts when the installation has `contents: write` is not probed and stays open. Live C14 does not settle it: it approves with the `reviewer-worker` token, which has `contents: write`. Probe it once by hand (narrowed token, approve, check the merge); if it counts, narrow reviewer-worker to read.
- **D4** [gap] INTEGRATION-SPEC §9.7, `validate`: a reviewer app without `contents: write` is already `app_permission_missing` (error) via §9.1. The `approvals_required` warning stays, reworded as a reminder that the approval depends on that permission.
- **D5** [gap] INTEGRATION-SPEC §11 C18: with `contents: write` the reviewer app can resolve a thread, so C18 no longer asserts the reviewer's own resolve is refused (`Env.ReviewerCannotResolve` removed). The loop still resolves (D45 stands otherwise).
- **D6** [gap] PRODUCT-SPEC D46: added to record the ruling in the specs; FR-13 AC2 reworded (never pushes by design, no write token to a handler, no bypass, untrusted).
- **D7** [gap] Offline: the githubtest stub counts an approval only from an app whose installation has `contents: write` (as GitHub does), so C14 offline fails if the reviewer permission is dropped back to read (`TestFR4AC7_ReviewerApprovalNeedsContentsWrite`).

## Verification

`$WF verify --plan`, plus GOOS=linux and CGO_ENABLED=0 GOOS=darwin builds. No live probe run (the gate's reviewer app is contents: read).

## Risks and open questions

D3: the narrowed-token behaviour stays open; live C14 does not verify it. Existing installs must raise the permission and accept the update (documented).

## Outcome

Done as planned. Review round 1: R1 (C18 row and §4.1 row reworded), R2 (stub counts approvals only with contents: write, D7, new test), R3 (D3, IQ4a, LIVE-SCENARIO say the narrowed-token question stays open). No pushbacks. Spec edits made (FR-13 AC2, D46, §9.1, §9.7, IQ4a) so the spec-reading tests pass; the spec follow-up issue carries the rest. No follow-ups filed.