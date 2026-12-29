# Work plan: Specs: several projects, live add and remove, and the Docker hand-back

**Issue:** [#665](https://github.com/mayusuk/agent-loop/issues/665) (feature)
**Branch:** `issue/665-specs-several-projects-live-add-and`
**Base:** `origin/main @ 5d444e5` (checked before branching)
**Status:** Done

## Summary

Records the 0.7.0 plan's decisions D1 to D12 in the three specs, before the code: several projects on one server and one set of workers, projects added and removed while they run, and a run that needs Docker handed back instead of failing (#650). Docs only. It folds every decision of the plan's spec follow-up. Closes #673.

## Context

- The plan is `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md` (PR #674, tracking #664). The owner approved D1 to D12 on 2026-12-29, with rulings on the three conflicts (D6, D7, D11). "0.7.0 plan Dn" in the specs means those. "#665 Dn" means the decisions below: details the plan left open, settled so that T2 to T8 agree on them. Each is already in the spec section it cites.
- Tasks T2 to T8 name their tests after acceptance criteria, so new behaviour gets new AC IDs. No existing ID changes.
- Checked in the code: `DeploymentWorkflow` schedules no activity, and the Go SDK's replay compares an activity's ID and type but not its queue, so new queue names need no version guard.

## Approach

- **PRODUCT-SPEC:** FR-15 AC1 and AC2 reworded, and new AC4 (own queues), AC5 (skipped projects), AC6 (live add and remove), AC7 (one repository per project) and AC8 (commands and notifications name the project). FR-14 AC2 loses the case accepted for #650, and new AC5 is the hand-back. FR-11 AC1 and AC4, FR-1 AC5, §11.3 step 12, §12, and decision D54.
- **TECHNICAL-SPEC:** §3, §6.1 to §6.5, §7.2 (Keychain trust, sweep), §7.3 (redactor), §10, §11, §12, §13, §14, §15.
- **INTEGRATION-SPEC:** §9.1 (when secrets are read) and §12.2 (steps 1, 3 and 9).
- The user docs and code comments that these decisions make untrue describe 0.6.0. T2 to T9 change them.

## Steps

- [x] PRODUCT-SPEC
- [x] TECHNICAL-SPEC
- [x] INTEGRATION-SPEC
- [x] Search all three for statements the decisions make untrue

## Acceptance criteria

- Every decision D1 to D12 is in the spec section it cites, with a reference to the plan.
- No spec text still says that a deployment runs one project, that adding or removing a project needs a restart, or that the #650 failure is accepted.
- New acceptance criteria have IDs that T2 to T8 can name their tests after.
- `sh scripts/validate-plans.sh` and the doc tests pass.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.4 (plan D2): the server records the owner of the shared 0.6.0 queues right after it has checked for unregistered projects, so before its workflow worker starts. It writes the record once: the one project whose workflow runs, or none. When several run, which only a lost projection can cause, it records none and warns. A worker looks for the record on every heartbeat until there is one. Why: a new 0.7.0 deployment also has a first start, and a worker can start before the server.
- **D2** [gap] TECHNICAL-SPEC §10 (plan D4): the `hosts` table's new column keeps, per project, when a worker under the name last served it, and when one last couldn't load it and why, as `build_id` does per build. A row with no value serves no project. Why: two workers can share a name, and a 0.6.0 worker takes nothing from the new queues.
- **D3** [gap] FR-14 AC2, TECHNICAL-SPEC §6.4: when the hosts with the capabilities don't serve the project, the stage shows the same `capable_host <capabilities>` wait. The project line says which host couldn't load the project and why, and `no healthy host has loaded the project` when that is so. The slot wait still comes first. Why: a second reason code would say less than that line, and without a host an item's next run isn't even recorded, so only the project's line can always say why (review R13).
- **D4** [gap] TECHNICAL-SPEC §10 (plan D4): the board's texts are `not loaded: <error>` and `not loaded on host <host>: <reason>`, after the project's config and among its waits. Only healthy hosts are named. Why: a stopped host's reason may be out of date.
- **D5** [gap] TECHNICAL-SPEC §11 (plan D6): a reload that drops a project whose workflows still run stops none of them. It says so and names `agent-loop project remove`. Why: stopping a workflow loses its item's state for good, which is for the command that lists the workflows and asks first. The next `server start` refuses to start until they are stopped. The project's runs in progress do end, by D18.
- **D6** [gap] TECHNICAL-SPEC §11 (plan D6): a reload that is refused changes nothing: a loaded project keeps its config and a skipped one stays skipped. A loaded project whose workflow isn't running is still refused (#525 D3). Why: plan D6 changes only new, skipped and removed projects.
- **D7** [gap] FR-15 AC6: a running server or worker whose last project is removed keeps running and waits for a new one. Why: exit 1 with no project (plan D4) is about the start, and stopping would make the next `init` need a restart.
- **D8** [gap] TECHNICAL-SPEC §13 (plan D6, D9): when a loaded project's entry names another profile path, `project reload` reads the new one, and a worker keeps its profile until it restarts. Why: that is how a changed worker setting behaves.
- **D9** [ambiguity] INTEGRATION-SPEC §12.2 (plan D8): `init` asks the owner before it asks the server to load the project, as before every step, and `--yes` accepts. `--check` never calls the server. Read from §12.2's rule that every step asks first.
- **D10** [gap] INTEGRATION-SPEC §12.2 (plan D10): `init` compares the repository in step 1, before it creates the GitHub Apps. A registered project whose profile can't be read isn't compared, there or anywhere else. Why: T7 asks for the refusal before anything is written, and an unreadable profile names no repository.
- **D11** [gap] TECHNICAL-SPEC §6.4 (plan D11): a run that is handed back keeps its run ID and its agent-run slot, records no host, and its time limit starts when the next worker takes it. An environment check is never handed back, because it always requires `docker`. Why: no work was done, and the board must show the run as waiting.
- **D12** [gap] TECHNICAL-SPEC §7.2 (plan D4): a stale Keychain item skips the projects that use it. A stale gateway token still stops the server, and a locked keychain stops the server and the worker at their start. Once they run, a locked keychain only keeps the project they try skipped. Why: those two aren't one project's, and a retry must not end the other projects' runs (review R2).
- **D13** [gap] INTEGRATION-SPEC §9.1 (plan D9): a process reads a project's secrets once each time it loads the project, not once in its life. Why: otherwise a skipped project would be tried again with the bad key kept in memory.
- **D14** [gap] TECHNICAL-SPEC §14 (plan T8): the live run of §11.3 step 12 is a run of tier 4. Why: it uses real Claude runs, and a minor release needs tier 4 but not tier 3.
- **D15** [gap] FR-15 AC8 (plan T7): the rules for ambiguous commands and for notifications have their own criterion. Why: plan T7 needs them, and none of D1 to D12 states them.
- **D16** [gap] TECHNICAL-SPEC §6.4 (plan D9): a running worker opens a new entry once the project's workflow runs, so once a server has loaded the project, and not as soon as it sees the entry. Why: `init` registers the project in step 3 and the owner can change the profile up to step 9. A worker that opened it before would keep the old settings until a restart, against FR-15 AC6 (review R1).
- **D17** [gap] FR-14 AC2, FR-15 AC2, FR-16 AC2, TECHNICAL-SPEC §6.3 (plan D1, D4): AC2 of FR-15 now says that the deployment's agent-run slots are the one limit projects share. A run's slot is released when its `RunStage` activity ends, unless the run was handed back. A granted run that no worker takes within 5 minutes gives its slot back, waits for a host without one, and then asks again. Why: with a queue per project those activities can wait without limit, so a broken project would keep slots the others need. Temporal decides whether a worker took the run, so nothing has to watch the hosts and a taken run is never stopped. A project can still delay another for up to 5 minutes at a time. Replaces round 1's rule, in which the server signalled the workflow and queued runs were withdrawn (review R3, R11, R13, R16, R17).
- **D18** [gap] TECHNICAL-SPEC §6.4, §6.5 (plan T6): a run that a worker ends because the owner deleted the project's entry by hand counts as a crash, like a run of a worker that stopped: no attempt, and one of 3 crash reruns. Why: it needs no new rule, and the handler may have done work, so it isn't a hand-back (review R5).
- **D19** [gap] TECHNICAL-SPEC §6.4, §13 (plan D9): `init` and `project remove` replace the deployment config with a rename, and a worker reads the config a second time, 1 second later, before it closes a project. Why: a running worker now reads the file at any moment, and a half-written one can load with no projects. The second read stays in the same heartbeat, so plan D7's "at their next heartbeat" holds (review R6).
- **D20** [gap] FR-14 AC5, TECHNICAL-SPEC §6.4 (plan D11): the stage request tells the worker whether its workflow can take a hand-back. A run that 0.6.0 queued before the upgrade, or one of a workflow that stays on 0.6.0, can't say so, and fails as it does in 0.6.0. Why: neither the queued input nor the code of 0.6.0 can be changed, and that code would count the new result as a lost worker (review R7, R14).
- **D21** [gap] TECHNICAL-SPEC §11, INTEGRATION-SPEC §12.2 (plan D7, D8): when a server answers but refuses or fails the last call of `init` or `project remove`, the command prints why, says what is already done, names `agent-loop project reload <name>`, and exits 1. With no server, or when `project remove` meets a server that doesn't know the project, it exits 0. Why: the owner asked for a project to be added or removed, and the running server hasn't done it. A project it doesn't know is already gone from it (review R8, R12).
- **D22** [gap] TECHNICAL-SPEC §6.4, §10, §11 (plan D9): a worker records a hash of the worker settings it opened a project with, and `project reload` names each healthy host whose settings differ from the profile it reads. Why: a worker tries a skipped project again as soon as its profile changes, so it can open one that is only half fixed. Rejected: letting a worker open a project only after the server has loaded it, because plan D5 and D9 let a worker load one that the server skipped (review R15).

## Verification

`wf.py verify --plan`, and a search of the three specs for the statements in the second criterion.

## Risks and open questions

None for the owner. T2 confirms on the recorded histories that new queue names replay.

## Outcome

Done as in Approach. Every decision of #673 is in the sections it cites, so this closes #673.

- The search left only history: the v0.1 rows of PRODUCT-SPEC §12 and TECHNICAL-SPEC §15, and §6.4's text on what 0.6.0 did.
- TECHNICAL-SPEC §15's list of numbered releases had no 0.6.0, so it got a line with 0.7.0's.
- Review round 1 (R1 to R10): all ten led to changes, with D16 to D21 new and D5 and D12 reworded. None was pushed back on. New work for the later tasks: when a worker opens a new project (R1, T6), the slots of a project that no host serves (R3, T4), and the rename of the deployment config (R6, T6).
- Review round 2 (R11 to R17): all seven led to changes. D17 has a simpler rule that settles R11, R13, R16 and R17, D22 is new, and D3, D20 and D21 are updated. In round 1's note above, T4's work on slots is now a time limit on the queue (R3).
- These still describe 0.6.0 and are for the later tasks. Code: `onlyProject` in `wire.go` (T4), the `CoreQueue` comment in `internal/workflows/wire.go` (T2), the comments in `reload.go` and the last line that `projectremove.go` prints (T6). User docs, for T9: "Where it stands today" in `README.md`, and the guide's notes on `project remove` and on #650.
