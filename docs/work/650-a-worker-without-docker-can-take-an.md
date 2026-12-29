# Work plan: A worker without Docker can take an older item's stage that moved to Docker, and the run fails

**Issue:** [#650](https://github.com/mayusuk/agent-loop/issues/650) (bug)
**Branch:** `issue/650-a-worker-without-docker-can-take-an`
**Base:** `origin/main @ 644cc51` (checked before branching)
**Status:** Done
**Plan:** T5 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md`

## Summary

A worker without the capability `docker` that takes a stage run whose profile runner is `docker` now hands the run back before it starts anything. The workflow records `docker` in the run's capabilities and queues the same run again, so it ends up on a worker with Docker, or waits for one with the board naming it. Before, the run failed and used up the item's attempts.

## Context

- PRODUCT-SPEC FR-14 AC2 and AC5, D54 (f); TECHNICAL-SPEC §6.3 (slots) and §6.4 "The Docker hand-back"; #675 D20.
- **Root cause.** A run's queue is named from the capabilities its item started with (#523 D-b), and its runner comes from the profile of the worker that takes it (§13). When only some stages moved to Docker, another stage still uses the old queue, so a worker without `docker` polls it, takes the moved stage and starts the docker runner, which can't run there. `RunStage` had no answer but a failed run.
- Items and mints share `stageRun` (`internal/workflows/item.go`), so one change covers both. An environment check has its own path in `verify.go` and always requires `docker`, so it stays as it is.
- #668 (T4) changes `worker.go`, `wire.go` and `itemqueues.go`, and adds the 5-minute limit to the stage run path. This change stays small there.

## Approach

- `internal/workflows/stage.go`: `StageRequest.HandBack` says that the workflow can take a hand-back, and `StageReport.NeedsDocker` is the hand-back. `RunStage` checks first, before it records the host.
- `internal/workflows/activities.go`: `Activities.NoDocker` says that the worker has no `docker` capability. `cmd/agent-loop/worker.go` sets it.
- `internal/workflows/item.go`, `stageRun`: on a hand-back, record the new set (activity `RunHandedBack`) and queue the same request once more on the queue of that set. `GetVersion("docker-hand-back")` guards it (D1).
- `internal/projection/runs.go`: `SetRunCaps` updates `stage_runs.caps`. The board and the worker's queue lookup already read it.
- Docs: `docs/GETTING-STARTED.md` §3 and §7 say that such a run fails. The changelog's `## 0.7.0` section is T9's (#672).

## Steps

- [x] A test with #650's steps that fails because of the bug
- [x] The worker hands the run back and the workflow queues it again with `docker`
- [x] The worker command says whether it has `docker`
- [x] Histories from before and after the change
- [x] The getting-started guide

## Acceptance criteria

- With #650's steps, the run ends up on the worker with `docker`. It uses no attempt, no crash rerun and no second unit of the daily limit, and it keeps its agent-run slot.
- With no healthy Docker host, the run waits, and the board shows `capable_host agent,docker`.
- A mint run that moved to Docker is handed back in the same way.
- A run is handed back at most once: the queue it moves to is polled only by workers with `docker`.
- The 0.6.0 corpus replays, and a history recorded before the change is added.
- #675 D20: a run whose request doesn't say that its workflow can take a hand-back fails as in 0.6.0, and never runs in a weaker sandbox.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.4 "Older histories": the workflow reads `GetVersion("docker-hand-back")` when a hand-back arrives, not before each run, and the request's flag has no version of its own. Why: Temporal keeps a version that was first read during a replay for the rest of the workflow run. A read before each run would stay at the old version in every workflow that moved from 0.6.0, and its next runs could never be handed back, against #675 D20. The flag needs no guard, because Temporal doesn't compare an activity's input on replay.
- **D2** [gap] TECHNICAL-SPEC §6.4 "At most once": the request that is queued again doesn't allow another hand-back. Why: the queue already keeps workers without `docker` away. If one took the run all the same, it would fail as in 0.6.0 and not go round for ever.
- **D3** [ambiguity] TECHNICAL-SPEC §6.4 "Before it starts anything": the check comes before every other step, so a run that would have needed no handler, because it adopts an open change or its review is already posted, is handed back too. Why: this is the literal reading, and those steps already read and write at the code host.
- **D4** [gap] TECHNICAL-SPEC §6.4 "What is recorded": the workflow records the new set in an activity on the project's core queue, retried until it succeeds, and only then queues the run again. Why: a worker finds a queue that no stage of the profile names, such as `cap:agent+docker+x`, only through `stage_runs.caps`, so a set that wasn't recorded could leave the run waiting for ever.

## Verification

The history is recorded on a local Temporal dev server that the test starts and stops itself, with one worker for each host. The file from before the change is recorded by the code of `origin/main`.

## Risks and open questions

- #668 changes the same function. Whoever merges second must queue the run again with the 5-minute limit (§6.3: the limit starts again on the new queue) and keep the slot across a hand-back.

## Outcome

Done as planned. A docker stage's run that a worker without `docker` takes is handed back and queued once more with `docker`, for items and mints.

- **Tests:** `internal/workflows/handback_test.go` has #650's steps, the mint, later runs of the stage, stops, and the rules for when a worker hands back. The board, the projection and the worker command have a test each. The reproduction is the branch's second commit, and its two tests fail there.
- **Histories:** `item_docker_hand_back_pre_change.json`, recorded with the workflow code of `origin/main @ 644cc51`, and `item_docker_hand_back.json`. The 0.6.0 corpus replays. The version guard is there because the specs ask for it. Older histories would replay without it too, because no older worker returns a hand-back.
- **Not covered by an automated test:** a workflow that moves from 0.6.0 and is then handed back. `TestFR14AC5_ARunThatIsNotHandedBackReadsNoVersion` covers what it depends on (D1).
- **No changelog entry:** `## 0.7.0` is T9's (#672), whose criteria list this fix.
- **The issue was closed by mistake** when the plan's PR #674 merged, because its description says "fixes" next to the issue number. It was reopened to work on it.
- **Review round 1 (#685):** R1 added tests for a set that can't be recorded: the activity returns the error, and the run is queued again only once its set is recorded (D4). R2: the guide's exception names mints too. Nothing was pushed back.
