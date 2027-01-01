# Work plan: An item pinned to an older version can't be finished by a worker of that version, nor aborted

**Issue:** [#704](https://github.com/mayusuk/agent-loop/issues/704) (bug)
**Branch:** `issue/704-an-item-pinned-to-an-older-version-can`
**Base:** `origin/main @ daa75f7` (checked before branching)
**Status:** Done

## Summary

An item, mint or plan that a new version can't take over can be got going again, or ended, with one command that the server's message names: `agent-loop restart <workflow>`. `agent-loop item abort` works on such an item too. The server's message, the notification, the board, `host check`, the guide and the specs no longer send the owner to a worker of the old version, which can't help.

## Context

- Issue #704 and the owner's decision of 2026-12-31 on it. It builds on #705 (PR #710), whose supervisor step starts an item that has a standing claim and no workflow, and takes up unfinished plans.
- PRODUCT-SPEC FR-12 AC5, FR-10, FR-11 AC1, AC4, FR-9 AC1; TECHNICAL-SPEC §6.3 "Upgrades", §6.4 "Build wait", §11.
- **Root cause.** Only `agent-loop server start` polls workflow tasks, for its own build. `agent-loop worker` sets `DisableWorkflowWorker` in every release. So a workflow that stays pinned to an older build gets no workflow task, whatever worker runs, and every signal to it, an abort included, waits in it unread. The owner's two options (§6.3 "The refusal") both assume otherwise, and so does the build wait, which disappears while a worker of the old build has a heartbeat.
- What is recorded: `workflow_moves` has a row per refused move, with the workflow's run ID, its build and the server's build.
- The project workflow keeps the WIP, the agent-run slots, the running mint and the plans, and frees them when the item, mint or plan reports its end. A terminated workflow reports nothing.

## Approach

- **Which workflows are stuck** (`internal/projection/moves.go`, `internal/api/build.go`): a run whose last recorded move to the server's build was refused. The build wait shows every pinned workflow of another build, and a refused one on the server's own build, whatever workers run. Hosts no longer count.
- **The command** (`internal/api/restart.go`, `cmd/agent-loop/client.go`): `Restart` on the local API. It reads the workflow's latest run from Temporal, refuses unless that run is recorded as stuck, terminates that run by its run ID, and signals the project. `ItemCommand` abort on a stuck item does the same with the abort in the signal; pause, resume, `plan abandon` and `mint` on a stuck workflow are refused and name the command. A run that is already ended and was stuck goes straight to the signal, so a repeat finishes a command that stopped halfway.
- **The project** (`internal/workflows/restart.go`): a new signal `restart`, handled in the main loop, so it never runs beside a supervisor pass.
  - *Item*: #705's step starts the missing run. The start comes first: Temporal refuses it while a run exists, and only a successful one frees what the old run held. So nothing is freed from a newer run. An abort reaches the new run in its input. An item whose claim no longer stands gives back its WIP and slots.
  - *Mint*: matched by run ID. It frees the minter and the slot and keeps the last mint's plan. The next `agent-loop mint` is refused for the heartbeat timeout, and then while a plan proposal is open that the project doesn't know.
  - *Plan*: #705's `UnfinishedPlans` and `startPlan` start the workflow again from the plans table and the project's copy, after the heartbeat timeout.
- **Messages and docs:** the refusal and its notification, PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.1 to §6.4 and §11, `docs/GETTING-STARTED.md` §6, §8 and §9.
- `project remove` frees the slots that a project holds from the deployment, since the project's workflow is gone. Here the project runs and gives its slots back itself, so there is no step to share.

## Steps

- [x] 1. Tests that fail because of the bug, and the fix, for the build wait on the board and in `host check`.
- [x] 2. The refusal's text and notification.
- [x] 3. The API call and the command, `item abort` on a stuck item, and the other commands that a stuck workflow would leave waiting.
- [x] 4. The project's side for a mint, with the guard for a proposal that is already open.
- [x] 5. Specs and guide.
- [x] 6. After #710: merge `origin/main`; the project's side for items and plans.
- [x] 7. After #710: a live test on a Temporal dev server of its own with two projects and two builds.

## Acceptance criteria

- FR-12 AC5: an owner can get one stuck item, mint or plan going again, or end an item, without removing the project.
- A workflow that isn't recorded as unable to move is refused and keeps running.
- Nothing is pushed, reviewed, merged or filed twice, and a plan's issues aren't created twice.
- A command that fails halfway is completed by running it again.
- The server's message, the notification, the board, `host check`, the guide and both specs say the same.
- It works for a workflow stuck since 0.5.0 or 0.6.0, and touches only its own project.
- The 0.5.0 and 0.6.0 histories replay.

## Decisions

- **D1** [gap] PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.3 "Restart": a run is stuck when the last move recorded from it to the server's build is a refusal, and only such a run is ended. A later move to the same build that worked ends the refusal, which also stops `server start` from moving that run back. Why: the refusal is the only proof that the run can't go on, and a development build can have the same ID with other code. When a run was refused more than once, the latest refusal counts, and its build is the one shown. A run that was terminated already is taken up by the command whatever build refused it: there is nothing left to throw away.
- **D2** [gap] PRODUCT-SPEC FR-11 AC4, TECHNICAL-SPEC §6.4 "Build wait", §11: every workflow on another build than the server's shows the build wait, whatever workers run, and so does a stuck one that couldn't be moved back. This replaces #529 D2 and D9 for the wait. A stuck row's next action, and `host check`'s last column, name the restart command; a workflow that wasn't found stuck is left to the next server start. `host check` still judges against its own build, so between an upgrade of the program and the server's restart it lists everything that the restart will move. Why: no worker runs workflows. Workers still record their builds, and nothing reads them for this any more.
- **D3** [gap] TECHNICAL-SPEC §11: `item pause`, `item resume`, `plan abandon` and, for a stuck mint, `mint` are refused on a stuck workflow and name the command that helps. Why: they said "Sent" or timed out, and nothing would ever read them.
- **D4** [gap] TECHNICAL-SPEC §6.3 "Restart", §11: the server checks the record and the project first, ends the run by its run ID, and then signals the project. A project that isn't loaded or doesn't run refuses the command with nothing ended. A repeat of a command that stopped halfway goes on from there. Why: the run ID keeps a newer run safe, and no work is ended that nobody would take up.
- **D5** [gap] PRODUCT-SPEC FR-9 AC1, AC3, TECHNICAL-SPEC §6.3 "Restart": after a mint was restarted, `mint` is refused for 2 minutes (`mint_stopping`), and then while a plan proposal is open that the project doesn't know (`open_proposal`, naming it). When GitHub can't be asked within 20 seconds it fails and starts nothing. These checks come last in FR-9 AC1's order, after `daily_limit`, because the other refusals say what the owner has to do first. They read the open proposals only, through a new `OpenProposals` of the code host (INTEGRATION-SPEC §8.3). Why: the ended mint's agent can still open its proposal until its worker's next heartbeat, and the next mint has other keys, so it would open a twin.
- **D6** [gap] TECHNICAL-SPEC §6.3 "The refusal": the texts of the refusal, of the commands' output and of `host check`, as the specs now have them. The abort in the refusal names the project. Why: an item key can be on two boards.

- **D7** [gap] TECHNICAL-SPEC §6.3 "Restart": the project keeps a restarted item or plan in its state until the new run is started, and tries again at each pass. An item whose claim no longer stands starts nothing and gives back what it held. An abort for an item that a full pass already took up goes to the newer run. Why: the run is ended by then, so a start that GitHub or the projection refuses must not be lost, and the owner shouldn't have to repeat the command for it.
- **D8** [gap] TECHNICAL-SPEC §6.2 "Missing runs", §6.3 "Restart": a plan restarts from its row in `plans` or the project's copy, whichever has the later decision, with the finished items of both. Every stopped materialise that is taken up waits 2 minutes first, also one that #705 takes up after `project remove`. A plan whose row ended starts nothing, and one whose row is `materialised` leaves the planning state, so neither refuses a mint. Why: a row written by 0.6.0 has no finished items, the copy can be behind the row, and a materialise of the lost run can create issues until its worker's next heartbeat.
- **D9** [gap] PRODUCT-SPEC FR-9 AC1, TECHNICAL-SPEC §6.3 "Restart": `mint` names the last mint's run to the project when that run was terminated, with the time it ended. So D5's checks apply also when the restart stopped before its signal, when the signal isn't read yet, and after another upgrade. Why: the owner can run `mint` in place of the repeat that the message asks for.

## Two places that hold the same state

The project hears of an ended run by a signal, and keeps its own copy of what a plan's row in `plans` says. These are all pairs, and a failure between any two steps. RW is `internal/workflows/restart_work_test.go`, R is `internal/workflows/restart_test.go`, A is `internal/api/restart_test.go`.

**A plan: its row and the project's copy.** PAIRS is RW `TestFR12AC5_ARestartedPlanUsesWhatIsNewest`. In each pair it checks how often materialise runs, that no item is created twice, and whether `mint` is refused afterwards.

| Row in `plans` | Copy `materialising` | Copy `materialise_escalated` | No copy |
|---|---|---|---|
| `materialising`, row later | PAIRS: runs again | PAIRS: runs again | PAIRS: runs again |
| `materialising`, copy later | PAIRS: runs again | PAIRS: waits for the owner | - |
| `materialise_escalated`, row later | PAIRS: waits | PAIRS: waits | PAIRS: waits |
| `materialise_escalated`, copy later | PAIRS: runs | PAIRS: waits | - |
| `materialised`, tasks open, row later | PAIRS: the copy goes | PAIRS: the copy goes | PAIRS: only watches its tasks |
| `materialised`, tracking item closed, row later | PAIRS: the copy goes | The same branch | The same branch |
| `materialised`, copy later | PAIRS: runs, creates nothing | Can't happen: nothing escalates a materialised plan | - |
| `plan_abandoned`, row later | PAIRS: the copy goes | PAIRS: the copy goes | PAIRS: nothing to do |
| `plan_abandoned`, copy later | PAIRS: runs (can't happen, abandoning is final) | PAIRS: waits | - |
| No row (the projection was deleted) | PAIRS: runs from the copy | PAIRS: waits | PAIRS: nothing to do, the plan is known nowhere |
| `plan_proposed` | Only with the copy later: the project writes the merge to the row before it starts the plan's workflow, and that write can fail. Same branch as the other later copies | The same | Can't happen: a project with no state reads the row and handles the merge itself (#705 D10) |

A copy is never `plan_proposed`, `materialised` or ended here: a proposed plan has no workflow to be stuck, and the other two leave the planning state.

| Plan: failure between two steps | Test |
|---|---|
| Before the run is ended, or ending it fails | A `TestFR12AC5_ARepeatFinishesARestart`: nothing is signalled, the repeat ends it |
| After the run is ended, before the signal | The same test, also live; A `TestFR12AC5_ARepeatFinishesARestartAfterAnotherUpgrade` |
| The signal arrived, the row can't be read | RW `TestFR12AC5_ARestartedPlanOutlastsTheProjectionBeingAway` |
| The new run can't be started | None: Temporal refuses a start only while the plan has a run, and repeats any other failure itself. The restart stays in the state until the start has an answer |
| The new run is started, a second signal comes | RW `TestFR12AC5_ALateRestartLeavesTheNewerPlanRunAlone` |
| The project continues as new in between | None of its own: `Restarts` is part of the state it carries over, as `LostMint` is |

**A mint: its ended run and what the project heard.** NOTWIN is R `TestFR9AC3_AMintAfterALostOneOpensNoTwin`. Each case checks the 2 minutes, the open proposal, the freed slot and the next mint.

| How the project hears | It still has the mint as running | It doesn't |
|---|---|---|
| The signal | NOTWIN | NOTWIN |
| The signal, twice | NOTWIN | The same branch |
| The signal, and the next `mint` | NOTWIN | NOTWIN |
| Only the next `mint` (the restart stopped before its signal) | NOTWIN | NOTWIN |
| The next `mint` first, the signal later | NOTWIN | NOTWIN |
| Either, while a newer mint runs | R `TestFR12AC5_ALateRestartLeavesTheRunningMintAlone`, `TestFR9AC6_AMintAfterALostOneLeavesTheRunningMintAlone` | - |

| Mint: other pairs and failures | Test |
|---|---|
| The ended run's result arrives after the restart | R `TestFR9AC1_ALostMintsResultStillCounts` |
| The result arrived before the run was ended | None of its own: the project knows the proposal, and FR-9 AC1's `open_proposal` comes first |
| The run ended long ago, and the new mint's slot | R `TestFR16AC2_ANewMintKeepsItsSlotWhenTheLostOnesIsFreed` |
| What `mint` reads of the last run: running, ended by itself, none, terminated, unreadable | A `TestFR9AC3_MintBringsTheLastRunThatWasEnded` |
| GitHub can't be asked | R `TestFR9AC3_AMintAfterARestartNeedsTheProposals` |
| Paused, or another refusal, before or while GitHub is asked | R `TestFR9AC1_TheLostMintIsCheckedLast` |
| `restart` and `mint` at the same moment, so that the run ends after `mint` read it | None: the owner would have to run both within the same few milliseconds |
| `mint` after Temporal deleted the ended run (its retention), with the signal never sent | Not covered: the owner has to leave the failed command alone for longer than the retention, and then nothing is left that names the run |

## Holds and manual actions on a restarted item

A restarted item goes through #705's step, so the tests listed in `docs/work/705-items-in-progress-aren-t-adopted-when-a.md` cover how each action is read. The tests below show it for a restarted item, in `internal/workflows/restart_work_test.go`. TABLE is `TestFR12AC4_ActionsWhileTheItemWasStuckCount`, which makes each action twice: while the item is stuck, and during the new run's 2-minute wait.

| Hold, or row of FR-12 AC4 | Test for a restarted item |
|---|---|
| Hold `paused` | TABLE: `paused` added, removed, and the change merged while paused |
| Hold `aborted` | TABLE: `aborted` added, removed, and the item or change closed while aborted; `TestFR10AC7_AStuckItemIsAborted` for the command |
| Hold `blocked` | TABLE: still blocked, the blocker closed, `blocked` removed |
| Hold `needs-owner` | TABLE: `needs-owner` added and removed |
| Owner merges the change | TABLE |
| Owner closes the item | TABLE; `TestFR12AC5_ARestartedItemIsFoundWithoutABoardRow` |
| Owner closes the change without merging | TABLE, also while aborted |
| Owner reopens a closed item | None: nothing tells it from an item that never closed (#705) |
| Owner reopens a closed change | None of its own: #705's `TestFR12AC4_AChangeReopenedMeanwhileIsAdopted` runs the same code |
| Owner adds `ready` to a claimed item | TABLE |
| Owner removes `in-progress`, or assigns the item | TABLE, both |
| Owner adds or removes `needs-owner`, `paused`, `aborted`; removes `blocked` | TABLE, see the holds |
| Owner pushes while the item is stopped | None of its own: #705's `TestFR12AC4_AHeadPushedWhileHeldAndNoWorkflowRan` runs the same code |
| Someone else pushes | `TestFR12AC4_ARestartedItemReadsItsChangeAgain` |
| Manual review | `TestFR12AC4_ARestartedItemReadsItsChangeAgain` |
| Manual comment's thread resolved, or review dismissed, by a human or by a loop identity | None of its own: the review stage and the merge read the threads from GitHub, as for any item |
| Label changed by a human who isn't an owner | None of its own: #705 and the feed decide it, and a restart adds no code |
| Type label, informational labels, comments | None: the restart doesn't read them |
| Rows for unclaimed items, and for plan proposals | Don't apply: neither has a run that can be stuck |
| Merge of a fix to an escalated plan | `TestFR12AC5_ARestartedPlanHearsOfTheFix` |

A signal that the stuck run received and never read is lost. Labels count, because the new run reads them. A hold label that the owner removed while the item was stuck is the exception that #705 D5 describes: the claim comment names it.

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- The `TestLive…` tests of `cmd/agent-loop` and `internal/workflows` with `AGENT_LOOP_LIVE=1`, on Temporal dev servers of their own.

## Risks and open questions

None for the owner.

## Outcome

- All steps and acceptance criteria are done, as in Approach.
- Live, on a Temporal dev server of the test's own (`TestLiveFR12AC5_RestartOfWorkThatCantMove`, `cmd/agent-loop`; GitHub and Claude are stand-ins): two projects, and an older build whose item and plan workflows don't replay on the new one. The new server names the command for each. One project's item is reviewed again and merged on the pull request it had, after one implement run in all. The other's plan, stopped between its two issues, ends with one of each. An abort whose run was already ended, as if the server had stopped halfway, is completed by running the command. Restarting one project's item leaves the other project's stuck work as it was.
- The leftovers of #710 (R11 to R13) are done: tests for a merge that closed an item with `in-progress` removed and for an earlier claim's merge, a test for the WIP that the dry run counts, and C1 to C30 in `docs/LIVE-SCENARIO.md`.
- `CHANGELOG.md` has no section for 0.7.0 yet: the release PR #707 writes it, and has to replace its text on #704.
- Review round 1 of #715 (R1 to R7, all valid, no pushback): a plan whose row is `materialised` leaves the planning state (R1), the lost mint's checks come last and FR-9 AC1 lists them (R2), every pair of row and copy has a test (R3), `mint` brings a restart that stopped halfway (R4, D9), a repeated refusal updates its time (R5), the wait names the build the workflow is on (R6), and only open proposals are read (R7). Writing down the pairs found three more, fixed here: a repeated command did nothing after another upgrade, a late signal dropped the admission that a plan's newer run waits for, and a repeated signal for a mint started the 2 minutes again.
- Review round 2 of #715 (R8, valid): `TestFR9AC1_MintCommandStartsOrSaysWhyNot` checks the text of the `mint_stopping` refusal.
