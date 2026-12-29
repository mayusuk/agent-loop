# Work plan: One worker serves every project

**Issue:** [#668](https://github.com/mayusuk/agent-loop/issues/668) (feature)
**Branch:** `issue/668-one-worker-serves-every-project`
**Base:** `origin/main @ 644cc51` (checked before branching)
**Status:** In progress

## Summary

One worker process serves every registered project: each project gets its own profile, tokens, adapters, workspace, activities and queues, and a project that can't be opened is skipped while the others run. The board names the hosts that couldn't load a project and why, and an item waits for a host that serves its project. A run that no worker takes gives its slot back after 5 minutes. `server start` and `worker` no longer refuse a second project. This also closes #680 and #683.

## Context

- Issue #668, T4 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md` (its D3, D4; cited here as plan D3, plan D4), and the owner's comments on it: the slot rule (#675 D17), the board's rows (#675 D3), R19 of #677, and bugs #680 and #683.
- The specs already have the behaviour (#676): PRODUCT-SPEC FR-11, FR-14 to FR-16, D54; TECHNICAL-SPEC §6.3 "A run that no worker takes", §6.4, §10 "A project that isn't loaded", §11, §13. R19 is the one point they leave open.
- Before this change `runWorker` (`cmd/agent-loop/worker.go`) opens the one project that `onlyProject` allows. Activities are named by method, so one Temporal worker can register one project's activities only. The project queues of #666 (`project/<name>/...`) are what makes a worker per project possible.
- `SetCurrentVersion` refuses a build whose workers don't poll every queue of the old build that has work (#680), and with several projects a queue of a project that no worker can load is normal.
- Not here: loading and dropping projects live, the retry of a skipped project and the settings hash (#669), two projects on one repository (#670), the hand-back of a run whose host has no Docker (#650, worked at the same time), the full docs for several projects (#672).

## Approach

- **`cmd/agent-loop`**: `workerprojects.go` opens each project on its own: profile, Keychain trust, GitHub App store, tokens, adapters, workspace, activities. The process shares the projection, the secret backend, the redactor, the runners with the Docker lock and sweep, the notifier and the Temporal client. Each project has its own Temporal workers with `ServeOnly` of that project, its own `queueSet` and its own added queues. A project that fails is printed, skipped, and recorded with every heartbeat.
- **`internal/projection`**: `hosts.projects`, a JSON object per host: when it last served each project, or when and why it couldn't load it.
- **`internal/api`**: a capable host is a healthy one that covers the capabilities and serves the project. The project line names each host that couldn't load it, and says when no healthy host has.
- **`internal/workflows`**: one small file, `untaken.go`, holds the slot of a run from the grant until `RunStage` ends, and the 5-minute limit on the activities scheduled while it is held. It has its own version guard, apart from #650's.
- **`internal/secrets`, `serverstart.go`**: the two bugs.

## Steps

- [x] 1. #683: a reference that doesn't parse isn't quoted.
- [x] 2. #680: `server start` makes the new build current while a queue of the old one has work and no worker.
- [x] 3. Projection: the hosts table records which projects a host serves and why it couldn't load others.
- [x] 4. Board: a capable host serves the project, and the project line names the hosts that couldn't load it.
- [ ] 5. Worker: each project opened on its own, tested for isolation first, and the one-project limit removed.
- [ ] 6. Workflows: the slot of a run ends with `RunStage`, and a run that no worker takes gives it back.
- [ ] 7. Two projects at once: limits, pauses and slots, and the new history.
- [ ] 8. Specs (R19) and user docs.

## Acceptance criteria

- Two projects on one worker each run a stage at the same time with their own repository, tokens and secrets, and neither project's token appears in the other's run or log.
- With one project's GitHub key missing, the other project's items run to merge, and the board names the host and the reason. That project's stages wait and use no attempt.
- The board's capable-host wait shows for a project that no healthy host serves, even when a host has the capabilities.
- Pausing one project, reaching its daily limit or its provider limit leaves the other working (FR-15 AC2).
- The deployment's `agent_runs` limit holds across both projects, and both get slots.
- An older projection database gains the new column and keeps its rows.
- From #675 D17: a slot is released as soon as `RunStage` ends, and a run that no worker takes within 5 minutes gives it back, with a version guard and a recorded history.
- From #680: `server start` of a new build succeeds while a queue of the old build has waiting work and no worker, and that work runs once a worker of the new build polls the queue.
- From #683: no error of `ParseRef` holds the value.
- The 0.5.0 and 0.6.0 histories still replay.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.3 "Upgrades": `server start` makes its build current also while a queue of the old build has work and no worker of the new build. Why: with several projects a queue without a worker is normal (FR-15 AC5), and Temporal's refusal would keep every project down (#680). The work waits on its queue and runs once a worker of the new build polls it.
- **D2** [gap] TECHNICAL-SPEC §10 `hosts`: `projects` holds `served` and `failed`, each in Unix nanoseconds, and the `reason` of the failure for each project. A heartbeat writes only the projects it knows of and keeps the others. An unreadable value counts as empty, is logged once, and the next heartbeat rewrites it. Why: the spec gives the content and not the form; the builds of a host work the same way (#529 D9, #596 D4). #669 can add the settings hash to an entry.
- **D3** [ambiguity] TECHNICAL-SPEC §10 "A project that isn't loaded": a host's reason shows for a minute after it was recorded, also when a worker under the same name serves the project by then. Why: two workers can share a name, and the record can't tell a second worker from one that was restarted. The project isn't said to have no host in that time.
- **D4** [gap] TECHNICAL-SPEC §10, §11: the board's reply carries the hosts' reasons as `ProjectBoard.hosts_not_loaded` (host and reason, by host name) and `no_host` when no healthy host serves the project. Why: the spec gives the text of the project line, not the reply.

## Verification

- `wf.py verify --plan`, and `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- On Temporal dev servers that the tests start: the #680 case with two projects, one of which no worker can load, and the upgrade from 0.6.0 (`AGENT_LOOP_UPGRADE_FROM=0.6.0`).

## Risks and open questions

- #650 changes the stage run path at the same time. The slot code stays in its own file so that whoever merges second has a small conflict.

## Outcome

_Filled in before shipping._
