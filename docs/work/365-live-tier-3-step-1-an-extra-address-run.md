# Work plan: Live tier 3 step 1: an extra address run after the manual-reply review stops A merging; kept logs are cut to 4000 bytes

**Issue:** [#365](https://github.com/mayusuk/agent-loop/issues/365) (bug)
**Branch:** `issue/365-live-tier-3-step-1-an-extra-address-run`
**Base:** `origin/main @ 76af323` (checked before branching)
**Status:** Done

## Summary

Kept gate logs stop being cut to 4000 bytes (new `releasegate.Redact`, scrub without the cap). Then find why live tier 3 step 1 starts an extra address run.

## Context

`Scrub` caps every string at 4000 bytes; `keepLogs` (#362) used it. Part 2 root cause (a scenario race, not a product bug): `step1` made the three owner comments one API call at a time, about 2s apart (19:49:00, :02, :04 on the live PR). The merge check ran right after the first (decision log: `merge_checked` at 19:49:00, cause 4), so the address run's `answer_manual` held only that comment (one thread reply on the PR; the review record rules only `MC-...2390`). Comments 2 and 3 arrived later. The owner then cleared the third; the second still blocked, and cause 4 started a second address run, which the script has no entry for ("unscripted"). The fake adapter creates all three in one instant, so its test passes. #364 touched only the push window (hostfeed.go, trust.go), not threads or resolves.

## Approach

`Redact` does the secret removal; `Scrub` = `Redact` + tail cap; `keepLogs` calls `Redact`. `githubtest.Driver.ReviewComments` creates N threads in one review; `step1` uses it. A core test pins the spec behaviour.

## Steps

- [x] Test and fix: kept logs not truncated.
- [x] Step 1 root cause: scenario race; fix with one-review comments, core test.

## Acceptance criteria

- A kept log longer than 4000 bytes is kept in full, scrubbed.
- A test reproduces the step 1 ordering and passes.
- A live run gets past step 1.

## Decisions

- **D1** [gap] INTEGRATION-SPEC gate logs: kept logs have no size cap. Why: the issue allows a generous cap but the logs are local files; scrubbing is the only requirement.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Live result is in the PR description.
