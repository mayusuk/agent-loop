# Work plan: An owner resume of a provider-limited review is refused again by the hold

**Issue:** [#637](https://github.com/mayusuk/agent-loop/issues/637) (bug), with [#638](https://github.com/mayusuk/agent-loop/issues/638) (bug)
**Branch:** `issue/637-an-owner-resume-of-a-provider-limited`
**Base:** `origin/main @ 4eefec0` (checked before branching)
**Status:** Done

## Summary

Two small bugs found in the reviews of #634 and #636. An owner's resume of a provider-limited review now lets the review start despite the project's hold: the gate check before it no longer uses up the bypass. A run that waits for a late code host now logs a warning and writes it to the run's log, and its time-limit escalation says that no handler ran and why.

## Context

- Specs: PRODUCT-SPEC FR-10 AC1 and AC2, FR-16 AC5; TECHNICAL-SPEC §6.3 (provider-limit hold), §6.5, §8.2, §8.3.
- **#637, root cause:** the core told the project of the bypass at the resume, and the project drops it at the item's next admission of any kind (`projectWF.admit`). A review goes through `checking` first, whose gate check asks for admission and is no agent stage. The environment check had the same fault (#518 D14). A gate fix and an address run after a base update are reached through `checking` too, so they had it as well. Implement and address runs that start right at the resume did not.
- **#638, root cause:** `run.refusedTree` waits for a late code host with no log, and ends in a bare `TimedOut` report. On a real worker that report never arrives either: the activity's own deadline is a little before the run's, so Temporal ends the activity first.

## Approach

- **#637:** as #518 D14 does for the environment fix, the core keeps the bypass (`ItemState.HoldBypass`) and emits `BypassProviderHold` right before the next `RunStage`. The project doesn't change. When a stage starts at the resume itself, the commands are the same as before. When it doesn't, the item workflow takes `GetVersion("provider-bypass-at-stage")` at that resume. A run that took such a resume on older code gives the bypass at the resume again, so its history replays, and any other item in flight gets the fix.
- **#638:** the first late check logs a warning and adds a line to the run's log. The wait ends shortly before the time limit, so its report arrives. The report carries the two commits and the log's path, and the core passes the commits to the escalation's text.

## Steps

- [x] #637: failing workflow test, then the core and the version gate
- [x] #637: record the item's history on the old and the new code, and replay both
- [x] #638: failing tests, then the warning, the run's log and the escalation's text
- [x] Changelog and guide

## Acceptance criteria

- After an owner's resume of a provider-limited review, the review starts right after the gate check (FR-16 AC5, FR-10 AC2).
- The bypass still counts once, for one item.
- Histories recorded before the change replay.
- A run that waits for a late code host logs one warning that names the change, the tree's commit and the head the code host showed. If the wait reaches the time limit, the escalation says why and what to do (FR-10 AC1).

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.3: the bypass that a resume of a provider-limit wait gives is "used up by the item's next admission". That now means the next agent stage: a gate check, a base update or a merge check before it doesn't use it up, and a pause before it keeps it. Why: FR-16 AC5 lets the item's stage start despite the hold, and none of those is an agent stage. #518 D14 reads it the same way for the environment check.
- **D2** [gap] TECHNICAL-SPEC §6.3: when the item escalates before that agent stage starts, the resume of that escalation drops the bypass. Why: that resume is of something else, and the bypass was for the wait that the owner ended.
- **D3** [gap] TECHNICAL-SPEC §6.3: an item workflow run that already took such a resume on older code keeps the old behaviour until it continues as new. Why: its recorded history must replay.
- **D4** [gap] PRODUCT-SPEC FR-10 AC1, TECHNICAL-SPEC §6.5: a run whose wait for a late code host (#632 D6) reaches the time limit still escalates as `time_limit`. The comment adds that no handler ran, the pushed commit, the head the code host showed and what to do; the status record and the notification stay as they are. Why: FR-10 AC1 asks for the cause and the next step, and a new reason code would change the record's contract.
- **D5** [gap] TECHNICAL-SPEC §6.5: that wait ends a tenth of the time left before the time limit, at most 10 seconds. Why: a worker's activity reaches its own deadline a little before the run's, and Temporal then ends it with no report, so the comment couldn't say why.
- **D6** [gap] TECHNICAL-SPEC §8.3: the warning is logged once in a run, at the first late check, also when the code host catches up later. Why: a wait can last hours, and checks up to 30 seconds apart would fill the log.

## Verification

Beyond the standard checks: `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. Without the version gate, the replay of `item_resumed_review_pre_change.json` fails with a nondeterminism error.

## Risks and open questions

- #518 D14 gives no bypass when the environment check passes after the resume, so the review after it can still be refused by the hold. That is a recorded decision, so this work leaves it.

## Outcome

As planned. The history from before #637 was recorded by running the new recorder on the old code. The fix of a late wait that reported nothing on a real worker (D5) came up while writing the test for #638.
