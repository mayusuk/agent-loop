# Work plan: `agent-loop project reload`: apply server profile settings without a restart

**Issue:** [#525](https://github.com/mayusuk/agent-loop/issues/525) (feature)
**Branch:** `issue/525-agent-loop-project-reload-apply-server`
**Base:** `origin/main @ ab42b4a` (checked before branching)
**Status:** Done

## Summary

`agent-loop project reload <project>` asks the running server to read the project's profile again, validate it as `project validate` does, and send the new `ProjectConfig` to the project workflow with the `config` signal from #524. A profile with validation errors is refused: the CLI prints the errors, exits 1, and nothing is signalled. A reload prints the server settings it applied, and the worker settings that changed since the server started, which need a worker restart. The board's capability set follows the reload.

## Context

- Specs: TECHNICAL-SPEC §11 `project reload [--dry-run] <project>` row (`ProjectReload`), §6.2 "Profile changes", §13 "Takes effect", §6.4 capable-host wait; PRODUCT-SPEC FR-12 AC5 "Profile changes", D49; #523 D-c.
- Plan `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md`: #525 depends on #524. T6 (#532) owns `--dry-run` (the diff listing without a signal), the raised-daily-limit wake and the board's config line, so `--dry-run` is not added here; the reply is shaped so #532 can add it as a request flag.
- #524 (merged) added `SignalConfig`, `ConfigSignal`, `workflows.ConfigChanges`, signal-with-start on `server start`, and the profile-field classification (`profileEffects`) in `cmd/agent-loop/profileeffect_test.go`.
- `project validate` is `validateProject(ctx, *localProject)` in `cmd/agent-loop/validate.go`; it runs in the CLI process today. The API (`internal/api`) has no profile code; the server process (`serverstart.go`) builds `api.Service` with `StageCaps` from the start config.
- The gateway (`internal/api/socket.go`) carries the write methods `ItemCommand`, `ProjectCommand` and `DeploymentCommand`, so `ProjectReload` goes there too.

## Approach

- **API** (`internal/api/v1/api.proto`, regenerated): `rpc ProjectReload(ProjectReloadRequest) returns (ProjectReloadReply)`. The reply has `workflow_id`, `refused`, the validation `problems` (severity, code, message, hint), `server_changes` and `worker_changes`.
- **`api.Service`**: a `Reloader` interface (`Reload(ctx, project) (Reload, error)`) that returns the new config, the validation problems and the worker changes; `Running` holds each project's config as last sent. `ProjectReload` serialises reloads, calls the reloader, refuses on any error-severity problem (no signal), otherwise computes `server_changes` with `workflows.ConfigChanges(running, new)`, signals `config` to `project/<name>`, then records the new running config and the board's `StageCaps` under a lock the board also takes.
- **Server** (`cmd/agent-loop`): `profileEffects` moves from the test to `profileeffect.go`, with `workerChanges(start, now *profile.Profile)` naming the `worker` and `both` keys that differ, with each stage's or connector's name in place of `<stage>`/`<name>`. A `serverReloader` re-reads the profile at the path registered at start, runs `validateProject`, builds `projectConfig` (keeping the start's live test clock offset) and compares worker keys with the profile the server started with. `runServerStart` wires it in.
- **CLI**: `agent-loop project reload [--config <path>] <project>`. It prints `Reloaded <workflow>`, the server settings applied (or that none changed), and the worker settings that changed with the note that they apply when the workers restart. On refusal it prints the problems as `project validate` does and exits 1.
- **Docs**: GETTING-STARTED "Changing the profile"; CHANGELOG `0.5.0 (unreleased)` entry; `help` usage line.

## Steps

- [x] 1. Proto and `api.Service.ProjectReload` with the `Reloader` interface, the running config and a locked `StageCaps`; gateway entry. API tests with a fake reloader and fake workflows: a `wip` change is signalled and reported; an invalid profile is refused with no signal; worker-only changes are reported; the board's capability set follows the reload; an unregistered project and a project whose workflow isn't running are refused.
- [x] 2. `profileEffects` into production code with `workerChanges`; the server reloader and its wiring in `server start`. Tests on real profile files: a changed `wip` gives a config with the new WIP; a broken profile gives error problems; a stage `command` change is a worker change.
- [x] 3. CLI `project reload` and the help line; CLI tests through the test server.
- [x] 4. Docs: GETTING-STARTED and CHANGELOG.
- [x] 5. Outcome, decisions review, verify.

## Acceptance criteria

- Reloading after a `wip` change makes the next pick use the new WIP, with no restart (Temporal testsuite plus an API test with a fake workflow client). The workflow side is #524's `TestFR12AC5_ConfigSignalAppliesToNewWorkOnly`; this work adds the API and server tests that the reload sends that signal with the new WIP.
- An invalid profile is refused, the exit code is non-zero, and the workflow gets no signal.
- A change to a worker setting only (for example a stage `command`) is reported as needing a worker restart.
- `docs/GETTING-STARTED.md` and `CHANGELOG.md` describe the command.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §11 `project reload`: the server re-reads the profile at the path the deployment config registered when the server started; the deployment config itself is not re-read. Why: a reload applies profile settings; deployment settings (`[limits]`, the projects) are the server's own and change on restart.
- **D2** [gap] TECHNICAL-SPEC §11: a refusal is an answer, not an RPC error: `ProjectReloadReply.refused` with the problems, so the CLI prints them as `project validate` does. Warnings don't refuse; they are printed, as `project validate` prints them, before the changes of a successful reload. A refused reply lists no changes, since nothing was applied.
- **D3** [gap] TECHNICAL-SPEC §11, §6.2: the reload sends the `config` signal even when no server setting changed, and says so. A plain signal is used, not signal-with-start: a project workflow that isn't running is refused (`FailedPrecondition`) and the running config is kept. Why: the server starts the project workflow; a reload only updates a running one.
- **D4** [gap] TECHNICAL-SPEC §11: the server changes are `workflows.ConfigChanges` between the config the server last sent (at start or the last reload) and the new one. The worker changes name the `worker` and `both` keys that differ from the profile the server started with, with the stage or connector name filled in (`stages.implement.command`, `connectors.buildkite.hint`); other map and list keys are named as §13 names them (`markers`, `identities`, `egress`).
- **D5** [gap] TECHNICAL-SPEC §11: the CLI output is `Reloaded <workflow id>`, then `Server settings applied: <keys>` or `No server setting changed.`, then, when there are any, `Worker settings changed since the server started (they apply when the workers restart): <keys>`. A refusal prints the problems, then `agent-loop project reload: <project>'s profile has errors; the running config is unchanged`, and exits 1.
- **D6** [gap] TECHNICAL-SPEC §11: reloads are serialised in the server, and the CLI waits up to 2 minutes for the answer (other calls wait 30 s), since validation calls the tracker and code host.
- **D7** [gap] TECHNICAL-SPEC §14, #392: a reload keeps the live test clock offset the server started with; it is not a profile setting.
- **D8** [gap] RELEASING.md: the changelog entry goes under `## 0.5.0 (unreleased)`, which the release task renames to `## 0.5.0`.
- **D9** [gap] TECHNICAL-SPEC §6.4, §10 (review R2): each stage run is recorded with the stage's capabilities from its item's (or mint's) own settings, the set its queue is named from, in a new nullable `stage_runs.caps` column (JSON; an empty set is `[]`). The board judges a queued run's capable-host wait against that set, so an item started before a reload or restart keeps its own set and one started after uses the new one. A run recorded without it (NULL, by a build before 0.5.0) is judged against the project's current set. The column is additive: `Open` adds it to an older table and the schema version stays 1, as #529 D3 does for `hosts`. Why: the board reads the projection and querying each item workflow per board call is costly; the workflow already has the settings when it records the run, and an activity input change needs no `GetVersion`.
- **D10** [gap] TECHNICAL-SPEC §11 (review R1): a reload's serialisation (D6) uses its own lock, held across validation and the signal; the running config and the board's capability sets are guarded by a separate read-write lock taken only for the board's read and the reload's final swap, so the board answers during a reload, with the set in effect before it.

## Verification

- `go test ./internal/api ./cmd/agent-loop -run 'Reload|ProfileEffect|WorkerChanges'`.
- `go generate ./internal/api/v1` leaves no diff after the proto change.

## Risks and open questions

- `--dry-run` is in the §11 row but belongs to #532; the reply already carries the two lists it prints.

## Outcome

- New `ProjectReload` RPC (proto regenerated) served on the socket and the gateway; `api.Service` takes a `Reloader` and the running config, serialises reloads, refuses on validation errors without signalling, sends the `config` signal otherwise, and updates the running config and the board's capability set (`internal/api/reload.go`).
- The server's reloader (`cmd/agent-loop/reload.go`) re-reads and validates the profile with `validateProject` and builds the config with the start's live clock offset. `profileEffects` moved from the #524 test into `cmd/agent-loop/profileeffect.go`, with `workerChanges` for the worker list; #532's `--dry-run` can reuse both.
- CLI `agent-loop project reload [--config <path>] <project>` with a 2-minute wait; help usage updated; GETTING-STARTED "Changing the profile" and a CHANGELOG `0.5.0 (unreleased)` entry.
- Tests: `internal/api/reload_test.go` (fake reloader and workflows: applied, refused, errors, board caps, gateway), `cmd/agent-loop/reload_test.go` (real profile files through the reloader and the API; the CLI over a socket; `workerChanges`).
- Deviation: none from the approach. `--dry-run` is left to #532 as planned. No follow-up issues filed.
- Review round 1 (PR #557): R2 (spec) fixed — the board judges each queued run against the capabilities recorded with it from its item's own settings (D9), after a reload and after a restart, for items and the mint; R1 (bug) fixed — the board no longer waits on a reload's validation (D10); R3 (tests) added serialisation and board-responsiveness tests; R4 (docs) changelog wording. No pushbacks.
- Review round 2 (PR #557): R1–R4 verified; R5 (tests) fixed — `TestFR12AC5_BoardAnswersDuringAReload` reads the board's answer and error in the test goroutine and releases the reload before failing. No pushbacks.
