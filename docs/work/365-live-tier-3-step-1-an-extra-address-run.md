# Work plan: Live tier 3 step 1: an extra address run after the manual-reply review stops A merging; kept logs are cut to 4000 bytes

**Issue:** [#365](https://github.com/mayusuk/agent-loop/issues/365) (bug)
**Branch:** `issue/365-live-tier-3-step-1-an-extra-address-run`
**Base:** `origin/main @ 76af323` (checked before branching)
**Status:** Draft

## Summary

Kept gate logs stop being cut to 4000 bytes (new `releasegate.Redact`, scrub without the cap). Then find why live tier 3 step 1 starts an extra address run.

## Context

`Scrub` caps every string at 4000 bytes; `keepLogs` (#362) used it. Part 2 root cause: to be found with untruncated logs from a live run.

## Approach

`Redact` does the secret removal; `Scrub` = `Redact` + tail cap; `keepLogs` calls `Redact`.

## Steps

- [ ] Test and fix: kept logs not truncated.
- [ ] Find the step 1 root cause (live logs) and fix or report.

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

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._
