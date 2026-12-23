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

- **#637:** the core keeps the bypass (`ItemState.HoldBypass`, or `Held.Bypass` for an environment fix, as #518 D14 does) and gives it to the next agent stage's run (`Run.Bypass`, `RunStage.Bypass`). The item sends it with that run's admission request, after the trust check, so the project keeps no copy. A run that ends before its handler gives it back, and an escalation drops it (D1, D2). The item workflow takes `GetVersion("provider-bypass-at-stage")` at such a resume. A run that took one on older code signals the bypass to the project as before, so its history replays, and any other item in flight gets the fix.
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

- **D1** [ambiguity] TECHNICAL-SPEC §6.3: an owner's resume of a provider-limit wait gives the item a bypass of the hold, which §6.3 keeps "in the project's state" and says is "used up by the item's next admission". That now means: the item keeps it, its next agent stage asks for admission with it, and it is used up when that stage's handler starts. A gate check, a merge check, a base update or a pause before the stage doesn't use it up. Neither does a run that ends before its handler: one whose head moved (§8.3), one the daily limit refused, one that failed because its environment's image didn't build or its runner couldn't start the handler, or one that needed no handler (it adopted an open change, or its review was already posted). One exception: a bypass that is given, or given back, while a coder's result is held for the environment check (§8.5) is for the environment fix only (#518 D14). If the check passes, no fix is needed and the bypass is dropped, so the hold can refuse the review after it. A gate fix whose head moved had no held result yet, so its bypass outlasts the check that follows. Why: FR-16 AC5 lets the item's stage start despite the hold, and in none of these did an agent stage start. The exception is a decision of #518, which this work keeps.
- **D2** [gap] TECHNICAL-SPEC §6.3: an escalation drops the bypass, whatever its cause and however it ends (a resume, or a closed change that is reopened). That includes a trust check that refuses the resumed run, and a wait for a late code host that takes the whole time limit. Why: the bypass was for the wait that the owner ended, and the resume of an escalation is of something else.
- **D3** [gap] TECHNICAL-SPEC §6.3: an item workflow run that already took such a resume on older code keeps the old behaviour until it continues as new: it signals the bypass to the project, which gives it to the item's next admission. Why: its recorded history must replay.
- **D4** [gap] PRODUCT-SPEC FR-10 AC1, TECHNICAL-SPEC §6.5: a run whose wait for a late code host (#632 D6) reaches the time limit still escalates as `time_limit`. The comment adds that no handler ran, the pushed commit, the head the code host showed and what to do; the status record and the notification stay as they are. Why: FR-10 AC1 asks for the cause and the next step, and a new reason code would change the record's contract.
- **D5** [gap] TECHNICAL-SPEC §6.5: that wait ends a tenth of the time left before the time limit, at most 10 seconds. Why: a worker's activity reaches its own deadline a little before the run's, and Temporal then ends it with no report, so the comment couldn't say why.
- **D6** [gap] TECHNICAL-SPEC §8.3: the warning is logged once in a run, at the first late check, also when the code host catches up later. Why: a wait can last hours, and checks up to 30 seconds apart would fill the log.
- **D7** [gap] TECHNICAL-SPEC §6.3: a run that crashed uses the bypass up, so its rerun waits for a live hold. The same holds for any error that ends the run without a result. Why: the core can't tell whether the handler had started, and the bypass is for one start.
- **D8** [gap] TECHNICAL-SPEC §6.3: the bypass has no end time. If the hold ends while the item waits for its gates and another one starts, the stage starts despite that one too. Why: FR-16 AC5 gives the bypass to the item's stage and sets no time, and the item doesn't know the project's holds.

## Verification

Beyond the standard checks: `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. Without the version gate, the replay of `item_resumed_review_pre_change.json` fails with a nondeterminism error.

## Risks and open questions

- #518 D14 gives no bypass when the environment check passes after the resume, so the review after it can still be refused by the hold. That is a recorded decision, so this work leaves it.

## Outcome

As planned. The history from before #637 was recorded by running the new recorder on the old code. The fix of a late wait that reported nothing on a real worker (D5) came up while writing the test for #638.

Review round 1: R2, R3 and R4 were three routes of one mistake, two copies of the bypass with no single lifetime. The project's copy is gone for new item runs, D1 and D2 state the rule, and D7 and D8 settle what it left open. R5 added the merge check before the stage, and a late code host for a branch with no change. R1 needed no change. `item_resumed_review.json` was recorded again, since the item no longer signals the bypass.

Review round 2: R7 was right. A result now says when no handler started (`StageResult.NotStarted`), set in one place for every result, and the core then gives the bypass back. Going through the other returns of `RunStage` found three more: a runner that can't start the handler, an adopted change and a review that was already posted. R8 named the exception in D1. R6 needed no change.
