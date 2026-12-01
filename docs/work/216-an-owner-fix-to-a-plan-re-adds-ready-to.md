# Work plan: An owner fix to a plan re-adds ready to a task the owner held back (follow-up from #209 R7)

**Issue:** [#216](https://github.com/mayusuk/agent-loop/issues/216) (bug)
**Branch:** `issue/216-an-owner-fix-to-a-plan-re-adds-ready-to`
**Base:** `origin/main @ 44f5a92` (checked before branching)
**Status:** Done

## Summary

A materialise rerun after an owner's fix no longer sets `ready` on a task item an earlier completed run already finished, so an owner's removal of `ready` from an unclaimed item survives. Items new in the fix, and items a lost run left unfinished, still get `ready`.

## Context

Root cause: `finished` (#159 D13) treats an open item with only its type marker as unfinished, which is also what an owner-held item looks like. A rerun after a fix starts only from `materialise_escalated`, where `Items` is empty (it is set only by a done run, FR-17 AC2), so the plan state needs its own record of the items materialise finished.

## Approach

`PlanState.Labelled` holds the task items materialise finished, across runs. `MaterialiseReport.Labelled` carries the ones a done run finished; a run that stops part-way on an error returns the error again, as before, with the finished items in its details. `planWF.run` merges them into `Labelled` and passes `Labelled` as `MaterialiseRequest.Done`; `createTask` treats an item in `Done` as finished. The workflow change is behind `GetVersion("plan-labelled")`. Continue-as-new carries `Labelled` with the plan state.

## Steps

- [x] Test: owner removes ready, fix reruns materialise, label stays off, new item gets ready.
- [x] Report finished items from the activity, merge them in the workflow, pass them as `Done`.
- [x] Workflow-level test (escalate, unlabel, fix, rerun) and a recorded history of it.

## Acceptance criteria

- An owner's removal of `ready` from an unclaimed item survives a rerun after a fix.
- A task new in the fix gets `ready`.

## Decisions

- **D1** [ambiguity] FR-17 AC3, AC5, AC7, AC8, #159 D13 (Owner ruling on review R1/R2 of #238): a fix reruns materialise only from `materialise_escalated`, where `Items` is empty, so the plan state keeps `Labelled`: the task items materialise finished (created, marked `ready`, with dependencies). It accumulates across runs. The activity reports the items it finished in its result when it is done. When it stops part-way on an error it returns that error again, not a failed report, as an ApplicationError of type `MaterialiseStopped` whose details are the finished items, so the run is a crash (#159 D9, D42): Temporal retries it as before, and when retries are used up the plan reruns with the same attempt and escalates with the same reason and counts as on main (`TestFR17AC7_PortErrorAfterFirstTaskIsACrash`). The workflow reads the finished items from the final ActivityError's ApplicationError details and merges them into `Labelled`, and the next run gets `Labelled` as `Done`; an item in `Done` is left as it is, so a `ready` the owner removed to hold it stays off, while an item not in `Done` that has only its type marker is still finished by the rerun. Residual case: a run lost with no error details (a worker lost or a time limit) reports nothing, so the next run treats only the items in `Labelled` as finished; an item that run labelled and the owner then unlabelled is labelled again. Reading: AC5 and the owner's hold take priority over a rerun's `ready`. Why: this is the only case where a fix reruns materialise. Consequence: an owner who unlabels an item adds `ready` by hand to release it. The workflow change is behind GetVersion `plan-labelled`; recorded histories replay, and `plan_unlabel_fix_rerun.json` is re-recorded with the new path.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as in Approach. Review round 1 of #238: R1 led to the `Labelled` design (owner ruling), R2 rewrote D1 and #237, R3 added `TestFR17AC8_FixAfterEscalationKeepsAnOwnersHold` (fails without the change), R4 was a cancelled macOS job, re-run. No pushbacks. Review round 2 of #238: R5 (owner ruling) kept #159 D9: a stopped run returns its error with the items in the details instead of a failed report; D1 rewritten, history re-recorded, test added for the crash semantics. No pushbacks.
