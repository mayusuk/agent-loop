# Work plan: Add and remove projects while the server and workers run

**Issue:** [#669](https://github.com/mayusuk/agent-loop/issues/669) (feature)
**Branch:** `issue/669-add-and-remove-projects-while-the`
**Base:** `origin/main @ 1c20795` (checked before branching)
**Status:** Done

## Summary

Projects are added and removed while the server and the workers run. `project reload` reads the deployment config again: it loads a new or skipped project, and drops one whose entry is gone. `init` and `project remove` ask a running server to do that. A worker reads the project list on every heartbeat: it opens new projects, tries skipped ones again and closes removed ones. `project reload` also names each host that runs a project with older worker settings, for every worker under a shared host name (R18 of #677).

## Context

- Issue #669, T6 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md` (D6 to D9), and the owner's comment on it: #675 D16, D19, D21, D22, and R18 of #677.
- The specs already have the behaviour (#676): PRODUCT-SPEC FR-15 AC6; TECHNICAL-SPEC §6.4 "Loading projects", §10, §11 "Project reload" and "Project remove"; INTEGRATION-SPEC §12.2 step 9. R18 is the one point they leave open.
- Before this change the project list is read once. `Service.SetProject` and `RemoveProject` (#667) have no caller outside the start, and a project that a worker skipped stays skipped until it restarts (#668).
- `RunStage` returns an error when its worker stops, so the workflow counts the run as a crash (`worker_lost`), as #675 D18 wants. No workflow code changes, so the recorded histories are not affected.
- Not here: two projects on one repository, and the commands with several projects (#670); the denied reads (#689).

## Approach

- **`internal/projection`**: an entry of `hosts.projects` also has the settings hash of each worker under the name, by a worker ID, with its last heartbeat. A heartbeat replaces what that worker recorded, and a worker that stops takes its records out.
- **`cmd/agent-loop/profileeffect.go`**: the worker settings of a profile as a map from §13 key to value. `workerChanges` and the hash both come from it.
- **`internal/api`**: one `Reloader` for the service, in place of one per project. It reads the config and the profile, and starts a project's workflow. `ProjectReload` loads, reloads or drops under the lock that already serialises reloads.
- **`cmd/agent-loop/reload.go`, `client.go`, `projectremove.go`, `init.go`**: the server's reloader, what the command prints, and the call that `init` and `project remove` end with. Both replace the config with a rename.
- **`cmd/agent-loop/liveprojects.go`**: a worker's projects while it runs. One goroutine opens, closes and polls, woken by each heartbeat, so a slow GitHub or Keychain call never delays a heartbeat.

## Steps

- [x] 1. Projection and the settings hash: every worker's settings under a name (R18).
- [x] 2. The deployment config is replaced with a rename.
- [x] 3. Server: `project reload` loads, starts and drops projects, and names hosts with older settings.
- [x] 4. `project remove` and `init` tell a running server.
- [x] 5. Worker: open, retry and close projects on the heartbeat.
- [x] 6. Live test: add a project with `init` and remove it while the other's stage runs.
- [x] 7. Specs (R18) and user docs.

## Acceptance criteria

- With a server and a worker running and a stage of project A in progress, `init` adds project B. B's first item is claimed and its stage starts with no restart, and A's stage isn't interrupted.
- An entry added by hand is loaded by `project reload <name>`. A project skipped for a bad profile runs after the profile is fixed and reloaded.
- `project remove` drops the project from the board and from the workers' queues with no restart, and the other project keeps running.
- An unreadable deployment config changes nothing that runs, and is logged once.
- A project that keeps failing to open is tried again on D9's schedule, not on every heartbeat.
- `project reload --dry-run` on a project that isn't loaded starts nothing and says what it would do.
- From #677 R18: with two workers that share a name, a reload names the host whichever of them wrote its heartbeat last.
- Removing a project leaves the other project's runs, tokens and queues untouched, and a removal that failed halfway can be repeated.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.4 "Older settings", §10 `hosts` (R18 of #677): `projects` keeps the settings hash of each worker under the name, with its last heartbeat, by an ID the worker makes at its start. `project reload` names the host when any hash of the last minute differs. The reason why a worker couldn't load a project is kept by worker too, so the board drops it as soon as that worker has loaded the project (review R5). A heartbeat replaces the hashes and reasons that its worker recorded, and a worker that stops takes them out. Why: the review's fix, one time for each hash, would name a host for a minute after its owner restarted the worker as told.
- **D2** [gap] TECHNICAL-SPEC §6.4 "Loading projects", §11 "Project reload", "Project remove", INTEGRATION-SPEC §12.2 step 9: the specs say what the commands and the worker report, not in which words (review R2). The reply has the new fields `loaded`, `dropped`, `running` and `older_hosts`. The words are:
  - `project reload`, load: `Loaded <project> and started project/<project>. Running workers load it on their next heartbeat, within 15 seconds.` Dry run: `The server doesn't run <project>: a reload would load and start it.`
  - `project reload`, drop: `Dropped <project>: it isn't in the deployment config any more.` Dry run: `<project> isn't in the deployment config any more: a reload would drop it.` When some of its workflows run, both add `A reload stops no workflow, and these still run: <workflow ids>` and `Stop them with agent-loop project remove <project>: until then they wait, and server start refuses to start.`
  - `project remove`, last line: `The server dropped <project>. Workers close it on their next heartbeat, within 15 seconds.`, `The server had already dropped <project>.` or `No server answers on <socket>. The next agent-loop server start won't load <project>.` On a failure, exit 1: `the server didn't drop <project>: <error>`, then `Its workflows are stopped and it isn't in <config> any more. To try again, run agent-loop project reload <project>; if the server is older than 0.7.0, restart it`.
  - `init` step 9: the change `have the running server load project <project>, with no restart` with the question `Load it?`. Then what `project reload` prints, or `error: the running server didn't load <project>: <error>`. After that error or a no: `to load it later: agent-loop project reload <project>`. After a failed step 8, without asking: `fix the problems above, then have the running server load it: agent-loop project reload <project>`.
  - The worker: `loaded project <project>, queues <queues>`, `closed project <project>: it isn't in the deployment config any more`, `project <project> not loaded: <reason>`, `can't tell whether project <project> has started: <error>`, `revoking project <project>'s tokens: <error>` and `the deployment config can't be read, so no project is added or removed: <error>`.
- **D3** [ambiguity] INTEGRATION-SPEC §12.2 step 9: a declined load counts as a skipped step, as in every other step of `init`, so `init` exits 1 and prints the reload command.
- **D4** [ambiguity] TECHNICAL-SPEC §7.2 "Unattended commands", §11: the server checks the Keychain trust of a new project before the validation, which reads its secrets and would wait at a password prompt. The problem has the code `secrets_unreadable`.
- **D5** [gap] TECHNICAL-SPEC §6.4 "Loading projects": there is no limit for opening a project or revoking its tokens. A worker does both beside its heartbeat. It opens one project at a time and gives each up after 1 minute. It revokes the tokens of all closed projects at the same time and gives up after 20 seconds for all of them, or at once when the worker stops (review R3). So a host that doesn't answer delays neither the heartbeat nor the end of the runs, and the other projects by no more than that.
- **D6** [gap] TECHNICAL-SPEC §6.4 "Loading projects": a closed project's tokens are revoked, but the spec doesn't say what happens when GitHub can't be reached. The worker tries again on each heartbeat for an hour, when the tokens have expired, and once more when it stops, for at most 20 seconds.
- **D7** [gap] TECHNICAL-SPEC §11 "Project remove": the error "nothing to remove" also names `agent-loop project reload <name>`, because a server that didn't answer the removal can still show the project.
- **D8** [ambiguity] TECHNICAL-SPEC §6.4 "Two projects on one repository", §11 "Project reload": the check that no two projects share a repository is #670's, in the server's start, every reload, the worker's start and a running worker. Until it merges, a reload loads such a project, and a running worker opens it and doesn't log the clash (review R2).
- **D9** [gap] TECHNICAL-SPEC §11 "Project reload": a project whose entry is gone is dropped, but the spec doesn't say what happens when Temporal can't list the workflows that still run. The reload fails and drops nothing, dry runs included, because it could not say what is left to stop. The owner runs it again (review R2).

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- `AGENT_LOOP_LIVE=1` runs of the `TestLiveFR15` tests, on Temporal dev servers that the tests start.

## Risks and open questions

- The tests of `init` and `project remove` now can call a server. They must never reach the owner's: `TestMain` refuses the socket in the real home directory.

## Outcome

- All steps and acceptance criteria are done. No workflow code changed, so the histories of 0.5.0 and 0.6.0 replay as before.
- Live, on Temporal dev servers of the tests' own: `init` added a project to a running server and worker while a stage of the other ran, and `project remove` took it away while its own stage ran. The other's stage was one run from start to result. An entry deleted by hand ended its run as `worker_lost`, and the item went on when the entry was back.
- R18 of #677 is settled in TECHNICAL-SPEC §6.4 and §10 (D1), and #687 settled R19, so this closes #677.
- Left to #670: the check that no two projects share a repository (D8).
- Review round 1 of #693: R1 to R8 all led to changes. R3: revocations have a time limit and stop with the worker. R4: a skipped project's files are read before it is opened. R5: a load error is kept by worker. R7: a link to a missing config stays. R1, R6 and R8 added tests, and R2 extended D2, D5, D6 and D8 and added D9. Nothing was pushed back on.
- `CHANGELOG.md` has no section for 0.7.0 yet: the release task of the plan writes it.
