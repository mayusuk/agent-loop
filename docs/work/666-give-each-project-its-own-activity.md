# Work plan: Give each project its own activity queues

**Issue:** [#666](https://github.com/mayusuk/agent-loop/issues/666) (feature)
**Branch:** `issue/666-give-each-project-its-own-activity`
**Base:** `origin/main @ 10c5750` (checked before branching)
**Status:** Done

## Summary

Each project's activities run on task queues of its own, `project/<name>/core` and `project/<name>/cap:<set>`, so a host that hasn't loaded a project never takes its work. Workflows stay on `core`. The first 0.7.0 server records which project 0.6.0 ran, and that project's workers also poll the shared queues of 0.6.0, so work queued before the upgrade still runs. A deployment still runs one project.

## Context

- TECHNICAL-SPEC §6.4 (queue names, "The shared queues of 0.6.0", "Queues of items in progress"), §6.3 "Upgrades", §10 (`shared_queues`), §14 "Upgrade test"; PRODUCT-SPEC FR-15 AC4, FR-14, D54; 0.7.0 plan D1 and D2; #665 D1.
- Task queues are named in `internal/workflows/wire.go` and used in `coreOpts`, `treeOpts`, `stageOptions`, `resolveFindings`, `coreCtx` (`project.go`), `planWF.run` and `checkEnvironment`.
- `cmd/agent-loop/itemqueues.go` (#639) starts and stops the queues of items in progress on every heartbeat.
- #667 works on `serverstart.go`, `reload.go` and `internal/api/service.go` at the same time, so this change adds one call to `serverstart.go`.
- Checked first, before the design was fixed: with the new names, the 0.5.0 and 0.6.0 corpora replay without a version guard (the SDK compares an activity's ID and type). On a dev server, a run that a real 0.6.0 build left on `cap:agent` and a poll it left on `core` are taken by this build after the move.

## Approach

- `internal/workflows/wire.go`: `ProjectQueue(project, queue)` puts a queue name in its project. `WorkerQueues` and `ItemQueues` take the project and return its queues. `SharedQueues` gives the 0.6.0 names beside them. Every activity option names its project's queue; child workflows keep `CoreQueue`.
- `internal/projection`: the `shared_queues` table, with one row that is written once.
- `cmd/agent-loop/sharedqueues.go`: `recordSharedQueues` for `server start`, and `sharedQueues`, which looks for the record on each heartbeat of a worker and starts the shared queues when its project owns them. `queueSet` adds the shared queue beside each queue of an item in progress.

## Steps

- [x] The `shared_queues` record in the projection
- [x] Project queue names, used by every activity, with a test of every activity kind; `server start` writes the record, and the owner's workers poll the shared queues
- [x] The upgrade test runs work that 0.6.0 queued, and the live tests and history recorders poll the project's queues
- [x] Outcome, after the live tests

## Acceptance criteria

- A test schedules every activity kind (project, item, stage, environment check, mint, materialise) and finds each on its project's queue.
- The 0.5.0 and 0.6.0 corpora in `internal/workflows/testdata/histories/` replay. If they need a `workflow.GetVersion` guard, a history recorded before the change is added and replays too.
- An activity that 0.6.0 scheduled on `core` or `cap:agent` before the upgrade is run by a 0.7.0 worker for its own project, and never for another.
- A run waiting on a capability set that the profile no longer has is still picked up (the #639 tests pass on the new names).
- `TestLiveTemporal_Upgrade` passes from 0.6.0 with a run queued before the upgrade.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 "Upgrade test": `AGENT_LOOP_UPGRADE_FROM=<version>` names the release that `TestLiveTemporal_Upgrade` upgrades from. Why: N-1 is the changelog's second version, which stays 0.5.0 until the 0.7.0 section is added at the end of the release (T9), and this change has to be proved from 0.6.0 now.
- **D2** [gap] TECHNICAL-SPEC §6.4 "The shared queues of 0.6.0": when the running workflows can't be listed, or the record can't be read or written, `server start` exits 1 and leaves no record. Why: once the project workflow of this start runs, a later start could no longer tell a project that 0.6.0 ran from a new one.
- **D3** [ambiguity] TECHNICAL-SPEC §6.4 "The shared queues of 0.6.0": "the shared `cap:<set>` queue beside each of the project's own" is read as including the queues of items in progress (#639), under the same rules: only while a run waits with that set, and not with an outdated profile. Why: a run that 0.6.0 queued before its stage moved to Docker waits on such a queue.
- **D4** [gap] TECHNICAL-SPEC §6.4 "The shared queues of 0.6.0": for each shared queue beside one of the profile's, the owner's worker prints `also polls <queue>, for work that agent-loop 0.6.0 queued`, once, and polls it until it stops. The shared queues of items in progress (D3) come and go with those items, so they keep the messages of #639: `also polls <queue>, which an item in progress uses` each time one is added, and `no longer polls <queue>` when it is stopped. The queues in the worker's first line are the project's own. A queue that doesn't start is logged and tried again at the next heartbeat. Why: the worker already says so for the queues of items in progress.
- **D5** [open] TECHNICAL-SPEC §6.3 "Upgrades": Temporal refuses to make a build current while a queue that the current build uses has waiting work and no worker of the new build polls it. `server start` tries for 30 seconds and then exits 1, so the workers must start within that time. It was so before this change too. But with a queue per project, one project that no worker can load and that has work waiting would stop the next upgrade for every project, against FR-15 AC5. The second case follows from the first and wasn't run. Filed as #680, which is now part of #668.
- **D6** [open] `docs/GETTING-STARTED.md` §8 (T9): going back from 0.7.0 to 0.6.0 needs its own steps. A 0.6.0 worker doesn't poll the projects' queues, so an activity that 0.7.0 scheduled there waits, and 0.6.0's `server start` meets the refusal of D5.
- **D7** [gap] TECHNICAL-SPEC §14 "Upgrade test": the run that 0.6.0 queued is in a fifth project, `queued`, beside the four that §14 lists (#531 D13), together with a poll that 0.6.0 queued on `core`. Why: both must still wait when 0.6.0 stops, so no 0.6.0 worker may take work from that project's queues by then, while the other four need their runs taken. The project also releases no other item while its poll waits. §14 should say five projects, and name the queued poll.

## Verification

`AGENT_LOOP_LIVE=1 AGENT_LOOP_UPGRADE_FROM=0.6.0 go test -run TestLiveTemporal_Upgrade ./internal/workflows/`, the same from 0.5.0 (the default), the other live Temporal tests, and builds for Linux and without cgo. The dev servers are the tests' own, on free ports.

## Risks and open questions

None for the owner.

## Outcome

Done as planned, with no `workflow.GetVersion` guard: both corpora replay with the new queue names.

- Every test that runs the workflows now also checks that each activity is on a queue of its workflow's project (`queueLog`). `TestFR15AC4_EveryActivityRunsOnItsProjectsQueue` names the queue of each kind.
- `TestLiveTemporal_Upgrade` has a fifth project, `queued`: a run that waits on `cap:agent` and a poll that waits on `core` when 0.6.0 stops. Both run after the upgrade, once, and the next activities go to the project's own queues. It passes from 0.6.0 and from 0.5.0. With a worker that doesn't poll the shared queues it fails, because Temporal refuses to make the new build current (D5).
- The other live Temporal tests pass, and the corpus recorder records every state on the new queues (into a scratch folder; the 0.7.0 corpus is T9's).
- `cmd/agent-loop/wire.go` keeps the limit of one project (T4 removes it).
- User docs: nothing in them names the queues, and the owner's upgrade steps don't change. The 0.7.0 upgrade notes and the changelogs are T9's.

Filed: #680 (D5).

Review round 1, on the code merged with `origin/main` (#667 rewrote server start):

- R1: the fifth project is D7, and the test's comment cites it. R2: D4 gives the message of each kind of shared queue.
- R3: `TestTECH64_ServerStartRecordsTheOwnerBeforeAnyWorkflowRuns` runs `serveProjects` against an in-process Temporal stand-in. The owner is recorded when the workflow worker starts and at every workflow start, with one project, beside a new one, when the project that ran is skipped, on a new deployment and on a later start. A start refused for an unregistered project records nothing. The record then decides which project's worker polls the shared queues, through `newQueueSet`, the worker's own wiring. `runWorker` itself needs GitHub Apps and isn't run. The test fails when the call is dropped, or moved before the check for unregistered projects, after the worker's start or after the workflow starts. The merge left the call in its place, and needed no change to it.
- Run again after the merge: `TestLiveTemporal_Upgrade` from 0.6.0 passes (246.68 s: items_and_mint, plan, escalations, slots and queued), and `TestFR12AC5_ReplayPreviousReleaseCorpus` replays every 0.5.0 and 0.6.0 history. CI doesn't run the live test.
- No pushbacks.

Review round 2: R4 (the outdated-profile rule for a shared queue) led to more steps in `TestTECH64_TheOwnerPollsTheSharedQueueOfAWaitingRun`: both queues stop when the profile changes, don't start while it differs, and start again after. Only tests changed, so the live test wasn't run again. No pushbacks.
