# Work plan: Prove scenario §11.2 end to end

**Issue:** [#165](https://github.com/mayusuk/agent-loop/issues/165) (feature)
**Branch:** `issue/165-prove-scenario-11-2-end-to-end`
**Base:** `origin/main @ 44f5a92` (checked before branching)
**Status:** Done

## Summary

Proves PRODUCT-SPEC §11.2 steps 10 and 11 end to end on the fake adapters (same harness and suite as §11.1), adds the live step 11, and updates GETTING-STARTED and TECHNICAL-SPEC §15 to the shipped v0.2. Fixes `project validate` still rejecting `runner = "docker"`.

## Context

T12 of the v0.2 plan. Builds on mint (#158), materialise (#159, #160), deployment slots (#161), hosts (#162), the Docker runner (#164) and provider-limit waits (#178). The Temporal test environment does not route by task queue, so step 11 models two hosts inside the RunStage mock by the queue the activity was scheduled on.

## Approach

`internal/workflows/scenario_v02_test.go`: `mintScenario` (scenario harness plus the minter and a per-stage fallback handler for items materialise creates), step 10 and step 11 tests. `scenario_harness_test.go`: `fallback` handlers. `cmd/agent-loop/scenario_live_test.go`: `TestScenario11_2_Live` (step 10 skipped with a message, step 11 live with a second worker). `cmd/agent-loop/validate.go`: accept the docker runner. Docs: GETTING-STARTED, LIVE-SCENARIO, TECHNICAL-SPEC §15.

## Steps

- [x] Scenario harness fallback and step 10 test
- [x] Step 11 test
- [x] Live harness step 11, step 10 skipped
- [x] Fix validate for docker
- [x] Docs

## Acceptance criteria

- §11.2 step 10 on the fakes: mint while E is escalated, no items before the owner merges, a worker kill during materialise with no duplicate, an invalid second plan creating nothing and escalating, an owner-merged fix restarting materialise with the items created once.
- Step 11: review runs only on the host with x; while it is down the stage waits and the board shows why.
- §11.1 steps 1 to 9 still pass in the same suite.
- GETTING-STARTED and TECHNICAL-SPEC §15 describe the shipped v0.2.

## Decisions

- **D1** [gap] FR-1 AC2, TECHNICAL-SPEC §7.2: `project validate` accepts `runner = "docker"` (it reported `runner_unsupported`, a leftover from v0.1), and does not look up a docker stage's command on the host, since it lives in the image. Owner: FR-1 AC2 applies to docker stages too. So validate checks the Docker daemon answers (`docker version`): if not, the error `docker_unreachable`, as for an unreachable host handler command. It also checks the stage's image is local (`docker image inspect`): if not, the warning `image_not_local`, saying the first run pulls it. Why: #164 shipped the runner and the worker uses it; the base image has `agent-loop-claude` though the host may not.
- **D2** [gap] FR-11 AC1, FR-14 AC2: the fake step 11 shows "the board shows why" as the board row having the queued review stage and no host while no healthy host has x. The wait-reason text `capable_host agent,x` is built in `internal/api` (tested there, and asserted by the live step 11), which `internal/workflows` tests can't import. Why: import cycle.
- **D3** [gap] PRODUCT-SPEC §11.2 step 10: the "owner edits the task list by hand" is the owner pushing an invalid `tasks.yaml` to the proposal's branch before merging it; the fix is a separate merged change. Why: the spec doesn't say how the edit is made.
- **D4** [gap] §11.2 step 10 live: skipped with a message, since the starter handler's `mint` reports "not supported" (issue text).
- **D6** [gap] FR-17 AC3, §11.2 step 10: the worker kill in the fake step 10 is a tracker wrapper that returns a non-transient error after the first loop-created item was written, so the activity dies with some items made (the adapter's own retry would absorb a transient one). The retry creates only the rest.
- **D5** [open] FR-11 AC1: the board row's state can briefly still read `implementing` while the review's run is queued, because the decision record and the run start are separate writes. Not asserted.

## Verification

`go test -race -count=10 -run TestScenario11 ./internal/workflows/`; the standard checks; `GOOS=linux go build ./...`; `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

The live step 11 can't run in CI and was not run against a real repository.

## Outcome

Both §11.2 steps pass on the fakes with the §11.1 steps in one suite, stable over repeated runs. One bug found and fixed: `project validate` rejected docker stages (D1). No replay-affecting change. Live step 11 added, unrun.

Review round 1: R1 (assert E's state is escalated), R2 (docker validate checks, D1 amended), R3 (exit code and summary), R4 (kill part-way, D6), R5 (comment) and R6 (the §11.1 live run refuses the §11.2 profile) all changed code or tests. No pushbacks.
