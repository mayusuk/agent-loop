# Work plan: A gate fix that a limit stops is counted twice

**Issue:** [#688](https://github.com/mayusuk/agent-loop/issues/688) (bug)
**Branch:** `issue/688-a-gate-fix-that-a-limit-stops-is`
**Base:** `origin/main @ 952c42b` (checked before branching)
**Status:** Done

## Summary

A gate fix that a limit stops is counted once, whichever limit it is and whichever of its runs it stops, so `max_gate_fixes` allows the fixes it says. A count that an owner's resume has already started again isn't taken back a second time, for gate fixes and environment fixes. Items whose history already holds a limit that was counted the older way go on as they were recorded.

**Merge only after `v0.7.0` is tagged:** `main` is frozen for that release, which goes out without this fix.

## Context

- Issue #688 and its two comments; TECHNICAL-SPEC §8.4 "The record", §8.5 "Counting", §6.3; PRODUCT-SPEC FR-6 AC11, FR-3 AC6, FR-10 AC3. Work plan #668 D11 and "The gate-fix count" name what was left to this issue.
- **Root cause, the double count.** `stopGateFix` (`internal/core/gates.go`) keeps or uncounts a gate fix only for the cases #668 added: a hold on a second request, and a run that already goes on after one. The provider's own limit, a hold on a first request and the daily limit on a retry fall through, so `GateFixes` stays and the next failed read counts a second fix, with a second record. `keepFix` (`internal/core/verify.go`) has it right for environment fixes.
- **Root cause, the pause.** A resume sets the count to 0 while a fix's first run still waits for its admission, and the run keeps its number. When a limit then refuses the run, `stopGateFix` and `keepFix` take the count back again, to -1. The next fix gets number 0, which posts no record, and `max` more follow it.
- **Every path needs the version guard.** The issue's last comment says that the path through `FixNotPosted` needs none if it ships with #687 in 0.7.0. It doesn't: 0.7.0 is released from a `main` without this fix, so a 0.7.0 history can hold that path too.

## Approach

- **`internal/core`**: `stopGateFix` follows the rule of `keepFix`. A run that still has to post its record, and was refused, gives its count back. Any other run that a limit stops keeps the fix, with its attempt and crash counts, for the next failed read on the same head. Both functions take a count back only while it is above 0. `Policy.OldFixCount` decides as before.
- **`internal/workflows/item.go`**: `decide` asks the core for both decisions, the new one and the one with `OldFixCount`. Only when they differ does it read `workflow.GetVersion("fix-count-at-limit")`, and an old version takes the old decision. So the guard covers every path by construction, and a running item that never met the bug counts right from the upgrade on.
- **Histories**: one for each path, recorded by the code of `origin/main` at 952c42b with a recorder that this branch adds, and one recorded by the new code.
- **Specs**: §8.4 "The record" and §8.5 "Counting".

## Steps

- [x] 1. Core tests that fail because of the bug: each row of the issue, the pause for both kinds of fix, and the pause in the every-order model.
- [x] 2. Record the histories of the code from before the change.
- [x] 3. The fix in the core, the version guard in the item workflow, the replay tests, and the specs.
- [x] 4. Workflow tests of the issue's scenarios, and the history of the new code.

## Acceptance criteria

- FR-6 AC11: a gate fix that its provider's limit stops, on the first try or a retry, is the same fix after the wait: one count, one record.
- FR-6 AC11: a gate fix whose first request a provider hold refuses isn't counted and starts again as number 1.
- FR-6 AC11: a gate fix whose retry a provider hold or the daily limit refuses goes on with attempt 2.
- FR-6 AC11, FR-3 AC6: after a pause that ends while a fix's first run waits, a refusal by the daily limit or a hold leaves the count at 0, for gate fixes and environment fixes, and the item gets `max` fixes with a record for each.
- FR-12 AC5: histories recorded before the change replay, one for each path.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §8.4 "The record", §8.5 "Counting": the older way to count is behind `workflow.GetVersion("fix-count-at-limit")`, for every path, the one through `FixNotPosted` included. It is read only at a decision that the two ways make differently. Why: 0.7.0 is released without this fix, so its histories can hold every path. Temporal keeps a version that was first read during a replay for the rest of the workflow run, so a read at the start, or at every limit, would leave running items with the bug that never met it (as in #650 D1).
- **D2** [gap] TECHNICAL-SPEC §8.4 "The record", §8.5 "Counting": a fix that is refused before its record, after an owner's resume has started the count again, leaves the count at 0. The fix starts again as number 1 with its own record. Why: the resume has already taken its count back, and a number below 1 has no record, against rule 4.
- **D3** [ambiguity] TECHNICAL-SPEC §8.4 "The record": a gate fix whose run a limit stops after its record is posted goes on after the wait also when a pause ended while that run was in progress. Why: an environment fix already does so, and so does a gate fix that a hold refuses on its second request (#668 D11). The other reading, a new fix, would post a second record for the same fix.
- **D4** [gap] TECHNICAL-SPEC §8.4 "Older items": a run that continues an item with a count of fixes below 0 raises it to 0 at its start, behind the version of D1, which it reads there only for such a count. Why: the older count ends at a continue-as-new, but the carried -1 would still give the new run one more fix, with no record. A run that older code began at -1 has made decisions from there, so it keeps the older count to its end (review of PR #722, R1).

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- The recorder on a Temporal dev server of its own (`AGENT_LOOP_LIVE=1 AGENT_LOOP_RECORD=1`), once in a worktree of `origin/main` and once here.
- The histories from before the change must fail to replay with the guard taken out.

## Risks and open questions

None for the owner. This merges only after `v0.7.0` is tagged, because 0.7.0 is released without it.

## Outcome

Done as planned. A limit that stops a gate or environment fix never makes it a second fix, and never takes back a count that a resume has already started again.

| Case of the issue | Core test (`TestFR6AC11_FR3AC6_AFixThatALimitStopsIsCountedOnce`, for both kinds of fix) | Workflow test |
|---|---|---|
| The provider's limit, on the first try, a retry or a crash rerun | `its provider's limit, on …` | `TestFR6AC11_TheOnlyGateFixOutlastsALimit` |
| A hold on the first request | `a hold on its first request` | the same |
| A hold on the first request of a retry | `a hold on the first request of its retry` | the same |
| The daily limit on a retry | `the daily limit, on its retry` | the same |
| A pause, then the daily limit | `a pause, then the daily limit`, and `…AResumeBeforeARefusalGivesNoExtraFix` | the recorded scenes |
| A pause, then a hold before the record, with the missing record | the same two | `TestFR6AC11_FR3AC6_APauseBeforeARefusalGivesNoExtraFix` |
| Environment fixes | every row above runs for them too | the same |

- `TestFR6AC11_TheGateFixCountInEveryOrder` has the pause of a waiting run and every limit in its model, up to 6 steps instead of 7, because there are more steps to choose from now.
- **The guard.** Nine histories, recorded by the code of 952c42b, replay. With the guard taken out, all nine fail to replay. The ninth is a run that began with a count of -1, for D4. `OldFixCount` was also compared with the core of 952c42b in 6,000 random runs of up to 90 events, environments and pauses included: each state and action was the same. That comparison needed a copy of the old core and isn't committed.
- The new code ran every scene on a Temporal dev server too.
- **Follow-up:** #719, a fix that is admitted after a resume isn't counted. It is older than this issue, and no limit is part of it.
- **No changelog entry and no change to the guide:** the changelog of 0.7.0 (release PR #707) rightly lists #688 as a known issue, and there is no section for the next release yet. That one should list it as fixed. The guide doesn't say how fixes are counted, so it needs no change.
- **Review round 1 of PR #722:** R1 was right and led to D4, with `TestFR6AC11_FR3AC6_ACountBelowZeroEndsAtContinueAsNew` and the ninth history. Nothing was pushed back.
