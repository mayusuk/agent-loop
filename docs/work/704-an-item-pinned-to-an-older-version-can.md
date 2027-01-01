# Work plan: An item pinned to an older version can't be finished by a worker of that version, nor aborted

**Issue:** [#704](https://github.com/mayusuk/agent-loop/issues/704) (bug)
**Branch:** `issue/704-an-item-pinned-to-an-older-version-can`
**Base:** `origin/main @ daa75f7` (checked before branching)
**Status:** In progress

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
- **The command** (`internal/api/restart.go`, `cmd/agent-loop/restart.go`): `Restart` on the local API. It reads the workflow's latest run from Temporal, refuses unless that run is recorded as stuck, terminates that run by its run ID, and signals the project. `ItemCommand` abort on a stuck item does the same with the abort in the signal; pause, resume, `plan abandon` and `mint` on a stuck workflow are refused and name the command. A run that is already ended and was stuck goes straight to the signal, so a repeat finishes a command that stopped halfway.
- **The project** (`internal/workflows/restart.go`): a new signal `restart`, handled in the main loop, so it never runs beside a supervisor pass.
  - *Item*: #705's step starts the missing run. The start comes first: Temporal refuses it while a run exists, and only a successful one frees what the old run held. So nothing is freed from a newer run. An abort reaches the new run in its input. An item whose claim no longer stands gives back its WIP and slots.
  - *Mint*: matched by run ID. It frees the minter and the slot and keeps the last mint's plan. The next `agent-loop mint` is refused for the heartbeat timeout, and then while a plan proposal is open that the project doesn't know.
  - *Plan*: #705's `UnfinishedPlans` and `startPlan` start the workflow again from the plans table and the project's copy, after the heartbeat timeout.
- **Messages and docs:** the refusal and its notification, PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.1 to §6.4 and §11, `docs/GETTING-STARTED.md` §6, §8 and §9.
- `project remove` frees the slots that a project holds from the deployment, since the project's workflow is gone. Here the project runs and gives its slots back itself, so there is no step to share.

## Steps

- [ ] 1. Tests that fail because of the bug, and the fix, for the build wait on the board and in `host check`.
- [ ] 2. The refusal's text and notification.
- [ ] 3. The API call and the command, `item abort` on a stuck item, and the other commands that a stuck workflow would leave waiting.
- [ ] 4. The project's side for a mint, with the guard for a proposal that is already open.
- [ ] 5. Specs and guide.
- [ ] 6. After #710: merge `origin/main`; the project's side for items and plans.
- [ ] 7. After #710: a live test on a Temporal dev server of its own with two projects and two builds.

## Acceptance criteria

- FR-12 AC5: an owner can get one stuck item, mint or plan going again, or end an item, without removing the project.
- A workflow that isn't recorded as unable to move is refused and keeps running.
- Nothing is pushed, reviewed, merged or filed twice, and a plan's issues aren't created twice.
- A command that fails halfway is completed by running it again.
- The server's message, the notification, the board, `host check`, the guide and both specs say the same.
- It works for a workflow stuck since 0.5.0 or 0.6.0, and touches only its own project.
- The 0.5.0 and 0.6.0 histories replay.

## Decisions

None.

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- The `TestLive…` tests of `cmd/agent-loop` and `internal/workflows` with `AGENT_LOOP_LIVE=1`, on Temporal dev servers of their own.

## Risks and open questions

None for the owner.

## Outcome

_Filled in before shipping._
