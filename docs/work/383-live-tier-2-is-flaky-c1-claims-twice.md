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

Mostly test-side, with one adapter change: `conformance/tracker.go` (C1 counts per item), `githubtest/driver.go` (bounded retry of ruleset timeouts in callRepo; MergeChange also retries "Base branch was modified"; timeout is not ErrPermission). The adapter change: `Host.Merge` answers HeadMoved itself when the pinned commit is not the head, before calling GitHub (C7 live run 3: GitHub answered 405 "Base branch was modified" to an old pin). No other product behaviour change.

## Steps

- [x] Fix C1 count, driver retries, with tests (`TestC1_Issue383_*`, `TestC7C8_Issue383_*`, `TestC13_Issue383_*`).
- [x] Live tier 2 three runs.

## Acceptance criteria

- Tier 2 passes reliably, three live runs in a row.
- C1, C7, C8, C13 prove what they proved before.

## Decisions

- **D2** [ambiguity] INTEGRATION-SPEC §9.7 Merge / C7: "409 Head branch was modified is HeadMoved" is read as: a pin that is not the change's current head is HeadMoved, and the adapter checks that itself before the PUT. Why: under strict protection GitHub answers 405 "Base branch was modified" first, which would map to NotMergeable and hide the moved head.
- **D1** [gap] INTEGRATION-SPEC §9.7 Merge: the adapter maps every 409 from the merge endpoint to HeadMoved (`mergeOutcome`, work plan #16 D15), not only 409 "Head branch was modified" as §9.7 words it ("anything else is Failed"). So a 409 "rule did not run because of a timeout" becomes HeadMoved, and the core checks again from the top and calls Merge again; nothing escalates. A Failed outcome would not be retried: the core escalates it at once as cause 5 (TECHNICAL-SPEC §8.1). Not changed here: only the conformance driver retries the timeout. Open question for the spec: should §9.7 say that every 409 is HeadMoved, or should the adapter tell a ruleset timeout from a moved head?

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

C1 counts per item; the driver retries ruleset timeouts and 405 "Base branch was modified" and no longer reads a timeout as ErrPermission; `Host.Merge` answers HeadMoved for a pin that is not the head before calling GitHub. Review round 1 added a driver test that a non-403 ruleset refusal is still ErrPermission, and a host test that no merge request is sent for an old pin. D1 was reworded to what the code does. Live tier 2 passed three runs in a row before the PR. Spec follow-up: #384.

