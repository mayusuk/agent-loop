# Work plan: agent-loop restart accepts a terminated run that was never stuck

**Issue:** [#717](https://github.com/mayusuk/agent-loop/issues/717) (bug)
**Branch:** `issue/717-agent-loop-restart-accepts-a-terminated`
**Base:** `origin/main @ 0ea58cf` (checked before branching)
**Status:** Done

## Summary

`agent-loop restart` and `agent-loop item abort` take up a run that was terminated already only when that run was stuck. Before, they took up any terminated run, such as one that `project remove` ended, and said that they had ended a stuck run. TECHNICAL-SPEC §10 and the code no longer say that the hosts' build IDs are for the build wait, and two methods that only tests called are gone.

## Context

- Findings R9 and R10 of [round 3 on #715](https://github.com/mayusuk/agent-loop/pull/715#pullrequestreview-6581495078), left open when it was merged.
- TECHNICAL-SPEC §6.3 "Restart": a run is stuck when the last move recorded from it to the server's build is a refusal. Step 1 refuses a run that isn't stuck. A run that is ended already goes straight to the signal, also when the server has another build by then. §11: `restart` is refused for a workflow that isn't stuck or doesn't run. PRODUCT-SPEC FR-12 AC5: the command refuses work that isn't stuck.
- #714 D1: a run that was terminated already is taken up "whatever build refused it". So some build did refuse it. #714 D4: a repeat of a command that stopped halfway goes on from there.
- **Root cause (R9).** `stuck` in `internal/api/restart.go` asks the projection only about the server's own build, and lets every terminated run through so that a repeat works after another upgrade. It never asks whether any build refused the run.
- `restart` ends a run only when `workflow_moves` has its refusal. No row of that table is ever deleted, and a terminated run isn't moved any more. So the refusal is still there for every repeat.
- **R10.** #714 D2 ended the use of the hosts' builds for the build wait. `Host.RunsBuild` and `Host.UnknownBuild` are called by tests only.

## Approach

- `internal/projection/moves.go`: `LastMoveRefused(workflow, run)` says whether the last move recorded of that run, to any build, was refused.
- `internal/api/restart.go`: `stuck` asks `RefusedFrom`, as before, and for a terminated run that the server's build didn't refuse also `LastMoveRefused`. A run that ended by itself is never stuck. Such a run, and a terminated one without a refusal, get the existing answer `<workflow> isn't running, so there is nothing to restart`.
- `internal/projection/runs.go`, `cmd/agent-loop/worker.go`: the comments on the build. The two methods go; the tests that used them get helpers of their own.
- `specs/TECHNICAL-SPEC.md`: one sentence in §6.3 "Restart", and a clause less in the `hosts` row of §10. PR #718 changes that row too, so the edit is as small as it can be.
- No workflow code changes, so no version guard and no replay history are needed.

## Steps

- [x] 1. A test that fails because of R9, `LastMoveRefused`, the fix, and §6.3.
- [x] 2. R10: §10, the comments and the two methods.

## Acceptance criteria

- `restart` refuses a terminated run that no build refused or that a later build took over, and a run that ended by itself, with the message for a workflow that doesn't run, and tells the project nothing.
- A repeat of a restart or abort that stopped halfway still finishes it, also after another upgrade (#714 D4).
- `mint` after a mint that was ended still names that run to the project (#714 D9).
- §10 no longer ties the hosts' build IDs to the build wait, and no code that only tests call is left for it.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.3 "Restart", §11, #714 D1: a run that is over is taken up by `restart` and by `item abort` only when it was terminated and either the last move recorded from it, to any build, is a refusal, or it is stuck on the server's build as a running run would be. Any other is refused as a workflow that doesn't run: a terminated run that no build refused or that a later build took over, and one that ended by itself. #714 D1's "whatever build refused it" is read as "some build refused it", not as "any terminated run". Why: `restart` ends only runs with a recorded refusal, and that record is never deleted, so a repeat still works. The second condition matters only after the owner went back to an older build and then forward again: without it, a repeat could be refused there. The cost is that healthy work which was terminated on the older build still counts as stuck on the newer one; that is accepted, because the project checks the claim or the plan's row first.
- **D2** [open] TECHNICAL-SPEC §6.2 "Missing runs", §6.3 "Restart": nothing takes up a plan whose workflow was terminated from outside, for example with Temporal's own tools, while its project runs, and that wasn't stuck. An item in that position is started again by the next full pass, and a mint by the next `agent-loop mint` (#714 D9). A plan is not: the project starts plan workflows only when a proposal is merged, on a restart signal, or when the project itself starts with no state. So neither a full pass nor a server restart helps, `plan abandon` finds no workflow, and while the plan is `materialising` or `materialise_escalated` every `mint` is refused with `materialise_unfinished`. The only way back is `agent-loop project remove` and then `agent-loop init`, which also stops all other work of the project. 0.7.0's `restart` takes such a plan up, because it accepts any terminated run; D1 ends that. Question for the owner: is that enough, or should a full pass or a command take up such a plan?

## Verification

Nothing beyond the repository's checks. The live test of #704 (`TestLiveFR12AC5_RestartOfWorkThatCantMove`) covers a repeat on a real Temporal server; its runs were refused before they are terminated, so it isn't affected.

## Risks and open questions

- PR #718 changes the same row of §10, so whichever is merged second gets a conflict on that line. The resolution is #718's row without `, for the `build <id>` wait, §6.4`.

## Outcome

Done as planned, in two steps. `restart` and `item abort` take up a run that runs when the server's build refused it, and a terminated one also when its last move to any build was refused. Every other run that is over gets `<workflow> isn't running, so there is nothing to restart` (for the abort, `workflow <workflow> isn't running`), and the project isn't told.

One addition to the approach: a run that ended by itself is refused too, also when an older server finished it after the server's build had refused it (D1).

Tests: `TestFR12AC5_ATerminatedRunThatNoBuildRefusedIsRefused` and the rows for `LastMoveRefused` in `TestFR12AC5_RefusedRunsAreTheStuckOnes` are new, and `TestFR12AC5_RestartCommand` has the command's output. The first one fails without the fix. With the lookup limited to the server's own build, `TestFR12AC5_ARepeatFinishesARestartAfterAnotherUpgrade` fails.

The guide needs no change: §8 already says that `restart` refuses work that isn't stuck. The changelog has no section for the next release yet, so the entry for it isn't written here. No follow-up issues.

Review round 1 of #724: R1 (a run that a later build took over still counted as stuck once it was terminated) changed the rule in D1 and §6.3, with `TestFR12AC5_ATerminatedRunThatALaterBuildTookOverIsRefused` and `TestFR12AC5_ARepeatFinishesARestartAfterGoingBackABuild`. R2 rewrapped the comment on `recordHost`. No pushbacks. New in this round: D2, on a plan whose run is terminated from outside, with a question for the owner.
