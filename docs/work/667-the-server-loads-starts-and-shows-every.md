# Work plan: The server loads, starts and shows every project

**Issue:** [#667](https://github.com/mayusuk/agent-loop/issues/667) (feature)
**Branch:** `issue/667-the-server-loads-starts-and-shows-every`
**Base:** `origin/main @ 10c5750` (checked before branching)
**Status:** Done

## Summary

The server loads every registered project on its own, skips one it can't load, starts or signals the workflow of each project it loaded, and shows all of them on the board, a skipped one with its error. `project reload` works for each loaded project and touches no other. `server start` still refuses a second registered project until #668 lifts that limit, so several projects can't be reached from the command line yet.

## Context

- Issue #667, T3 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md` (its D4, D5; cited here as plan D4, plan D5). The specs already have the behaviour (#676): PRODUCT-SPEC FR-11 AC1, FR-15 AC5, D54; TECHNICAL-SPEC §7.2 "Unattended commands", §10 "A project that isn't loaded", §11 "Server start" and "Project reload".
- Today `runServerStart` (`cmd/agent-loop/serverstart.go`) loads the one project through `onlyProject`, `serverReloader` (`reload.go`) serves one name, and `api.Service` has the exported `Projects`, `StageCaps` and `Running`, of which only the last two are read under a lock.
- Not here: the workers and the board's host reasons (#668), starting or dropping projects while the server runs (#669), two projects on one repository (#670), and the 0.6.0 queue owner that `server start` records (#666, in progress at the same time in `serverstart.go`).

## Approach

- **`internal/api`**: a `Project` holds what the server knows of one project: the config it last sent, its `Reloader`, and why it isn't loaded. `Service` keeps them in one map behind an RWMutex, changed with `SetProject` and `RemoveProject`, so #669 can change the set while the server serves. The board reads one snapshot of the set. `ProjectReload` still runs one at a time and never holds the set's lock while it validates.
- **`cmd/agent-loop`**: `runServerStart` keeps the one-project check and hands over to `serveProjects`, which knows no limit. `loadServerProject` loads one project (profile, then Keychain trust), and `loadServerProjects` all of them. `startServerWorkflows` signals the deployment once and then each loaded project. `serverService` builds the API service from the same list. Tests call these below the check.
- **Board**: `ProjectBoard.not_loaded` carries the server's error; the CLI prints it first on the project line.

## Steps

- [x] 1. `internal/api`: the project set behind a lock, one reloader per project, `not_loaded` in the board's reply; the CLI prints it.
- [x] 2. `cmd/agent-loop`: load each project on its own, skip a broken one, start the loaded ones, exit 1 when none loads.
- [x] 3. `project reload` output and the guide say "since the server loaded the project".

## Acceptance criteria

- With two valid profiles, both project workflows get their own config, and the board lists both.
- With one invalid profile, the other project starts, the board shows the invalid one with its error, and the server keeps running. With no valid profile, it exits 1 and prints every problem.
- Reloading one project sends nothing to the other.
- Tests cover a skipped project whose workflow already runs: it isn't stopped or signalled.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §10 "A project that isn't loaded": the board's reply carries the server's error as `ProjectBoard.not_loaded`, empty for a loaded project. Several problems are joined with `; `. The other fields are filled as for any project, from its workflow if that still runs. A project skipped for its Keychain items has a readable profile, so its items' capable-host waits are judged by that profile's capabilities, as for a loaded project. When the profile can't be read, they aren't known, so a run is judged by its recorded set alone, without §6.4's rule that a set no stage has any more needs `docker` too. Why: the spec gives the text of the project line, not the reply, and doesn't say what a wait is judged by without a profile.
- **D2** [gap] TECHNICAL-SPEC §10, §11: when a skipped project's workflow doesn't run either, the project line goes on with `state unknown: project <name> isn't running`, without the hint to run `agent-loop server start`. A mint for it is refused with the same words and the server's error. Why: starting the server is what just skipped it, so the hint would mislead.
- **D3** [gap] TECHNICAL-SPEC §11 "Server start": for a skipped project the server prints one line per problem on stderr, `agent-loop server start: project <name> not loaded: <problem>`, and when none loads it ends with `no registered project could be loaded`. Its start line names the projects it loaded: `project a`, or `projects a, b`.
- **D4** [gap] TECHNICAL-SPEC §7.2 "Unattended commands": a Keychain check that fails for another reason than a locked keychain skips the project it was made for. The warning about an ad-hoc signed build is printed once, not per project. Why: only the locked keychain and the gateway token are named as errors that stop the server.
- **D5** [gap] TECHNICAL-SPEC §11 "Project reload": until #669 delivers loading a skipped project live, reloading one is refused (`FailedPrecondition`) with the server's error and the advice to fix it and restart the server. Why: the server has no config of it to compare with, and a signal would go against plan D5.
- **D6** [gap] TECHNICAL-SPEC §10 "A project that isn't loaded", §13: a profile or deployment config problem never quotes the value of a key that holds a secret reference (`identities.coder`, `reviewer`, `loop`, `api.gateway.token`) or secrets' variable names (`agent_secrets`). It names the key and what belongs there; for text that isn't valid TOML after such a key, the line and the key. A key set twice is still reported as that. Problems of other keys still quote the value. Why: §10 says that no reason holds a secret's value, and an owner can paste a secret where its reference belongs.
- **D7** [gap] TECHNICAL-SPEC §7.2, §11 "Server start": a locked keychain still stops the server, after it printed the problems of every project whose profile is invalid. Why: §11 has it print every problem, and the owner can then fix all of it before the next start.

## Verification

- `go test -race ./internal/api ./cmd/agent-loop`, then `wf.py verify --plan`.

## Risks and open questions

- #666 changes `serverstart.go` at the same time (a record written before any workflow starts). Whoever merges second resolves a small conflict there.

## Outcome

- `api.Service` holds its projects in a set behind a lock (`internal/api/projects.go`), each with its config, its reloader and why it isn't loaded. `SetProject` and `RemoveProject` change it while the server serves; `RemoveProject` has no caller yet and is there for #669.
- `server start` loads each project on its own (`cmd/agent-loop/serverprojects.go`), prints the problems of the ones it skips, starts or signals only the others, and exits 1 when none loads. The board lists a skipped project with its error.
- `project reload` reads only the project it names. Its worker line now says "since the server loaded the project", as TECHNICAL-SPEC §11 does; the guide's §7 says the same.
- Deviation: steps 1 and 2 are one commit, because the command doesn't build against the new `api.Service` without step 2.
- The guide doesn't describe skipped projects yet: with one registered project, a broken one still makes `server start` exit 1. #672 documents running several.
- Left to their own tasks: the board's host reasons and lifting the limit (#668), loading and dropping projects live (#669), and refusing two projects on one repository (#670). No follow-up issues filed.
- Review round 1 (PR #679): all seven findings led to changes, with no pushbacks. R1, R2 and R6 added tests (the ad-hoc warning, a failed Keychain check, the start line); R3 keeps the capabilities of a skipped project whose profile can be read (D1); R4 stops profile problems from quoting a pasted secret (D6), which also covers `agent_secrets` and text without quotes; R5 prints the other projects' problems before a locked keychain stops the server (D7); R7 corrected a proto comment. The coverage check added tests for a failed workflow start and for a reload whose project was dropped while it waited.
- Review round 2: R8 led to a change, with no pushback. A secret's key that is set twice is reported as that again, not as invalid TOML (D6).
