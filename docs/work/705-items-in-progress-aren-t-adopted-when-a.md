# Work plan: Items in progress aren't adopted when a removed project is set up again

**Issue:** [#705](https://github.com/mayusuk/agent-loop/issues/705) (bug)
**Branch:** `issue/705-items-in-progress-aren-t-adopted-when-a`
**Base:** `origin/main @ daa75f7` (checked before branching)
**Status:** Done

## Summary

When a project is set up again after `agent-loop project remove`, the supervisor takes up the items the loop had claimed: each continues from its last completed stage, and one that was paused, aborted, blocked or waiting for the owner stays so. The same step starts a run for any claimed item whose workflow is gone. Open plan proposals and unfinished plans come back too.

## Context

- Issue #705; owner decision of 2026-12-31: fixed in 0.7.0.
- PRODUCT-SPEC FR-12 AC1, AC2 and AC4, FR-2 AC3 to AC5, FR-3 AC3 and AC4, FR-10 AC7, FR-13 AC7. TECHNICAL-SPEC §6.1 (claim number), §6.2 step 3, §10 ("Rebuilt by the full reconcile from the tracker records") and §11 "Project remove". INTEGRATION-SPEC §6.1, §6.5, §8, §9.3.
- **Root cause.** The reconcile of step 3 was only half built. `Reconcile` (`internal/workflows/supervisor.go`) reads the items in the project's own state, which is empty after a fresh start, and nothing lists the issues with `in-progress`. `core.Pick` rightly leaves those out as `claimed`. So no code path starts a run for a claimed item without one. The project's plans live in the same state and are lost the same way.
- `LoadItem` rebuilds rounds, findings, fix counts and approvals from the records, but it reads no label and no hold, and sees only an open change. It can't be used alone: a paused item would run, and an item whose change had just merged would be implemented again.
- The workflow ID is the item's lock: Temporal refuses a second `item/<project>/<item>` while one runs, on any build.
- A terminated workflow doesn't stop its handler. The worker learns of it at the run's next heartbeat.

## Approach

- **Ports.** `WorkTracker.Claimed` lists the open items with the `in_progress` marker. `CodeHost.LastChange` returns the change on the item's latest loop branch in any state, and `Change` gets `ClosedAt`. Conformance cases C29 and C30.
- **Core.** `core.ReadClaim` reads the loop's status records: whether its claim stands, since when, and the hold it was left in. `Started.Missing` carries that, the markers and what happened to the change meanwhile. `started` then restores the hold, finishes a merged item, or picks the next stage as for any claim.
- **Workflows** (`missing.go`, a step of its own). On a fresh start and on each full pass the project lists the claimed items and starts each one's workflow before anything is written: a running workflow refuses the start. The item's workflow then checks the claim again, waits until a handler of the lost run must have stopped, loads the facts and claims with the next number. Plans: on a fresh start the project reads its unfinished rows from `plans`, and each proposal's state from the code host.
- The project's new commands are behind `workflow.GetVersion`. The item workflow's new path is taken only with a new input field, which no older history has.
- `run --dry-run` lists the items that would be taken up.

## Steps

- [x] 1. A test that fails because of the bug: a fresh project with a claimed item and no workflow.
- [x] 2. Ports, adapters, conformance cases C29 and C30, INTEGRATION-SPEC.
- [x] 3. Core: read the claim, restore the hold, finish a merged item.
- [x] 4. Workflows: take up claimed items; the three cases from #704's design and the handler of the lost run.
- [x] 5. Plans and proposals of a removed project.
- [x] 6. Dry run, TECHNICAL-SPEC, guide and changelog.
- [x] 7. Live test on a Temporal dev server of its own: remove, set up again, and a running item that refuses the start.

## Acceptance criteria

- FR-12 AC1: after `project remove` and `init`, every item the loop had claimed gets a run, without a label change by the owner.
- FR-12 AC2: it continues from its last completed stage; nothing is implemented, reviewed, merged or filed twice.
- An `in-progress` label without a standing claim of this project by the loop's identity starts nothing.
- A paused, aborted, blocked or escalated item starts no run.
- No item gets a second workflow while one runs.
- The 0.5.0 and 0.6.0 histories replay.

## Decisions

- **D1** [gap] PRODUCT-SPEC FR-12 AC1, FR-13 AC7, TECHNICAL-SPEC §6.2 step 3: an `in-progress` item is this loop's when the loop identity's own status records of this project (keys `item/<project>/<n>#…`) show a claim that stands: no release, close or merge by hand recorded after it, and no later claim by another project. The label alone is left alone and nothing is written. That includes an item whose server stopped between the label and the claim record; the owner puts `ready` back. A renamed project takes nothing over. Why: anyone with write access can set a label, but only the loop writes its records (FR-2 AC5). Known limit: a person who puts `in-progress` back on an item whose claim record stands is taken at their word, and so is one who closes an item and reopens it with the label still on, while nothing ran.
- **D2** [gap] INTEGRATION-SPEC §8.3, PRODUCT-SPEC FR-12 AC2: the code host gets `LastChange`, the change of the item's latest loop branch in any state, with `ClosedAt`. A merge or close counts when it happened during the standing claim and isn't recorded yet. Merged by the loop: the follow-up is filed once (its key holds the change) and the issue is closed. Merged by hand: recorded, no follow-up, as today. Closed by hand: escalated `change_closed`. Why: `ChangeForItem` sees only open changes, so a merged item would be implemented again. A change that was closed, recorded and then reopened meanwhile is adopted, as FR-12 AC4 says, with a `change_reopened` record. A change the owner opened from another branch and that ended meanwhile isn't noticed.
- **D3** [gap] TECHNICAL-SPEC §6.1, INTEGRATION-SPEC §6.5: an item that is taken up gets the next claim number with a `claim` record of reason `taken_up`. That record continues the standing claim, so older holds still count; a claim without it starts anew. Why: keys from the lost run would otherwise suppress the new run's comments and runs.
- **D4** [gap] TECHNICAL-SPEC §6.5: the new run waits 2 minutes, the heartbeat timeout, before it reads or writes anything. Then it reads the claim again, and ends without a write if its records ended it; an item that lost only its label or got a person assigned is released (D13). Why: a terminated workflow doesn't stop its handler at once; the worker stops it and revokes its tokens at a heartbeat. A crash rerun waits the same time. All taken-up items wait, because the project can't know whether a handler still runs.
- **D5** [ambiguity] PRODUCT-SPEC FR-12 AC2, FR-10: an item stays paused, aborted or escalated when its marker or its last record says so, and the claim comment says which label to remove. A missing marker is set again. Why: who removed a label while nothing ran isn't known (as #550 reads it), and a wrong hold costs one click while a wrong start costs a run. `blocked` counts by the marker only, because the loop records no unblocking; blocked with no dependency left escalates `blocked_no_dependency`. The owner isn't notified again for an escalation that was already recorded. Two holds at once follow FR-12 AC4: an abort ends the others, and a paused item is escalated only when it resumes.
- **D6** [gap] TECHNICAL-SPEC §10, PRODUCT-SPEC FR-3, FR-6, FR-16: rounds, open findings, approvals and the gate-fix and environment-fix counts since the last resume come from the records, so `max_gate_fixes` isn't refilled. Attempts and time limits start again. The day's run count comes from `stage_runs`, and the daily limit applies when a stage asks to start. Why: §10 says what the records hold.
- **D7** [ambiguity] PRODUCT-SPEC FR-2 AC2, AC3: all claimed items start, in pick order, also above the WIP limit, and nothing new is picked until fewer than the limit are left. Their agents start as slots allow: of the ones waiting, the next in priority order gets a slot (#161 D2). A free slot goes to the first that asks, as for items picked together, so a lower-priority item can run first. While the claimed items can't be read, a fresh project picks nothing. Why: every claimed item holds WIP until it is released, and leaving some out would only hide them.
- **D8** [gap] PRODUCT-SPEC FR-8 AC4, FR-10, FR-13: when several things happened meanwhile, the order is merged, item closed, assigned to a person or `in-progress` removed (released), then the holds of D5 and with them a change that was closed (escalated) or reopened (adopted). Why: a merge can't be undone, and an assigned item is the person's.
- **D9** [gap] TECHNICAL-SPEC §6.2 step 3: the step runs on a fresh project's first pass and on every full pass, so an item whose workflow failed or was terminated under a running project is started again too. The start comes before any write, and Temporal refuses it while the item's workflow runs on any build. A project that had lost only its own state learns of the item this way. The new commands are behind `GetVersion("start-missing-runs")`. Why: FR-12 AC1 says "starts missing runs" without limiting it to a setup.
- **D10** [gap] PRODUCT-SPEC FR-9 AC1, FR-12 AC1, FR-17, TECHNICAL-SPEC §11 "Project remove": a fresh project reads its unfinished plans from the `plans` table. An open proposal blocks `mint` again and is watched; one merged or closed meanwhile is handled as if it had just happened; a stopped materialise runs again, creating each item once; an escalated one waits for its fix; a materialised one is watched until its tracking item closes. A mint that was stopped isn't started again: the owner runs `mint` again. The `plans` table gets two columns for this: the items materialise had finished, so an owner's hold on one is kept after a fix (FR-17 AC8), and the plan version its workflow had seen, so that version isn't taken for a fix. A row written by 0.6.0 has neither: there, a finished item can be labelled `ready` again. A mint that escalated last is shown again and passed to the next mint as before. Why: only the owner starts a mint. If the projection database was deleted too, the plans aren't found.
- **D11** [gap] TECHNICAL-SPEC §11 "Project remove": the project's pause isn't kept over a removal. A project that is set up again starts unpaused, so its items continue. Why: the pause is the removed project's state, and setting it up again is the owner's act.
- **D12** [gap] INTEGRATION-SPEC §12.3, PRODUCT-SPEC FR-1 AC6: `run --dry-run` lists the claimed items with no run that a pass would take up again, and counts them in the WIP. Without a server it can't know which ones run, so it lists all open claimed items with the label and says the server takes up those with no run. With a server it also lists the items on the board that were closed or lost the label (D13). Why: the dry run shows what one pass would do, and the pass now does this.
- **D13** [gap] PRODUCT-SPEC FR-12 AC4, FR-11 AC1, TECHNICAL-SPEC §6.2: an item that was closed, or lost `in-progress`, while nothing ran isn't in the tracker's list of claimed items, so the project also looks at the items on its board. When the claim stands, the item is taken up and the claim ends as the table says: labels removed, recorded, off the board. When the records already ended it, only the board row goes. The loop's own merge leaves no such record: an item that it merged, that is closed and has no `in-progress` counts as finished, because its workflow removes the label only after it filed the follow-up. An item that the loop finished during a full pass is so left alone. Who removed the label isn't known, so it counts as the owner's: a wrong release costs one `ready`. Limits: without the projection database such an item isn't found, and the row of an item that can't be read (deleted or moved) stays. When the run is lost between the loop's merge and the follow-up, the merge closes the issue, and a person removes the label as well, the follow-up isn't filed.
- **D14** [ambiguity] PRODUCT-SPEC FR-12 AC4 (owner push), D47, FR-6 AC6: when an item is held as it is taken up and its head isn't the one last reviewed, the push counts as the owner's and its review is an `owner_push` review, which uses no round. Why: nothing recorded who pushed while nothing ran, and D47 goes by the item's state when the move is seen, which is stopped. If it was the coder's last push before the hold, one review isn't counted; the other reading would charge the owner's push, which the table forbids. The head of an item that isn't held stays the coder's.
- **D15** [ambiguity] PRODUCT-SPEC FR-12 AC4 (`ready` on a claimed item): the loop leaves the label alone when it takes an item up. Why: the table says ignored. After a later release the item is then picked again, as in a run that was never lost.

## FR-12 AC4 and the other holds, for an item or plan that is taken up

Each row is an action made, or a record written, before or while nothing ran. C is `internal/core/missing_test.go`, W is `internal/workflows/missing_test.go`.

| Action or record | What happens | Test |
|---|---|---|
| Merge by hand, or by the loop; also when it closed the item | Recorded, or follow-up once; the item is finished | W `TestFR12AC2_TheItemsChangeEndedWhileNoWorkflowRan`, `TestFR12AC4_AClaimThatHadToEndMeanwhileEnds`; C `TestFR12AC4_WhatHappenedWhileNoWorkflowRan` |
| Change closed, on a running, paused, escalated or aborted item | Escalated; on resume when paused; nothing when aborted | the same C test, W `TestFR12AC2_TheItemsChangeEndedWhileNoWorkflowRan` |
| Change reopened, on an escalated, paused, blocked or aborted item | Adopted | the same C test, W `TestFR12AC4_AChangeReopenedMeanwhileIsAdopted` |
| Merged and finished by the loop, still listed or on the board | Left alone; the board row goes | W `TestFR12AC2_AnItemTheLoopFinishedIsNotTakenUp` |
| Item closed | Claim ends, labels removed, off the board | C, W `TestFR12AC4_AClaimThatHadToEndMeanwhileEnds` |
| Item closed, then reopened with its label | As if never closed (D1) | none: nothing tells them apart |
| `in-progress` removed, or assigned to a human | Released | the same C and W tests, W `TestFR12AC2_TheClaimIsReadAgainAfterTheWait` |
| `in-progress` set by another person | Left alone (D1) | W `TestFR12AC1_ALabelAloneIsNotAClaim` |
| `ready` added | Ignored, stays (D15) | W `TestFR12AC1_AFreshProjectStartsAClaimedItemsMissingRun` |
| `needs-owner`, `paused`, `aborted` or `blocked` added or removed, alone and two at once | D5 | C `TestFR12AC2_TakenUpItemStaysHeld`, W `TestFR12AC2_AHeldItemStaysHeldWhenTakenUp` |
| Dependency closed while blocked | Continues, or escalates when it isn't done | C `TestFR12AC2_TakenUpItemStaysHeld`, `TestFR12AC2_TakenUpItemClaimsAgainAndContinues` |
| Type and informational labels | No effect on a claimed item; the type orders the start | W `TestFR2AC3_MissingRunsComeBeforeNewPicks` |
| Owner push | `owner_push` review (D14) | C `TestFR12AC4_AHeadPushedWhileHeldAndNoWorkflowRan` |
| Untrusted push, manual review, thread or comment | Read by the next stage and at the merge, as for any adopted change | none of its own: the code doesn't differ |
| Rounds, findings, fix counts, approvals | From the records (D6) | W `TestFR12AC2_LoadMissingReadsTheLastChange`, C `TestFR12AC2_TakenUpItemClaimsAgainAndContinues` |
| Provider-limit or daily-limit wait, attempts, time limits | Not kept: the stage asks again (D6) | none |
| Proposal merged by the owner or by someone else, or closed | As if it happened now | W `TestFR12AC1_AFreshProjectTakesItsPlansBack` |
| `needs-owner` removed from a proposal | Ignored | none: no code reads it |
| Plan fix merged, items finished, version seen | Runs once after a real fix; an owner's hold stays | W `TestFR17AC8_APlanTakenBackKeepsAnOwnersHold` |
| Mint that escalated | Shown again; only the owner mints | W `TestFR10AC1_AnEscalatedMintIsStillShown` |

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- The live tests, on Temporal dev servers that the tests start.

## Risks and open questions

None for the owner.

## Outcome

- All steps and acceptance criteria are done, as in Approach.
- `TestFR12AC1_AFreshProjectStartsAClaimedItemsMissingRun` failed on `main` (no stage started) and passes now.
- Three cases from the design of #704, checked against the old code. (1) `Claim` already allowed a claim on an `in-progress` item; a taken-up item now gets a new number. (2) `LoadItem` ignored the labels, and (3) it saw only open changes: both were real, and are covered by `TestFR12AC2_AHeldItemStaysHeldWhenTakenUp` and `TestFR12AC2_TheItemsChangeEndedWhileNoWorkflowRan`. The old run's handler is waited out (D4).
- Live, on a Temporal dev server of the test's own (`TestLiveFR12AC1_ARemovedProjectsItemContinuesOnceItIsBack`): a project is removed while its stage runs and set up again with `init`; its item runs again as claim 2, no earlier than 2 minutes later. Then only its project workflow is lost: the next one learns of the running item and starts nothing. GitHub and Claude are stand-ins.
- The recorded 0.5.0 and 0.6.0 histories replay. Without the `GetVersion` guard eight of them fail.
- An item whose workflow fails while the project runs is now started again at the next full pass (D9), which `TestFR16AC2_ItemEndingWithoutItemEndedFreesItsSlot` had to allow for.
- CI of #710 failed once on macOS: `TestFR2AC3_MissingRunsComeBeforeNewPicks` expected the bug's agent first although both items asked for a free slot at the same moment. The specs fix the order only for picks (FR-2 AC2) and for waiting stages (TECHNICAL-SPEC §6.3 "Order"), so the product is right. The test now lets both items ask while the project is paused, and then checks the order. Under load (`-race`, 8 processes of 40 runs) the old test failed 44 of 320 times and the new one never.
- `CHANGELOG.md` has no section for 0.7.0 yet: the release PR #707 writes it, and has to drop #705 from its known issues and its guide text.
- Review round 1 of #710 (R1 to R7, all valid): what a plan's workflow knew is kept in `plans` (R1), an abort or a pause wins over an escalation (R2), a reopened change is adopted (R3), an item closed or unlabelled meanwhile is settled (R4), `ready` stays (R5), the claim comment says what came of the item (R6), and the guide names the case of a running project (R7). Going through the other rows of FR-12 AC4 also found the owner's push (D14), an escalated mint that the board no longer showed, and a plan version that was taken for a fix (D10).
- Review round 2 of #710 (R8 to R10, all valid): an item that the loop itself finished isn't taken up again when a full pass overlaps its end (R8), the dry run lists closed and unlabelled items from the server's board (R9), and a stale board row goes also when its item has the label (R10).
