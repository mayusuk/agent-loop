# Work plan: Items in progress aren't adopted when a removed project is set up again

**Issue:** [#705](https://github.com/mayusuk/agent-loop/issues/705) (bug)
**Branch:** `issue/705-items-in-progress-aren-t-adopted-when-a`
**Base:** `origin/main @ daa75f7` (checked before branching)
**Status:** Draft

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

- [ ] 1. A test that fails because of the bug: a fresh project with a claimed item and no workflow.
- [ ] 2. Ports, adapters, conformance cases C29 and C30, INTEGRATION-SPEC.
- [ ] 3. Core: read the claim, restore the hold, finish a merged item.
- [ ] 4. Workflows: take up claimed items; the three cases from #704's design and the handler of the lost run.
- [ ] 5. Plans and proposals of a removed project.
- [ ] 6. Dry run, TECHNICAL-SPEC, guide and changelog.
- [ ] 7. Live test on a Temporal dev server of its own: remove, set up again, and a running item that refuses the start.

## Acceptance criteria

- FR-12 AC1: after `project remove` and `init`, every item the loop had claimed gets a run, without a label change by the owner.
- FR-12 AC2: it continues from its last completed stage; nothing is implemented, reviewed, merged or filed twice.
- An `in-progress` label without a standing claim of this project by the loop's identity starts nothing.
- A paused, aborted, blocked or escalated item starts no run.
- No item gets a second workflow while one runs.
- The 0.5.0 and 0.6.0 histories replay.

## Decisions

None yet.

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- The live tests, on Temporal dev servers that the tests start.

## Risks and open questions

None for the owner.

## Outcome

_Filled in before shipping._
