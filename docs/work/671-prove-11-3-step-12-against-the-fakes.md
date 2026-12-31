# Work plan: Prove §11.3 step 12 against the fakes and live

**Issue:** [#671](https://github.com/mayusuk/agent-loop/issues/671) (feature)
**Branch:** `issue/671-prove-11-3-step-12-against-the-fakes`
**Base:** `origin/main @ 9b0800b` (checked before branching)
**Status:** Done

## Summary

PRODUCT-SPEC §11.3 step 12 is now proven twice: with fakes on every commit, and live in the release gate on its two repositories. The live step is the last run of tier 4, a minor release needs it, and the gate resets both repositories after it. New tests also run the whole `agent-loop worker` command with two projects.

## Context

- PRODUCT-SPEC §11.3 step 12, FR-15 AC1, AC2, AC6, FR-16 AC2; TECHNICAL-SPEC §14 ("Several projects", tier 4, retries, resets, the merge). 0.7.0 plan T8, #665 D14 (the live step is a run of tier 4).
- The fake scenarios (`internal/workflows/scenario_*_test.go`) run one project in Temporal's test environment. `twoprojects_test.go` runs two, with a script instead of items.
- Until now the parts were tested alone: `liveProjects`, `openAll` and `serve` with a stand-in for Temporal's workers, the slots with scripted admissions, and the hidden work area (#689) from the runner's fields. The tests that run the server and a worker together need a real Temporal server, so CI skips them.
- `internal/releasegate`: tiers and runs (`run.go`), the run's profile (`runconfig.go`), `Merge` and `Tier4Subs` (`merge.go`). `cmd/agent-loop/real_delivery_live_test.go` takes a seed issue to its merge and checks it.

## Approach

- **Fake scenario** (`internal/workflows/scenario_v03_test.go`): two `scen`s, each with its own fake repository, activities, queues and items, in one test environment with the real `DeploymentWorkflow` and one projection. While the first project's implement handler runs, the second project's workflow starts and is paused. The first item merges after one implement run. The second project's ready item isn't touched until the project is resumed, and then it merges too, so the pause is what held it. A second test runs an item of each project with one deployment slot, and then with two.
- **The whole worker** (`cmd/agent-loop/scenario_v03_test.go`): `runWorker` from its flags against an in-process stand-in for Temporal's frontend that hands out activity tasks. It starts with one project, whose stage runs. The second is registered, opened and gets a stage, and is removed again, with the first stage still in the same process. The test reads the Claude settings of both handlers and checks that neither can read the other project's folders.
- **The gate**: `Variant.Second` writes a second profile, for the sandbox, that the deployment config doesn't register. A run with `ResetAfter` is followed by a reset, whatever its result. `TestScenario11_3_Live_Step12` (`cmd/agent-loop/scenario_live_step12_test.go`) reuses the delivery harness and writes what it saw to a file, which becomes the tier's `projects` record and a section of the report.
- `docs/LIVE-SCENARIO.md`, `docs/RELEASING.md` and TECHNICAL-SPEC §14 describe the step.

## Steps

- [x] 1. The fake scenario, and the slots shared by items of two projects
- [x] 2. The whole worker with two projects
- [x] 3. The gate's run `4projects`: the second profile, the reset after it, its record in the report, the merge
- [x] 4. The live test
- [x] 5. Docs and TECHNICAL-SPEC §14
- [x] 6. The live run on both repositories

## Acceptance criteria

- The fake scenario adds the second project while the first has a run in progress, pauses it, and shows the first reach merge while the second stays paused. It runs in CI.
- The live step passes on both repositories, and its report shows that no server or worker was restarted.
- The gate's reset cleans both repositories after the step, also when it failed.
- A gate run that skips the step can't report success for a minor release.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 (#665 D14): the live step is tier 4's fourth and last run, named `projects` (`--tiers 4projects`), with the local runner. `release-gate merge` needs it as it needs `local`, `docker` and `mint`. Why: the step is about projects, not runners, and the local runner is the one whose runs share a disk.
- **D2** [gap] TECHNICAL-SPEC §14: the first project is `agent-loop-e2e-project` with the first seed issue, and the second is `agent-loop-sandbox`. The second project's ready item is filed once the project is paused. Why: the e2e project has code and a `ci` that Claude can work on. An item that was ready earlier could be picked before the pause and use Claude runs that prove nothing.
- **D3** [gap] TECHNICAL-SPEC §14: the live step adds the second project with `agent-loop init --yes` and pauses it with `agent-loop project pause`. Why: these are the owner's commands (FR-15 AC6, FR-10 AC3), so the step also covers that `init` tells the running server.
- **D4** [gap] TECHNICAL-SPEC §14 ("Its report shows that neither the server nor a worker restarted"): the report has the process ID and the start time of the server and the worker, read before the second project is added and after the merge, and the ID of the run that was in progress with its result. The step fails when any of them changed. Why: a process that was replaced has another ID or start time, also when the system reuses the ID.
- **D5** [gap] TECHNICAL-SPEC §14 "Resets": the gate resets both repositories right after the step, before the report is written, also when the step failed. The report lists it as `after tier 4 (<run name>)`, and a failed reset fails the tier. A gate that was stopped (Ctrl-C, a job's time limit) doesn't reset; the next run starts with a reset. Why: the step is the only run that leaves work in both repositories, and nothing runs after it that would clean them.
- **D6** [gap] TECHNICAL-SPEC §14 "Retries": a failed step-12 run is reset and run once more, like the step-10 run. Its item isn't filed a second time within a run. Why: one real Claude run can fail for a reason that a retry clears, and a second item would no longer be the one that was in progress when the project was added.
- **D7** [gap] TECHNICAL-SPEC §14 ("a run in progress"): the gate holds the first project's implement run. Its implement command is a script, also named `agent-loop-claude`, that runs the real handler and then waits for a file that the test writes once the second project is paused, for 15 minutes at most. Why: in the first live run, Claude finished the seed issue in 30 seconds, twice, while adding a project took about 40. A longer issue would cost more quota and still be a race.
- **D8** [gap] TECHNICAL-SPEC §14, §15 (the gate runs on the owner's Mac or in GitHub Actions): until `release-gate.yml` has a job for the new run (#703), the gate passes only on the owner's Mac. A gate in GitHub Actions runs its tiers and then fails at the merge, which names the missing `projects` run, and it posts no status. Why: a minor release needs the step, so the merge must refuse a result without it, and a change to a workflow file needs the owner's approval first (#671).

## Verification

- `$WF verify`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`, and `go vet` of the tests for Linux.
- `scripts/release-gate-bootstrap.sh run --tiers 4projects`: the live step on both repositories.

## Risks and open questions

- Until #703 is done, the gate can't pass in GitHub Actions (D8).

## Outcome

- The fakes run step 12 on every commit: `TestScenario11_3_Step12_SecondProjectAddedAndPausedWhileTheFirstRuns` and `..._ItemsOfBothProjectsShareTheSlots` in `internal/workflows`, and `..._OneWorkerTakesOnAndDropsASecondProject` in `cmd/agent-loop`, which runs the whole worker command and checks that neither project's run can read the other's folders (#689). `heartbeatInterval` became a variable, so that this test can shorten it.
- The gate has the run `4projects`. A minor release needs it, both repositories are reset after it, and the report shows the two processes and the run that was in progress.
- Live, `scripts/release-gate-bootstrap.sh run --tiers 4projects`, 2026-12-31:
  - The first run (commit 932775f) failed, and so did its retry: Claude ended the implement run in 30 seconds, before the worker served the second project. That was a fault of the test, not of agent-loop, and D7 fixes it. Both repositories were reset after the failure.
  - The second run (commit 34976f2) passed on its first attempt, in 5m52s. Item #208 of `agent-loop-e2e-project` merged after one review round, and its run that was in progress ended `done`. `agent-loop-sandbox` was added and paused, and nothing touched its ready item #2360. The server (process 5618) and the worker (process 5683) had the same IDs and start times before and after. The gate reset both repositories after it.
- No product bug was found.
- Review round 1 (PR #702): every finding led to a change, none pushed back. R1: D8 records that the gate can't pass in GitHub Actions until #703 adds the job, and TECHNICAL-SPEC §14 and `docs/RELEASING.md` say so. R2: a test that the command line takes `4projects`. R3: `docs/LIVE-SCENARIO.md` says it in its Actions section too. R4: the first attempt of a retried run keeps its record in the result and the report. The live step wasn't run again: R4 changes only what the gate keeps and prints of an attempt that already failed, which the passing live run didn't have.
- Review round 2 (PR #702): every finding led to a change, none pushed back. R5: `release-gate merge` keeps the retried attempts and the logs of every tier-4 part, the mint run's too. R6: the hold's limit is a parameter of `holdScript`, and a test shows that a run nobody releases ends at it. R7: TECHNICAL-SPEC §14 "Time limits" lists the step-12 run. R8: the note about the missing job follows the paragraph on the jobs in `docs/RELEASING.md`. The live step wasn't run again: the script that holds the run has the same text as in the passing live run.
