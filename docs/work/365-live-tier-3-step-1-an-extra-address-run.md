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

- **D1** [gap] TECHNICAL-SPEC §14 gate logs: a kept log is scrubbed and not cut to the 4000-byte detail cap; a log over 8 MB keeps its last 8 MB (read by seeking, not whole). Why: the issue allows a generous cap; a failure shows at the end of a log, and a runaway log must not fill the disk.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as planned. Live evidence: gate run `20261214-120041-def478e` on this branch's head (`def478e`, 20m step timeout; report `~/.config/agent-loop/runs/20261214-120041-def478e/release-gate-report.md`). Tier 0 passed (42s, all 11 rows). Tier 3 failed (16m34s) but passed steps 1 to 4:

| Test | Result | Duration |
|---|---|---|
| TestScenario11_1_Live/Step1_ManualCommentsHoldTheMerge | pass | 1m27.67s |
| TestScenario11_1_Live/Step2_BaseUpdateAndFollowUp | pass | 3m35.79s |
| TestScenario11_1_Live/Step3_RoundLimitEscalationAndResume | pass | 5m48.44s |
| TestScenario11_1_Live/Step4_WorkerKilledDuringReview | pass | 2m57.96s |
| TestScenario11_1_Live/Step5_OwnerPushBeforeMerge | fail | 2m27.23s |

Step 5 failed with `B5's reviews [round/1 round/2]`, which is #366, not this issue. Steps 6 to 8 did not run because step 5 failed first.

Review round 1: R1 (live evidence added here and to the PR body), R2 (the test now checks exactly one review and the body order), R3 (threads are found by the review just made, with a new stub route `GET /pulls/{n}/reviews/{id}/comments`), R4 (D1 cites TECHNICAL-SPEC §14; kept logs are capped at 8 MB keeping the tail, read by seeking). No pushbacks.

Review round 2: R5 (kept logs were cut before redaction) now reads the cap plus a 64 KB margin, redacts, drops the partial first line (and the tail of a PEM key whose BEGIN was cut) and trims to the cap at a line boundary; R6 (`ReviewComments` checks each returned body against the posted one) fixed. No pushbacks.
