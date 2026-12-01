# Work plan: An owner fix to a plan re-adds ready to a task the owner held back (follow-up from #209 R7)

**Issue:** [#216](https://github.com/mayusuk/agent-loop/issues/216) (bug)
**Branch:** `issue/216-an-owner-fix-to-a-plan-re-adds-ready-to`
**Base:** `origin/main @ 44f5a92` (checked before branching)
**Status:** Done

## Summary

A materialise rerun after an owner's fix no longer sets `ready` on a task item an earlier completed run already finished, so an owner's removal of `ready` from an unclaimed item survives. Items new in the fix, and items a lost run left unfinished, still get `ready`.

## Context

Root cause: `finished` (#159 D13) treats an open item with only its type marker as unfinished, which is also what an owner-held item looks like. The plan state already records `Items`, set only by a completed run (FR-17 AC2).

## Approach

`MaterialiseRequest.Done` carries the plan state's `Items` from `planWF.run`; `createTask` treats an item in `Done` as finished. The new field is activity input only, so no command changes and no `GetVersion`; all recorded histories replay.

## Steps

- [x] Test: owner removes ready, fix reruns materialise, label stays off, new item gets ready.
- [x] Pass `Items` to the activity and skip finished items.

## Acceptance criteria

- An owner's removal of `ready` from an unclaimed item survives a rerun after a fix.
- A task new in the fix gets `ready`.

## Decisions

- **D1** [ambiguity] FR-17 AC3, AC8, #159 D13: an item listed in the plan's `Items` (set by a completed run) counts as finished even with only its type marker, so a rerun never sets `ready` on it again. Reading: AC5 (materialise changes no task content) and the owner's hold take priority over a rerun's `ready`; chosen over recording the behaviour as intended. Why: the issue offered both; telling the cases apart keeps the owner's control. Consequence: an owner who unlabels an item must add `ready` by hand to release it, which is the normal flow. An item removed and later re-added by a fix is not in `Items` of that run only if the earlier run didn't list it.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Done as in Approach. No deviations. No follow-ups.