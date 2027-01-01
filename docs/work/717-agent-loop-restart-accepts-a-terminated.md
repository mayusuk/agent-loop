# Work plan: agent-loop restart accepts a terminated run that was never stuck

**Issue:** [#717](https://github.com/mayusuk/agent-loop/issues/717) (bug)
**Branch:** `issue/717-agent-loop-restart-accepts-a-terminated`
**Base:** `origin/main @ 0ea58cf` (checked before branching)
**Status:** Done

## Summary

`agent-loop restart` and `agent-loop item abort` take up an item or mint whose run is over only when an earlier restart or abort ended it. Before, they took up any terminated run, such as one that `project remove` ended, and said that they had ended a stuck run. By the owner's ruling, `restart` also brings back a plan whose run was stopped from outside agent-loop, because nothing else does. Whenever the run was over before the command, the output says that it had already ended. TECHNICAL-SPEC §10 and the code no longer say that the hosts' build IDs are for the build wait, and two methods that only tests called are gone.

## Context

- Findings R9 and R10 of [round 3 on #715](https://github.com/mayusuk/agent-loop/pull/715#pullrequestreview-6581495078), left open when it was merged.
- TECHNICAL-SPEC §6.3 "Restart": a run is stuck when the last move recorded from it to the server's build is a refusal. Step 1 refuses a run that isn't stuck. A run that is ended already goes straight to the signal, also when the server has another build by then. §11: `restart` is refused for a workflow that isn't stuck or doesn't run. PRODUCT-SPEC FR-12 AC5: the command refuses work that isn't stuck.
- #714 D1: a run that was terminated already is taken up "whatever build refused it". So some build did refuse it. #714 D4: a repeat of a command that stopped halfway goes on from there.
- **Root cause (R9).** `stuck` in `internal/api/restart.go` asks the projection only about the server's own build, and lets every terminated run through so that a repeat works after another upgrade. It never asks whether any build refused the run.
- `restart` and `item abort` give Temporal the reason `agent-loop restart` when they end a run, in 0.7.0 too. Temporal keeps it in the run's close event.
- **R10.** #714 D2 ended the use of the hosts' builds for the build wait. `Host.RunsBuild` and `Host.UnknownBuild` are called by tests only.

## Approach

- `internal/api/restart.go`: a run that runs is judged by its recorded moves, as before. For one that is over, `restartable` asks who ended it: an item or mint is taken up when the termination reason is that of `restart` and `item abort`, a plan also when something else stopped it. Anything else gets the existing answer `<workflow> isn't running, so there is nothing to restart`.
- `internal/api/temporal.go`: `TerminationReason` reads the run's close event.
- `internal/api/v1/api.proto`, `cmd/agent-loop/client.go`: the replies get `already_ended`, and the output then begins with `The run of <workflow> had already ended.`
- `internal/projection/runs.go`, `cmd/agent-loop/worker.go`: the comments on the build. The two methods go; the tests that used them get helpers of their own.
- `specs/TECHNICAL-SPEC.md`: §6.3 "Restart", the `restart` row of §11, and a clause less in the `hosts` row of §10. PR #718 changes that row too, so the edit is as small as it can be. `specs/PRODUCT-SPEC.md`: FR-12 AC5 and D56, the owner's ruling. `docs/GETTING-STARTED.md`: §8 and §9.
- No workflow code changes, so no version guard and no replay history are needed.

## Steps

- [x] 1. A test that fails because of R9, the fix, and §6.3.
- [x] 2. R10: §10, the comments and the two methods.
- [x] 3. The owner's ruling on D2 and review round 2: who ended a run decides, and the output says when it had already ended.

## Acceptance criteria

- `restart` refuses an item or mint whose run is over and that no restart or abort ended, with the message for a workflow that doesn't run, and tells the project nothing.
- `restart` brings back a plan whose run was stopped from outside, and never says that it ended a run that was over before (owner's ruling, D2).
- A repeat of a restart or abort that stopped halfway still finishes it, whatever builds ran since (#714 D4).
- `mint` after a mint that was ended still names that run to the project (#714 D9).
- §10 no longer ties the hosts' build IDs to the build wait, and no code that only tests call is left for it.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.3 "Restart", §11, #714 D1: an item or mint whose run is over is taken up by `restart` and by `item abort` only when an earlier restart or abort ended that run, which its termination reason `agent-loop restart` shows. Any other is refused as a workflow that doesn't run, also when a build had refused the run and it was then ended by hand. This replaces #714 D1's last sentence, by which any run that was terminated already is taken up. Why: the recorded moves don't say who ended a run, so after a return to an older build they called healthy work stuck and could refuse a repeat. The reason is exact, needs no build, and 0.7.0 writes the same one. Nothing is lost by the refusal: the next full pass takes the item up (§6.2 "Missing runs"), and the next `mint` the mint (#714 D9).
- **D2** [gap] PRODUCT-SPEC FR-12 AC5, D56, TECHNICAL-SPEC §6.3 "Restart": a plan whose run was stopped from outside is taken up by `agent-loop restart plan/<project>/<plan>`, and the command says that the run had already ended, not that it stopped it. Why: the project starts plan workflows only when a proposal is merged, on a restart signal, or when the project itself starts with no state. So neither a full pass nor a server restart helps, `plan abandon` finds no workflow, and every `mint` is refused with `materialise_unfinished` while the plan is `materialising` or `materialise_escalated`. Without the command only `project remove` and `init` helped, which stop all other work of the project. Owner: 2027-01-01, yes, `agent-loop restart` may bring back a plan whose run was stopped from outside agent-loop, and it must say truthfully that the run had already ended, not that restart stopped it.
- **D3** [gap] TECHNICAL-SPEC §6.3 "Restart", §11, PRODUCT-SPEC FR-17 AC10: a plan's run counts as stopped when it was terminated, whoever did it, or when it is over and the plan isn't finished, because a cancelled plan workflow completes and leaves its row as it was. Not finished means that the plan's row says `materialising` or `materialise_escalated`, or that it says `materialised` and the decision log has no `plan_tasks_closed`, which the run records before it ends. A finished or abandoned plan whose run ended by itself is refused. Whenever the run was over before the command, the output says so (`already_ended` in both replies), also for a repeat. What the output says next is conditional: "If the loop still has the item" for an item and "If the plan isn't finished" for a plan, for `item abort` too. Why: the ruling asks for the truth about the run, and the project starts nothing for a finished plan or for an item whose claim ended.

## Verification

Beyond the repository's checks, the live test of #704 (`TestLiveFR12AC5_RestartOfWorkThatCantMove`) on a Temporal dev server of its own. It now ends the plan with another reason than `restart`'s and the item with the same one, and checks the output for both. It passed on 2027-01-01.

## Risks and open questions

- PR #718 changes the same row of §10, so whichever is merged second gets a conflict on that line. The resolution is #718's row without `, for the `build <id>` wait, §6.4`.

## Outcome

Done in three steps. The first version judged a terminated run by its recorded moves; review round 2 and the owner's ruling replaced that by who ended the run, so `internal/projection/moves.go` is unchanged in the end.

Tests, in `internal/api/restart_test.go`: `TestFR12AC5_AnEndedItemOrMintIsRefused`, `TestFR12AC5_ARepeatFinishesARestartWhateverBuildsRan`, `TestFR12AC5_RestartBringsBackAStoppedPlan`, `TestFR12AC5_RestartNeedsWhatItAsks`. In `internal/api/temporal_test.go`: `TestFR12AC5_TerminationReasonIsTheCloseEvents`. In `cmd/agent-loop/restart_test.go`: `TestFR12AC5_RestartSaysThatTheRunHadEnded`, and a row in `TestFR12AC5_RestartCommand`.

The changelog has no section for the next release yet, so the entry for it isn't written here. No follow-up issues.

Review round 1 of #724: R1 (a run that a later build took over still counted as stuck once it was terminated) and R2 (the comment on `recordHost`) were fixed. No pushbacks.

Review round 2: R3 (after a return to an older build, the recorded moves give the wrong answer) was fixed as the reviewer suggested, by the termination reason, for both cases. The lookup in the recorded moves for a terminated run is gone.

Review round 3: R4 (a plan that was cancelled while it watched its tasks was refused) and R5 (the output said that an item starts again also when its claim is gone) were fixed. D3 has no exception any more. The abort's output and the one for a stuck plan got the same condition.
