# Plan: Release 0.7.0: several projects on one deployment

**Status:** Issues created
**Base:** `origin/main @ 5d444e5`
**Tracking issue:** #664

## Goal

One server and one set of workers run several repositories, for example agent-loop and Focus, each with its own profile, limits, identities and queues (PRODUCT-SPEC FR-15 AC1). Pausing, breaking or exhausting one project doesn't affect the others (FR-15 AC2). A project is added or removed while the server and the workers run, with no restart. The release also fixes #650, so a run that needs Docker never fails on a host without it. It passes PRODUCT-SPEC §11.3 step 12.

## Context

Much of the state is already kept per project: workflow IDs and so run IDs (`item/<project>/<n>#...`), projection rows, pauses, the daily limit, provider-limit holds, project agent-run slots, and the GitHub Apps' secrets (`github-app/<project>/<identity>`). `DeploymentWorkflow` already shares the deployment's agent-run slots between projects (TECHNICAL-SPEC §6.3 "Deployment slots"). Since 0.5.0 every activity names its project in a header, and a worker refuses another project's work (§6.1 "Project scoping", #477).

What stands in the way:

- `onlyProject` (`cmd/agent-loop/wire.go`) refuses a second project. `server start`, `worker` and `stagesChanged` (`itemqueues.go`) call it.
- Every project's activities go to the same task queues: `core` for adapter work and `cap:<set>` for stages (`internal/workflows/wire.go`). A worker that serves only one project would take another's activities there and refuse them with a non-retryable error.
- `worker` builds one set of adapters, tokens and activities, and `server start` one `ProjectConfig`, one reloader and one board entry.
- The project list is read once, at start (#525 D1). `project reload` refuses any project but the one the server runs, and `project remove` ends by asking for a restart (#477 D8).

Sources read: PRODUCT-SPEC FR-11, FR-14, FR-15, FR-16, §11.3, §12; TECHNICAL-SPEC §6.1 to §6.4, §10, §11, §13 to §15; INTEGRATION-SPEC §9.1, §12.2; `docs/GETTING-STARTED.md`; `docs/RELEASING.md`; `cmd/agent-loop` (`wire.go`, `serverstart.go`, `worker.go`, `itemqueues.go`, `reload.go`, `project.go`, `projectremove.go`, `init.go`); `internal/workflows` (`wire.go`, `scope.go`, `slots.go`, `deployment.go`, `verify.go`); `internal/api/service.go`; `internal/profile/deployment.go`; the open issues (#138, #578, #650, #658).

## Approach

**A queue per project.** Activities move from the shared queues to queues that name their project (D1). A Temporal worker on such a queue registers only that project's activities and refuses any other project's, as today. So no routing is needed inside a worker, and a host that couldn't load a project never takes its work: the work waits. Workflows stay on `core`, which only the server polls for workflow tasks.

**One worker process, several projects.** `worker` opens each registered project separately: profile, secrets, tokens, adapters, activities and queues. The projection, the redactor, the runners and the docker instance lock are shared by the process. A project that can't be opened is skipped with its reason, recorded with the host's heartbeat, and tried again later.

**One server, several projects.** `server start` loads every project, skips a broken one, starts or signals each project's workflow, and serves them all on the board.

**Adding and removing live.** `project reload <name>` reads the deployment config's entry again. A new entry is loaded and started, a skipped one is tried again, and one that is gone is dropped. `init` and `project remove` make that call themselves when a server answers. Workers need no call: they read the project list on every heartbeat (15 s).

**#650.** A worker whose profile gives a stage the docker runner, but which has no `docker` capability, hands the run back. The workflow queues the same run again with `docker` added.

**Upgrading from 0.6.0.** 0.6.0 ran one project, so any work left on the shared queues belongs to it. The 0.7.0 server records which project that was, and workers keep polling the shared queues for that project only (D2).

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.4, FR-15 AC1: each project's activities run on its own task queues, `project/<name>/core` and `project/<name>/cap:<set>`. Workflows stay on `core`. Why: a host that can't load a project must not take its work and fail it, and a new project's work must wait until a worker has loaded it. Owner decision 2026-12-29.
- **D2** [gap] TECHNICAL-SPEC §6.3 "Upgrades", §6.4: on its first start, before it starts any workflow, the 0.7.0 server records in the projection the one project whose `project/<name>` workflow already runs as the owner of the shared 0.6.0 queues. Workers of 0.7.x poll `core` and the `cap:` queues with that project's activities only. 0.8.0 drops this. Why: an activity scheduled by 0.6.0 stays on its queue, and upgrades go through each minor release.
- **D3** [gap] TECHNICAL-SPEC §3, §11: one `worker` process serves every registered project, and one Docker instance lock, sweep and redactor serve the process. Owner decision 2026-12-29.
- **D4** [gap] FR-15 AC2: a project whose profile, secrets or adapters can't be loaded is skipped by the server or the worker, and the others run. The board's project line shows the server's error, and each host that couldn't load the project with its reason. `server start` and `worker` exit 1 only when no project loads. Owner decision 2026-12-29.
- **D5** [gap] FR-15 AC2: the server leaves a skipped project's running workflow alone. It keeps its last config, and its activities wait until a worker can load the project. Why: stopping it would lose the state of its items.
- **D6** [conflict] TECHNICAL-SPEC §11 "Project reload" (#525 D1, D3): the server read the project list only at start, and a reload never started a project workflow. Now `project reload <name>` reads the project's entry in the deployment config again: it starts a new or skipped project and drops one whose entry is gone. The other deployment settings still change on a restart. Owner: 2026-12-29, adding a project must not need a server or worker restart.
- **D7** [conflict] TECHNICAL-SPEC §11 "Project remove" (#477 D8): it ended by asking to restart the server and every worker. Now it tells the running server through D6, and workers stop polling the project's queues at their next heartbeat. Owner: 2026-12-29, projects are added and removed live.
- **D8** [gap] INTEGRATION-SPEC §12.2: at its last step, when validation has no error, `init` asks a running server to load the project (D6). When none answers, it says to start the server, as today. Why: the labels and push rules must exist before the first poll.
- **D9** [gap] TECHNICAL-SPEC §6.4: a worker reads the deployment config's `[projects]` on every heartbeat and opens a new entry. It tries a skipped project again when its profile or the deployment config changes on disk, and otherwise every 5 minutes. A config that can't be read changes nothing and is logged once. Why: retrying a bad key every 15 s would call GitHub and the Keychain for nothing.
- **D10** [gap] FR-15 AC1: two projects can't share a repository, as tracker or code host, compared without case. `init` refuses to register the second, `project reload` refuses it, and `server start` and `worker` exit 1 naming both. A running worker logs it and doesn't open the second. Why: they would fight over the same labels and branches. Owner decision 2026-12-29.
- **D11** [conflict] FR-14 AC2, TECHNICAL-SPEC §6.4 (#640 D11): the specs accept that a host without Docker can take and fail an older item's stage that moved to Docker. Now the worker hands the run back without using an attempt, a crash rerun or a second daily-limit unit, and the workflow queues it again with `docker` added. Owner: 2026-12-29, #650 is fixed in 0.7.0.
- **D12** [gap] PRODUCT-SPEC §12, TECHNICAL-SPEC §15: 0.7.0 delivers FR-15 AC1 and AC2 and passes §11.3 step 12. It isn't the v0.3 milestone, whose steps 13 and 14 are proposed for 0.8.0.

## Out of scope

- The rest of the v0.3 milestone: remote server, Postgres, API authentication, `notify-agent` and host bootstrap (proposed for 0.8.0).
- Applying a loaded project's changed worker settings (TECHNICAL-SPEC §13, "Takes effect") without a worker restart. Only adding and removing projects is live.
- Sharing a provider-limit hold between projects that use the same AI account. Each project finds the limit itself, as FR-16 AC5 says.
- Limiting a worker to some of the registered projects.
- Two projects on one repository (D10).
- Apple Developer ID signing (#138) and the Homebrew cask move (#578).

## Risks and open questions

- T2 changes the queue of activities in running workflows. If the recorded 0.6.0 histories don't replay with the new names, the change goes behind `workflow.GetVersion`, and running workflows keep the shared queues until they end.
- An item, mint or plan that can't be moved from 0.6.0 gets no further by itself, and a 0.6.0 worker can't help, because no worker runs workflows. #704 adds `agent-loop restart <workflow>` for it (PRODUCT-SPEC D55).
- More queues mean more long polls. T4 measures the pollers of a worker with several projects and caps them per queue if needed.
- On macOS the Keychain trusts one signed build. A running worker of another build can't read a new project's keys, so it skips the project and says to run `agent-loop sign`.
- The live test in T8 uses real Claude runs on two repositories, so it adds time and usage to the release gate.

## Tasks

### T1: Specs: several projects, live add and remove, and the Docker hand-back (#665)
Docs only. Record D1 to D12. PRODUCT-SPEC: FR-15 (own queues, skipped projects, live add and remove, one repository per project), FR-14 AC2 (remove the case accepted for #650), FR-11 AC1 and AC4 (what the board shows for a project that a server or host couldn't load), §11.3 step 12, §12, and the decision list. TECHNICAL-SPEC: §3, §6.1 "Project scoping", §6.3 "Upgrades", §6.4 (queue names, queues of items in progress, the hosts table, the hand-back), §10, §11 (`board`, `server start`, `worker`, `project reload`, `project remove`), §13, §14 and §15. INTEGRATION-SPEC: §12.2.

**Depends on:** —

**Acceptance criteria:**
- Every decision D1 to D12 is in the spec section it cites, with a reference to this plan.
- No spec text still says that a deployment runs one project, that adding or removing a project needs a restart, or that the #650 failure is accepted.
- New acceptance criteria have IDs that T2 to T8 can name their tests after.
- `sh scripts/validate-plans.sh` and the doc tests pass.

### T2: Give each project its own activity queues (#666)
In `internal/workflows`: name the queues in `wire.go` as D1 says and use them wherever an activity is scheduled (`coreOpts` in `item.go`, `coreCtx` in `project.go`, the mint and materialise workflows, `stageOptions`, `verify.go`). `WorkerQueues` and `ItemQueues` return the project's queue names. Workflows and child workflows stay on `CoreQueue`. Implement D2: the projection record, written by `server start` before it starts any workflow, and the worker's polling of the shared queues for that project. The one-project limit stays.

**Depends on:** T1

**Acceptance criteria:**
- A test schedules every activity kind (project, item, stage, environment check, mint, materialise) and finds each on its project's queue.
- The 0.5.0 and 0.6.0 corpora in `internal/workflows/testdata/histories/` replay. If they need a `workflow.GetVersion` guard, a history recorded before the change is added and replays too.
- An activity that 0.6.0 scheduled on `core` or `cap:agent` before the upgrade is run by a 0.7.0 worker for its own project, and never for another.
- A run waiting on a capability set that the profile no longer has is still picked up (the #639 tests pass on the new names).
- `TestLiveTemporal_Upgrade` passes from 0.6.0 with a run queued before the upgrade.

### T3: The server loads, starts and shows every project (#667)
In `cmd/agent-loop/serverstart.go`, `reload.go` and `internal/api/service.go`: replace the single name, profile, config and reloader with one per project. Load each profile separately, so one project's error doesn't stop the others (D4), check the Keychain trust per project, and leave a skipped project's workflow running (D5). `Service` holds its projects behind a lock, so that T6 can change them. The board's project line shows why a project isn't loaded. `project reload` works for every loaded project. `server start` keeps refusing a second project until T4 lifts the limit, so tests call the code below that check.

**Depends on:** T1

**Acceptance criteria:**
- With two valid profiles, both project workflows get their own config, and the board lists both.
- With one invalid profile, the other project starts, the board shows the invalid one with its error, and the server keeps running. With no valid profile, it exits 1 and prints every problem.
- Reloading one project sends nothing to the other.
- Tests cover a skipped project whose workflow already runs: it isn't stopped or signalled.

### T4: One worker serves every project (#668)
In `cmd/agent-loop/worker.go`, `wire.go` and `itemqueues.go`: open each project on its own (profile, secrets, tokens, adapters, activities, queues, `queueSet`), with one projection, redactor, runner set, docker lock and sweep for the process (D3). Each Temporal worker registers one project's activities and serves only that project. A project that fails to open is skipped (D4). Add to the `hosts` table which projects a host serves and why it couldn't load the others, and use it on the board: the capable-host wait counts only hosts that serve the project. Then remove `onlyProject`, so a deployment runs several projects.

**Depends on:** T2, T3

**Acceptance criteria:**
- Two projects on one worker each run a stage at the same time with their own repository, tokens and secrets, and neither project's token appears in the other's run or log.
- With one project's GitHub key missing, the other project's items run to merge, and the board names the host and the reason. That project's stages wait and use no attempt.
- The board's capable-host wait shows for a project that no healthy host serves, even when a host has the capabilities.
- Pausing one project, reaching its daily limit or its provider limit leaves the other working (FR-15 AC2).
- The deployment's `agent_runs` limit holds across both projects, and both get slots.
- An older projection database gains the new column and keeps its rows.

### T5: Hand back a run that needs Docker (#650)
The fix #650 proposes, with D11. In `internal/workflows` (`stage.go`, `item.go`, `mintwf.go`, `verify.go` where it applies) and `cmd/agent-loop`: before a worker starts a stage whose profile runner is `docker`, and it has no `docker` capability, it returns a new activity result that hands the run back. The workflow queues the same run again with `docker` added to its capabilities, and records them in `stage_runs.caps`, so the board names what it waits for. Guard it with `workflow.GetVersion`.

**Depends on:** T2

**Acceptance criteria:**
- With #650's steps, the run ends up on the worker with `docker`. It uses no attempt, no crash rerun and no second unit of the daily limit, and it keeps its agent-run slot.
- With no healthy Docker host, the run waits, and the board shows `capable_host agent,docker`.
- A mint run that moved to Docker is handed back in the same way.
- A run is handed back at most once: the queue it moves to is polled only by workers with `docker`.
- The 0.6.0 corpus replays, and a history recorded before the change is added.

### T6: Add and remove projects while the server and workers run (#669)
Implement D6 to D9. Server (`cmd/agent-loop/reload.go`, `internal/api`): `ProjectReload` reads the project's entry in the deployment config again, and starts a new or skipped project or drops one that is gone. Worker (`worker.go`): on each heartbeat, open new projects, try skipped ones again on D9's schedule, and close removed ones (stop polling, end their runs, revoke their tokens). `init` calls the server at its last step. `project remove` calls it after it has edited the config. With no server running, both work as today and say what to do.

**Depends on:** T4

**Acceptance criteria:**
- With a server and a worker running and a stage of project A in progress, `init` adds project B. B's first item is claimed and its stage starts with no restart, and A's stage isn't interrupted.
- An entry added by hand is loaded by `project reload <name>`. A project skipped for a bad profile runs after the profile is fixed and reloaded.
- `project remove` drops the project from the board and from the workers' queues with no restart, and the other project keeps running.
- An unreadable deployment config changes nothing that runs, and is logged once.
- A project that keeps failing to open is tried again on D9's schedule, not on every heartbeat.
- `project reload --dry-run` on a project that isn't loaded starts nothing and says what it would do.

### T7: Commands with several projects, and one repository per project (#670)
Check every command that takes or infers a project with two registered: `board`, `run --dry-run`, `log`, `item` commands, `mint`, `plan abandon`, `plan validate`, `project validate`, `project check-environment`, `pause`, `resume` and `host check`. An ambiguous call names the projects and the flag to use, and never guesses. Add D10's check to `internal/profile` or `cmd/agent-loop`, and use it in `init`, `project reload`, `server start`, `worker` and the worker's heartbeat. Notifications name their project.

**Depends on:** T6

**Acceptance criteria:**
- A table test runs each command with two projects that both have an item `#1`: an ambiguous call is refused with both names, and a named one acts on that project only.
- Registering a second project on a repository that is already used, as tracker or code host and in any letter case, is refused by `init` and `project reload` before anything is written or started.
- `server start` and `worker` exit 1 and name both projects when the config has such a pair. A running worker keeps its projects and doesn't open the second.

### T8: Prove §11.3 step 12 against the fakes and live (#671)
Add `TestScenario11_3_Step12_...` in `internal/workflows` or `cmd/agent-loop` with the fake adapters, in the style of the §11.1 scenario tests. Add the live step to the release gate (`internal/releasegate`, `scripts/`), on its two existing repositories, `agent-loop-sandbox` and `agent-loop-e2e-project`: start with one project and a run in progress, add the second live, pause it, and take an item of the first to merge. Update `docs/LIVE-SCENARIO.md` and `docs/RELEASING.md`. Any workflow file change needs the owner's approval first.

**Depends on:** T5, T7

**Acceptance criteria:**
- The fake scenario adds the second project while the first has a run in progress, pauses it, and shows the first reach merge while the second stays paused. It runs in CI.
- The live step passes on both repositories, and its report shows that no server or worker was restarted.
- The gate's reset cleans both repositories after the step, also when it failed.
- A gate run that skips the step can't report success for a minor release.

### T9: Docs, changelogs and the 0.7.0 release (#672)
Update `docs/GETTING-STARTED.md`: the version line, adding a second project (§3), the board and hosts (§5, §6), removing a project, which settings still need a worker restart (§7), and upgrading from 0.6.0, with `agent-loop restart` for work that can't be moved (§8, #704). Update "Where it stands today" in `README.md`, and both `docs/assets/loop-*.svg` if the picture changes. Add `## 0.7.0` to `CHANGELOG.md` and `handlers/CHANGELOG.md`, and set `Release` in `handlers/cmd/agent-loop-claude/main.go`. After the release, record the 0.7.0 corpus with `scripts/record-histories.sh`, as #661 did for 0.6.0.

**Depends on:** T8

**Acceptance criteria:**
- The guide shows adding a second project from start to finish, and every command and TOML example was run as written.
- No user doc says that a deployment runs one project, or asks for a restart to add or remove one.
- The changelog's known issue #650 is listed as fixed, and the upgrade notes cover work queued by 0.6.0.
- The release tests pass, and the release gate is green on the commit to tag.
- `internal/workflows/testdata/histories/0.7.0/` is recorded in a follow-up PR after the tag.
