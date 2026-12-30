# Work plan: Add and remove projects while the server and workers run

**Issue:** [#669](https://github.com/mayusuk/agent-loop/issues/669) (feature)
**Branch:** `issue/669-add-and-remove-projects-while-the`
**Base:** `origin/main @ 1c20795` (checked before branching)
**Status:** In progress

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

- [ ] 1. Projection and the settings hash: every worker's settings under a name (R18).
- [ ] 2. The deployment config is replaced with a rename.
- [ ] 3. Server: `project reload` loads, starts and drops projects, and names hosts with older settings.
- [ ] 4. `project remove` and `init` tell a running server.
- [ ] 5. Worker: open, retry and close projects on the heartbeat.
- [ ] 6. Live test: add a project with `init` and remove it while the other's stage runs.
- [ ] 7. Specs (R18) and user docs.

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

- **D1** [gap] TECHNICAL-SPEC §6.4 "Older settings", §10 `hosts` (R18 of #677): `projects` keeps the settings hash of each worker under the name, with its last heartbeat, by an ID the worker makes at its start. `project reload` names the host when any hash of the last minute differs. A heartbeat replaces all that its worker recorded, and a worker that stops takes its records out. Why: the review's fix, one time for each hash, would name a host for a minute after its owner restarted the worker as told.

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- `AGENT_LOOP_LIVE=1` runs of the `TestLiveFR15` tests, on Temporal dev servers that the tests start.

## Risks and open questions

- The tests of `init` and `project remove` now can call a server. They must never reach the owner's: `TestMain` refuses the socket in the real home directory.

## Outcome

In progress.
