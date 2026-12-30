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

- **D1** [gap] TECHNICAL-SPEC §6.4 "Older settings", §10 `hosts` (R18 of #677): `projects` keeps the settings hash of each worker under the name, with its last heartbeat, by an ID the worker makes at its start. `project reload` names the host when any hash of the last minute differs. A heartbeat replaces all that its worker recorded, and a worker that stops takes its records out. Why: the review's fix, one time for each hash, would name a host for a minute after its owner restarted the worker as told.
- **D2** [gap] TECHNICAL-SPEC §11 "Project reload": the spec gives no words for a load or a drop. The reply has the new fields `loaded`, `dropped`, `running` and `older_hosts`. The command prints `Loaded <project> and started project/<project>. Running workers load it on their next heartbeat, within 15 seconds.`, or `Dropped <project>: it isn't in the deployment config any more.` with the workflows that still run.
- **D3** [ambiguity] INTEGRATION-SPEC §12.2 step 9: a declined load counts as a skipped step, as in every other step of `init`, so `init` exits 1 and prints the reload command.
- **D4** [ambiguity] TECHNICAL-SPEC §7.2 "Unattended commands", §11: the server checks the Keychain trust of a new project before the validation, which reads its secrets and would wait at a password prompt. The problem has the code `secrets_unreadable`.
- **D5** [gap] TECHNICAL-SPEC §6.4 "Loading projects": there is no limit for opening a project. A worker does it beside its heartbeat, one project at a time, and gives up after 1 minute, so a host that doesn't answer delays neither the heartbeat nor, for longer than that, the other projects.
- **D6** [gap] TECHNICAL-SPEC §6.4 "Loading projects": a closed project's tokens are revoked, but the spec doesn't say what happens when GitHub can't be reached. The worker tries again on each heartbeat for an hour, when the tokens have expired.
- **D7** [gap] TECHNICAL-SPEC §11 "Project remove": the error "nothing to remove" also names `agent-loop project reload <name>`, because a server that didn't answer the removal can still show the project.
- **D8** [ambiguity] TECHNICAL-SPEC §11: "every reload checks that no other project uses a repository" is #670's, with the check at the start. Until it merges, a reload loads a project whose repository another one uses.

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
- `CHANGELOG.md` has no section for 0.7.0 yet: the release task of the plan writes it.
