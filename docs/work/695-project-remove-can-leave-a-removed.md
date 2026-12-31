# Work plan: project remove can leave a removed project's agent-run slots taken for good

**Issue:** [#695](https://github.com/mayusuk/agent-loop/issues/695) (bug)
**Branch:** `issue/695-project-remove-can-leave-a-removed`
**Base:** `origin/main @ 7c2061d` (checked before branching)
**Status:** Done

## Summary

`agent-loop project remove` no longer reports success while the removed project's agent-run slots may still be taken. When the deployment workflow can't be told to free them, the command exits 1 and leaves the project's entry, and every repeat tells it again, also when nothing of the project runs any more.

## Context

- Issue #695; owner decision of 2026-12-30: fixed in 0.7.0.
- TECHNICAL-SPEC §11 "Project remove" and §6.2 (the deployment workflow), PRODUCT-SPEC FR-15 AC3 and AC6, FR-16 AC2. Work plan #477 D8 to D10 made the present behaviour.
- **Root cause.** `runProjectRemove` (`cmd/agent-loop/projectremove.go`) terminates the project's workflows and then sends the deployment workflow a `register` signal with `Fresh`, the only thing that frees the slots of a project whose workflow is gone. A failed signal is printed as a warning, and the command goes on to remove the entry and exits 0. The signal is sent only when the same call found running workflows, so a repeat finds none, sends nothing, and answers `nothing to remove`.
- `DeploymentWorkflow` handles the signal by exact workflow ID: it drops the slots and waiting requests of `project/<name>` alone, then grants the freed slots. A second one changes nothing. A slot request that arrives late from the ended workflow heals itself, because the grant can't be delivered and the slot goes to the next request.
- Temporal keeps an accepted signal until a server runs the workflow, so accepting it is enough: no server has to run.

## Approach

- **`cmd/agent-loop/projectremove.go`**: a helper `freeSlots` sends the signal and tells apart "sent", "no deployment workflow runs" (no error: nobody holds a slot) and "failed". The command calls it after the stops and before the entry is removed, whether or not it found running workflows, and a failure ends it with exit 1. For a project that is neither registered nor running it calls it too, before it answers `nothing to remove`.
- No workflow code changes, so the 0.5.0 and 0.6.0 histories replay as before.

## Steps

- [x] 1. Tests that fail because of the bug: a failed signal, and the repeat after it, for a registered and for an unregistered project.
- [x] 2. The fix, with the older tests that expected the warning or no signal brought in line.
- [x] 3. A deployment workflow test: a repeated signal frees nobody else's slots. A live test on a real Temporal server: the waiting project gets the slot after the repeat.
- [x] 4. TECHNICAL-SPEC §11 and `docs/GETTING-STARTED.md` §6.

## Acceptance criteria

- When the signal fails, the command exits 1, names the project, and leaves the entry, so that running it again finishes the removal.
- A repeat sends the signal although no workflow of the project runs any more.
- A deployment workflow that doesn't run is no error, as now.
- From the task: the removal stays safe to repeat at every step, and never frees the slots of another project.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §11 "Project remove": a deployment workflow that can't be told is a failed step, not a warning. The command prints `the deployment wasn't told to free <project>'s agent-run slots: <error>`, then that the workflows are stopped, that the entry is still in the config when it is, and to run the same command again, and exits 1 without editing the config or calling the server. For a project that is neither registered nor running, it says after the error that nothing else is left to remove, and to run the command again to free the slots. This replaces the warning. Why: the slots would stay taken for good, and the entry is what makes a repeat an ordinary removal.
- **D2** [gap] TECHNICAL-SPEC §11 "Project remove": the signal is sent on every removal, also when nothing of the project runs, and also for a project that is neither registered nor running. That last case stays an error (exit 1, `nothing to remove`, #477 D8), and says that the deployment was told to free any slots the project still held. Why: the entry of a project removed by 0.6.0 or older, or by hand, is already gone, and the command can't see whether it still holds slots. D4 has the names that aren't sent.
- **D3** [gap] TECHNICAL-SPEC §6.2: a name that never was a project, such as a typing error, is therefore added to the deployment workflow's project list, as a removed project's stays in it (#477 D10). Its only effect is a line in the workflow's log that the project couldn't be told of the deployment pause: once when the signal is handled, because the workflow answers it with the current pause, and at each later deployment pause or resume. The same lines are logged for every removed project. Why: leaving it out needs an unregister signal, which is a change to the workflow.
- **D4** [gap] TECHNICAL-SPEC §11 "Project remove": a name that can't have held a slot isn't sent to the deployment workflow. For a project that is neither registered nor running, that is any name the deployment config doesn't take (its pattern, #9 D15). For every project, it is a name whose workflow ID `project/<name>` is longer than 1000 bytes, Temporal's default limit; the config itself sets no limit. The removal then goes on as if no deployment workflow ran. Why: the deployment workflow signals `project/<name>` in answer, and Temporal fails its task for a longer ID, on each retry again, so it would handle nothing more for any project (review R1).

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- `AGENT_LOOP_LIVE=1` runs of the `TestLiveFR15` tests, on Temporal dev servers that the tests start.

## Risks and open questions

None for the owner.

## Outcome

- All steps and acceptance criteria are done, as in Approach, with no deviation. No workflow code changed, so the 0.5.0 and 0.6.0 histories replay as before.
- `TestFR15AC3_ProjectRemoveIsRepeatedUntilTheSlotsAreFree` and `TestFR15AC3_ProjectRemoveFreesAnUnregisteredProjectsSlots` failed on `main` and pass now. Two older tests expected the warning, and no signal for a project with nothing running: they now expect D1 and D2.
- Live, on a Temporal dev server of the test's own with one slot (`TestLiveFR15AC3_ARepeatedRemoveGivesTheSlotToTheOther`): the removal failed at the signal and left the entry and the slot, the repeat finished it, the waiting project's stage started, and a third run took nothing from it. The signal's failure is made by the test's client; the server itself wasn't stopped.
- The baseline check failed once on `TestD53_AStoppedBuildLeavesNothing` (`internal/runners`), under load. It passed three times alone and in the next full run. Nothing here touches that package.
- `CHANGELOG.md` has no section for 0.7.0 yet: the release task of the plan writes it.
- Review round 1 of #699: R1 to R3 all led to changes, and nothing was pushed back on. R1: D4 is new, and the length check also covers a registered name, which has no limit either. The live test now ends with the longest name, one more character and a deployment pause; without the fix it fails on the deployment workflow's failed task. R2: D3 and TECHNICAL-SPEC §6.2 name the log line at the signal itself. R3: the test asserts both messages and that the server isn't called.
- Review round 2 of #699: R4 led to a change of D1, which now has the words for a project with nothing else left to remove. No code changed.
