# Work plan: Commands with several projects, and one repository per project

**Issue:** [#670](https://github.com/mayusuk/agent-loop/issues/670) (feature)
**Branch:** `issue/670-commands-with-several-projects-and-one`
**Base:** `origin/main @ 832491f` (checked before branching)
**Status:** Done

## Summary

Two projects can't share a repository any more: `init` and `project reload` refuse the second one, `server start` and `worker` exit 1 naming both, and a running worker keeps its projects, logs the clash and doesn't open the second. A command that could mean more than one project is refused, and names the projects and the argument or flag that chooses one.

## Context

- Issue #670, T7 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md` (its D10), and #692 D8: until this change a reload loads a second project on a repository, and a running worker opens it.
- The specs already have the behaviour (#676): PRODUCT-SPEC FR-15 AC7 and AC8; TECHNICAL-SPEC §6.4 "Two projects on one repository", §11 "Which project", "Server start" and "Project reload", §12; INTEGRATION-SPEC §12.2 step 1.
- A project's profile names its repositories in `tracker.repo` and `code_host.repo`. A worker keeps the profile it opened a project with until it restarts, so what it serves can differ from the file.
- A running worker opens a new entry only once its `project/<name>` workflow runs (#665 D16), so a clash that `project reload` refused never reaches the open.
- `item` commands and `log` refuse an item that several projects have, but don't name the flag, and `log` names only the first two projects. The item lookup also finds items of projects that are no longer registered, since the projection keeps them.
- Every notification is made with its project's name, and the desktop shows it first in the subtitle. Only a test for all kinds is missing.
- Left from review round 3 of #693 (R9): no test covers `init` when the running server drops the project instead of loading it.
- Not here: run slots that `project remove` leaves taken (#695), the denied reads (#689), and the scenario and gate step (#671).

## Approach

- **`cmd/agent-loop/sharedrepo.go`** (new): the repositories of a profile, compared without case; every pair of registered projects that share one; and the other registered project that uses a given repository.
- **`serverstart.go`, `worker.go`**: both check every readable profile before they open anything, print one line for each clash and exit 1.
- **`reload.go`, `validate.go`**: a reload checks the profile it read before the Keychain and the validation. `project validate` reports the same problem, so that it and a reload agree.
- **`init.go`**: step 1 checks the remote's repository and those of an existing profile, before the first write.
- **`workerprojects.go`, `liveprojects.go`**: opening a project compares it with those the worker serves, right after its profile is read and before any token is taken. A new entry that no server has loaded is compared on each heartbeat too, only to log the clash.
- **`internal/api/service.go`, `client.go`, `project.go`, `projectremove.go`**: the refusals name every project and `--project`. A command that needs a project and got none also names the registered ones.

## Steps

- [x] 1. The check, and its use in `server start`, `worker`, `project reload`, `project validate` and `init`.
- [x] 2. A running worker doesn't open the second project, and logs the clash.
- [x] 3. Ambiguous commands name the projects and how to choose one, with the table test. Notifications: a test for every kind.
- [x] 4. The `init` test left from #693 (R9).
- [x] 5. Live test: a clash while the server and a worker run.
- [x] 6. Specs and user docs.

## Acceptance criteria

- A table test runs each command with two projects that both have an item `#1`: an ambiguous call is refused with both names, and a named one acts on that project only.
- Registering a second project on a repository that is already used, as tracker or code host and in any letter case, is refused by `init` and `project reload` before anything is written or started.
- `server start` and `worker` exit 1 and name both projects when the config has such a pair. A running worker keeps its projects and doesn't open the second.
- Notifications name their project (FR-15 AC8).
- From #693 R9: `init` prints the error, names the reload command and exits 1 when the running server drops the project.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.4 "Two projects on one repository", §11, INTEGRATION-SPEC §12.2 step 1: the words of a clash. `server start` and `worker` print, for each pair that shares a repository: `projects <a> and <b> both use the repository <repo>, and two projects can't share one: change the repository in one's profile, or remove one with agent-loop project remove <project>`. `project reload` and `project validate` report the same as an error with the code `repository_shared`, with the part after the colon as its fix. A running worker prints it after `project <name> not loaded:` and adds `This worker serves <a> on it: if you changed that profile since, restart the worker`. `init` stops with `the repository <repo> is already used by project <a> (<profile>), and two projects can't share one`. When that is this checkout's own project under another name, it says to run `init` with `--name <a>`.
- **D2** [gap] TECHNICAL-SPEC §11 `project validate`: it reports the clash too. Why: a reload validates as `project validate` does, and a project that validates and is then refused would be hard to understand.
- **D3** [ambiguity] TECHNICAL-SPEC §6.4, §11: which projects are "the others". `server start`, `worker`, `project reload`, `project validate` and `init` compare the profiles, as they are on disk now, of every project registered in the deployment config, also of one that is skipped for another reason than its profile. A running worker compares with the projects it serves, by the profile it opened each with, because those are the repositories it works on. So when a project's repository was changed and the worker not restarted, the worker still refuses a second project on the old one, and its reason says to restart it.
- **D4** [ambiguity] FR-15 AC7, TECHNICAL-SPEC §6.4: a running worker logs the clash also for a new entry that no server has loaded, once, and reads only its profile for that. Why: the server refuses such a project, so its workflow never starts, and by #665 D16 the worker would otherwise never say anything. The board shows the clash only once the worker has tried to open the project. Once means for as long as the clash lasts, also when the workflow starts in the meantime: after the entry was removed, or the project had a repository of its own, a new clash is logged again (review R1).
- **D5** [gap] TECHNICAL-SPEC §11 "Which project": a command that needs a project and got none (`mint`, `project pause`, `resume`, `reload`, `remove`, `validate`, `run --dry-run`) exits 2, as before, and names the projects registered in the deployment config when it can read it. The line is `agent-loop <command>: name one project (registered: <a>, <b>)`. Without a registered project, or with a config that can't be read, it ends after `name one project`. `mint` and `project pause`, `resume`, `reload` and `remove` then print their usage; `project validate` and `run --dry-run` never print one, as before. With more than one name given, `mint` and `project pause`, `resume`, `reload` and `remove` print only the usage, as before, and `project validate` and `run --dry-run` only the line, without the list (review R3, R4).
- **D6** [gap] TECHNICAL-SPEC §11 "Which project": the refusals of `item` commands and `log` are `item <item> is on the board of <projects>: name one with --project` and `item <item> is in the log of <projects>: name one with --project`. They name every such project, and only registered ones: an item of a removed project, which the projection keeps, is neither named nor sent a command.
- **D7** [gap] INTEGRATION-SPEC §12.2 step 1: which registered project is `another` one for `init`. It is any with another name or another profile path than this checkout's. So a second checkout of a project's repository is refused, also under the name of the first one, where `init` used to say to pass `--name`. Why: another name wouldn't help, because the repository stays the same. When the first checkout's profile is gone, for example because it was moved, it can't be read and isn't compared, and `init` says as before that the name is registered for the old path (review R2).

## Verification

- `wf.py verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- `AGENT_LOOP_LIVE=1` runs of the `TestLiveFR15` tests, on Temporal dev servers that the tests start.

## Risks and open questions

None for the owner. No workflow code changes, so the histories of 0.5.0 and 0.6.0 replay as before.

## Outcome

- All steps and acceptance criteria are done, as in Approach. No workflow code changed, so the histories of 0.5.0 and 0.6.0 replay as before.
- Both paths that #692 D8 left open are closed: a reload refuses a second project on a repository, and a running worker skips it. The specs had no text of D8 to update; TECHNICAL-SPEC §6.4 and §11 and INTEGRATION-SPEC §12.2 step 1 now have the details of D1 to D7.
- R9 of #693 has its test, `TestFR15AC6_InitSaysThatTheServerDroppedTheProject`. The code needed no change.
- Notifications needed no change either: a test now holds every kind to its project's name.
- Live, on Temporal dev servers of the tests' own: a second project on the repository of a running one was refused by the server and logged by the worker while a stage of the first ran, and `init` added it with no restart once it had a repository of its own.
- Review round 1 of #697: R1 to R3 all led to changes, and nothing was pushed back on. R1: a worker logs a clash that comes back, and only once when the workflow starts during it. R2: D7 is new. R3: D5 has the words.
- Review round 2 of #697: R4 led to a change of wording. TECHNICAL-SPEC §11 and D5 no longer say that `project validate` and `run --dry-run` print a usage.
- `CHANGELOG.md` has no section for 0.7.0 yet: the release task of the plan writes it.
