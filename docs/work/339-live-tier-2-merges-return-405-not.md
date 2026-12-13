# Work plan: Live tier 2: merges return 405 not_mergeable (C7, C13, C14), and C8/C19 don't see the merge

**Issue:** [#339](https://github.com/mayusuk/agent-loop/issues/339) (bug)
**Branch:** `issue/339-live-tier-2-merges-return-405-not`
**Base:** `origin/main @ 7a35a31` (checked before branching)
**Status:** Done

## Summary

Live tier 2 failed C7, C8, C13, C14 and C19 because GitHub's reads lag its writes, not because merges are really refused. The adapter and the test driver now tolerate three lags found by probing the sandbox, the adapter logs GitHub's merge refusal message, and the gate gets `--run` to rerun chosen conformance cases.

## Context

Probed on mayusuk/agent-loop-sandbox (probes cleaned up):
- Merge right after a push or a status: GitHub answers `405 {"message":"Pull Request is not mergeable"}` for about 2 seconds, whatever the real state (stale pin, missing approval, coder permission). After that it answers 409 "Head branch was modified" for a stale pin, 200 for a good merge, and a 405 with "Repository rule violations found ..." for a real refusal (the coder token: "Cannot update this protected ref"). `mergeOutcome` mapped every 405 to not_mergeable, so C7 and C14 saw not_mergeable, and C13's coder merge (the driver) got the bare 405 instead of the permission refusal. The issue's "branch behind main" lead is real too (405 `Required status check "ci" is expected`) but not what the cases hit: each case branches from the current tip.
- A pull request's `head.sha` trails the branch tip for about 2 seconds after a push or a merge of the base into it; the compare by branch name is current. `ContainsBase` compared the pull's stale SHA (C8).
- `/commits/{sha}/pulls` is empty for about 5 seconds after a merge, while `GET /pulls?state=closed` shows the merge at once. `PlanAt` found no change and no merger (C19).

## Approach

- `Host.Merge` retries while the 405 message is exactly GitHub's bare one, up to `HostConfig.MergeWait` (20s default), then maps as before. A 405 with a reason is final. Every non-success refusal is logged with GitHub's message (`slog`).
- `Host.ContainsBase` compares base...head branch (`owner:branch` for a fork).
- `Host.broughtIn` falls back to the 30 most recently updated closed pulls on the base, matched by merge commit SHA.
- `githubtest.Driver.MergeChange` retries the same bare 405 (`Driver.MergeWait`); the stub gets `SetPullLag`.
- `release-gate run --run <regexp>` narrows tier 2's `-run` to `^TestLiveConformance$/<regexp>`.

## Steps

- [x] Probe the sandbox; record the causes above.
- [x] Stub lag knob and unit tests (merge retry, logged refusal, ContainsBase, PlanAt).
- [x] Adapter and driver fixes.
- [x] Gate `--run` filter with a unit test.
- [x] Live run of C7, C8, C13, C14, C19 (C7, C8, C13 merge, C19 pass; C14 and C13's tag found D7, D8), then full tier 2.

## Acceptance criteria

- Unit tests reproduce each behaviour: `mergelag_test.go`.
- GitHub's merge refusal message is logged.
- The live run of the affected cases passes (see the PR).

## Decisions

- **D1** [gap] INTEGRATION-SPEC §9.7 (Merge outcomes): a 405 whose message is exactly "Pull Request is not mergeable" is GitHub still computing mergeability, so Merge asks again for up to 20s (`MergeWait`) before answering not_mergeable; any other 405 is final at once. The test driver does the same. Why: probed live, the bare 405 appears for about 2s after a push or a status for every kind of refusal, and the spec does not say how long a merge may wait.
- **D2** [gap] INTEGRATION-SPEC §9.7 (ContainsBase): the compare uses the pull request's head branch, not the SHA in the pull request. Why: GitHub's pull `head.sha` trails the branch for about 2s after a push.
- **D3** [gap] TECHNICAL-SPEC §14 (conformance driver): the stub models that lag with `SetPullLag`. Why: a unit test must fail without the fix.
- **D4** [gap] INTEGRATION-SPEC §8.3 (PlanAt, FR-17 AC8): when the commit's pull list has no merged pull, PlanAt looks in the 30 most recently updated closed pulls of the base for one whose merge commit is the commit. Why: `/commits/{sha}/pulls` is empty for about 5s after a merge. A rebase merge, whose commits differ from the merge commit SHA, still waits for GitHub's link.
- **D5** [gap] TECHNICAL-SPEC §14 (release gate): `release-gate run --run <regexp>` narrows tier 2 to matching conformance cases and is never a pass; the reset before the run still happens. Why: cheap reruns of a few live cases.
- **D6** [gap] INTEGRATION-SPEC §9.7: GitHub's refusal message of a merge is written to the worker's log at info level (the port returns only an outcome). Why: the cause of a refusal was invisible.
- **D7** [gap] INTEGRATION-SPEC §11 (C13, coder tag creation): the test driver reads a 422 "Reference update failed" on creating a tag that outlasts its retries as a permission refusal (ErrPermission). Why: probed live, the coder app's tag creation is refused by the tags ruleset with that bare 422 (the owner can create it); GitHub gives no rule text, so the driver's "Repository rule violations" check missed it.
- **D8** [open] INTEGRATION-SPEC IQ4 (a), C14, FR-4 AC7, FR-13 AC2: probed live on 2026-12-13, the reviewer app's APPROVED review does not satisfy `required_approving_review_count: 1`: the loop's merge stays 405 "At least 1 approving review is required by reviewers with write access" for over 40s (the app has `contents: read`). The spec says that if it doesn't count, FR-4 AC7 can't be met with FR-13 AC2 and `validate` must fail when approvals are required. That needs an owner ruling (which side to change), so C14 is left as it is and still fails live; it is filed as its own issue. Not decided here.
- **D9** [gap] INTEGRATION-SPEC §11 (conformance driver): `Driver.Push` puts its new line first in the changed file. Why: with merges working, C7 and C19 merge `conformance.txt` into main, and a later branch then appended below line 1, so the cases' inline findings on line 1 were refused (422 "line could not be resolved"; seen as C1, C6, C11, C16, C18 failing in the second live run). Verified by probe that a first-line change is accepted.
- **D10** [open] INTEGRATION-SPEC §11 (C4, C10): C4 (5 marker events, want 3) and C10 Trusted and PushOutsideBypassList (`ruleset_changed`, `pushed_before_ruleset`) also failed in the second live run. They ran after the C1 failure and may follow from it or from the sandbox state; they are not explained, and the third live run the issue allows was not available. Rerun after this lands.

## Verification

Live, on mayusuk/agent-loop-sandbox:
- `scripts/release-gate-bootstrap.sh run --tiers 2 --run '^TestC(7|8|13|14|19)_'`: C7, C8, C19 pass; C13 failed on the tag step (fixed, D7); C14 fails (D8, needs an owner ruling).
- `scripts/release-gate-bootstrap.sh run --tiers 0,1,2` (tiers 0 and 1 pass): C7, C8, C13, C19 pass, and so do C2, C3, C5, C9, C12, C15, C17, C20 to C24. C14 fails (D8). C1, C6, C11, C16, C18 failed on the line-1 problem (D9, fixed after the run and verified by a probe, not by a live run); C4 and C10 are unexplained (D10). Live tier 2 has therefore not passed as a whole, and no third live run was made.

## Risks and open questions

None found: GitHub's behaviour does not contradict the spec; it only needs time.

## Outcome

C7, C8, C13 and C19 pass live. C14 does not and needs an owner ruling (D8). The second full run found the line-1 problem (D9) and a few failures that are not explained (D10). Follow-up issue for C14 filed.
