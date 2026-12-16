# Work plan: Live tier 2 is flaky: C1 claims twice, C13 gets 405 'Base branch was modified', C7/C8 hit GitHub ruleset timeouts

**Issue:** [#383](https://github.com/mayusuk/agent-loop/issues/383) (bug)
**Branch:** `issue/383-live-tier-2-is-flaky-c1-claims-twice`
**Base:** `origin/main @ 649b6c2` (checked before branching)
**Status:** Done

## Summary

Tier 2 flakes came mostly from the conformance test side; one was an adapter gap (C7). C1 now counts events of the claimed item only. The live driver retries GitHub ruleset timeouts (C7, C8) and 405 "Base branch was modified" (C13), and no longer reads a ruleset timeout as a permission refusal.

## Context

- C1: the tracker feed is repository-wide (`/issues/events`); `count` did not filter by item, so a late in_progress event of another item was counted. The adapter returns early when the claim record exists, and writes no label twice.
- C7/C8: `Driver.callRepo` mapped any >=400 body containing "Repository rule violations" to ErrPermission, so GitHub's 409 "The rule did not run because of a timeout" on PUT /contents failed the coder push as a refusal. That also could have made C13 pass falsely on a timeout.
- C13: under strict protection GitHub answers 405 "Base branch was modified" before checking permission (INTEGRATION-SPEC §9.7 maps 405 to NotMergeable). The driver retried only "Pull Request is not mergeable".

## Approach

Test-side only: `conformance/tracker.go` (C1 counts per item), `githubtest/driver.go` (bounded retry of ruleset timeouts in callRepo; MergeChange also retries "Base branch was modified"; timeout is not ErrPermission). Adapter: `Host.Merge` answers HeadMoved itself when the pinned commit is not the head, before calling GitHub (C7 live run 3: GitHub answered 405 "Base branch was modified" to an old pin). No other product behaviour change.

## Steps

- [x] Fix C1 count, driver retries, with tests (`TestC1_Issue383_*`, `TestC7C8_Issue383_*`, `TestC13_Issue383_*`).
- [x] Live tier 2 three runs.

## Acceptance criteria

- Tier 2 passes reliably, three live runs in a row.
- C1, C7, C8, C13 prove what they proved before.

## Decisions

- **D2** [ambiguity] INTEGRATION-SPEC §9.7 Merge / C7: "409 Head branch was modified is HeadMoved" is read as: a pin that is not the change's current head is HeadMoved, and the adapter checks that itself before the PUT. Why: under strict protection GitHub answers 405 "Base branch was modified" first, which would map to NotMergeable and hide the moved head.
- **D1** [gap] INTEGRATION-SPEC §9.7 Merge: a 409 "rule did not run because of a timeout" from the merge endpoint is not mapped (it falls under "anything else is Failed"). Not changed here: only the conformance driver retries it. Why: the spec doesn't say whether the adapter retries; the worker's own retry covers a Failed merge.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._

