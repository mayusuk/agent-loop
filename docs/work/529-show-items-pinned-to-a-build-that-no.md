# Work plan: Show items pinned to a build that no worker runs

**Issue:** [#529](https://github.com/mayusuk/agent-loop/issues/529) (feature)
**Branch:** `issue/529-show-items-pinned-to-a-build-that-no`
**Base:** `origin/main @ 11c60df` (checked before branching)
**Status:** Done

## Summary

Each worker now records its build ID (the release version) with its heartbeat. The board finds the open item, mint and materialise workflows pinned to a build that no healthy host runs, and shows the wait `build <id>` on their rows in place of every other wait. `agent-loop host check` lists the same workflows and exits 1 when there are any. No workflow code changes.

## Context

- PRODUCT-SPEC FR-11 AC4 (from #537): the board shows an item, mint or plan waiting for a worker of the version it started on, naming that version (FR-12 AC5).
- TECHNICAL-SPEC §6.4 "Build wait": the worker records its build ID with its heartbeat in `hosts`; the board, when read, finds open item, mint and materialise workflows pinned to a build no healthy host runs, from Temporal's versioning info; the wait reason `build <id>` replaces every other wait, the slot and capable-host waits included; the next action is unchanged; `host check` lists the same workflows. The workflow neither detects nor records it.
- TECHNICAL-SPEC §10 `hosts` table: name, capabilities, build ID, last seen, last check. §11: `host check` is local; from 0.5.0 it lists those workflows and exits 1 when there are any; `help` still marks it "(v0.3, FR-14 AC4)".
- Plan `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md` T3, D3. #530 (T4) builds on this: a workflow whose replay fails stays pinned and shows this wait.
- Code: `internal/api/service.go` `Board` (slot and capable-host waits), `internal/api/temporal.go` `TemporalWorkflows`, `internal/projection/runs.go` `Host`, `ClaimHost`, `Hosts`, `internal/projection/db.go` schema, `cmd/agent-loop/worker.go` `recordHost`, `cmd/agent-loop/serverstart.go` (builds `api.Service`), `cmd/agent-loop/main.go` (`host` has no run function yet). `workflows.WorkerOptions` pins `ItemWorkflow`, `MintWorkflow`, `MaterialiseWorkflow` in deployment `agent-loop` with the release version as build ID.
- Rules: tests never call real Temporal (fake `Workflows`, and `go.temporal.io/sdk/mocks` for the Temporal adapter); tests named after the requirement (`TestFR11AC4_...`).

## Approach

1. **Projection.** The `hosts` table's build ID column, `build_id`, holds each build heartbeating under the host name with its last heartbeat (a JSON object of build to Unix nanoseconds), and `hosts` gets `unknown_build_seen` for heartbeats from workers that record no build (review R1, R3, D9). New databases create both columns; existing ones get them from an `ALTER TABLE` in `migrate` when they are missing. `ClaimHost` and `UpsertHost` read and write them in one write transaction, and `Hosts` returns `Builds` and `UnknownBuildSeen`. Schema version stays 1 (additive, like `rulesets`). `BoardRow` gets the item's `WorkflowID` from `items.workflow_id`.
2. **Worker.** `recordHost` passes the worker's build (`resolvedVersion()`), so every heartbeat records it.
3. **Temporal.** `Workflows` gets `Pinned(ctx) ([]PinnedWorkflow, error)`: `TemporalWorkflows` lists running `ItemWorkflow`, `MintWorkflow` and `MaterialiseWorkflow` executions through visibility, describes each, and returns those whose effective versioning behaviour is pinned in deployment `agent-loop`, with the build (a pinned override's version first, else the deployment version).
4. **Rule.** `api.Stranded(pinned, hosts, current, now)` returns the workflows whose build is not the current build and that no worker of it heartbeated within the health window. While a worker that records no build (older than 0.5.0) heartbeats, nothing is stranded.
5. **Board.** `Service` gets `BuildID` (the server's build). `Board` calls `Pinned` once, and sets `build <id>` on an item row by its workflow ID, on the minting row for `mint/<project>`, and on a plan row for `plan/<project>/<key>`, after the slot and capable-host waits, so it replaces them. A `Pinned` error leaves the board without build waits.
6. **host check.** `runHostCheck` loads the deployment config, opens the projection, dials Temporal, and prints each stranded workflow and exits 1, or prints that none waits and exits 0. Help keeps "(v0.3, FR-14 AC4)".

## Steps

- [x] 1. Projection: host builds (new and migrated databases), `Host.BuildID` through `UpsertHost`, `ClaimHost`, `Hosts`; `BoardRow.WorkflowID`. Tests first. (Reworked for review R1 and R3: each build per name in `hosts.build_id`, plus `hosts.unknown_build_seen`.)
- [x] 2. Worker records its build with each heartbeat. Test first.
- [x] 3. `api.PinnedWorkflow`, `Workflows.Pinned`, `TemporalWorkflows.Pinned` (mock client test), `Stranded`.
- [x] 4. Board shows `build <id>` (items, mint, plan rows), with precedence over the slot and capable-host waits; server passes its build. `TestFR11AC4_BoardShowsBuildWait` first.
- [x] 5. `agent-loop host check` lists the stranded workflows. Test first.

## Acceptance criteria

- With a fake Temporal client reporting an item pinned to `0.4.0` and only `0.5.0` hosts healthy, the board row shows `build 0.4.0` and `host check` lists the item. Test name: `TestFR11AC4_BoardShowsBuildWait` (FR-11 AC4 is the AC the spec assigns).
- An item pinned to the current build, or to a build a healthy host runs, shows no such wait.
- The board's other rows and the capable-host wait behave as before (existing board tests pass).

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.4 "Build wait": a workflow pinned to the server's own build never shows the build wait, even with no healthy host; it is a capable-host wait then. Why: the issue's second criterion, and the server's build is the one workers are expected to run.
- **D2** [gap] TECHNICAL-SPEC §6.4, §10 `hosts`: a worker that records no build (one older than 0.5.0) is taken to run any build, so while one has heartbeated within the health window, under any name, no build wait shows. Why: a 0.4.0 worker the owner runs to finish old items (§6.3 "Upgrades") must not leave those items shown as stranded; the alternative shows a false wait.
- **D3** [gap] TECHNICAL-SPEC §10: the `hosts.build_id` (default `'{}'`) and `hosts.unknown_build_seen` (default 0) columns are added to existing databases with `ALTER TABLE` when missing, and the projection schema version stays 1. Why: the change is additive, like `rulesets`, and a 0.4.0 binary still opens and writes the database.
- **D4** [gap] TECHNICAL-SPEC §6.4: the effective build of a workflow is a pinned versioning override's version when there is one, else the deployment version of a workflow whose behaviour is pinned. Workflows of another deployment, unversioned ones, and ones that haven't completed a workflow task (no version yet) are never stranded. Why: an override is what #530 sets, and it takes precedence in Temporal.
- **D5** [gap] TECHNICAL-SPEC §11 `Board`: when Temporal can't list or describe the pinned workflows, the board shows no build waits and the rest of the board as before; `host check` fails with exit 1 and the error. Why: the board already degrades when Temporal is down (deployment unknown), and `host check` must not say "none" when it couldn't look.
- **D6** [gap] TECHNICAL-SPEC §6.4: a materialise workflow `plan/<project>/<key>` sets the wait on the board's plan row with that key, and a mint workflow `mint/<project>` on the `minting` row. Why: those are the rows FR-11 AC1 shows for them.
- **D7** [gap] TECHNICAL-SPEC §11 `host check`: until v0.3 it does only this check. It prints one line per stranded workflow, sorted by workflow ID, indented by two spaces, with three columns aligned by padding (workflow ID, workflow type, `build <id>`), for example `  item/p/42        ItemWorkflow         build 0.4.0`, under the heading `Waiting for a build no healthy host runs:`, and exits 1; with none it prints `No workflow waits for a build: every pinned workflow's build has a healthy host.` and exits 0. It reads Temporal and the projection itself, so it works without the server, and judges against its own build. A failed lookup exits 1 with the error. `host` without `check`, or with other arguments, is a usage error (exit 2). Why: the spec names the content and exit code, not the format.
- **D9** [ambiguity] TECHNICAL-SPEC §6.4 "Build wait", §10 `hosts` (review R1, R3): §6.4 and §10 put "the build ID" in the `hosts` table, as one value per host. Workers of two builds can share a name (the default OS host name), for example an old-build worker the owner runs beside the new one as §6.3 "Upgrades" suggests, so one value per name would show a false wait. Reading chosen: `hosts.build_id` holds every build heartbeating under the name with its last heartbeat, as a JSON object of build to Unix nanoseconds; it stays in the `hosts` table. A build runs when a worker of it heartbeated within the health window (one minute). A 0.4.0 worker's heartbeat moves `hosts.last_seen` and records no build; when a 0.5.0 heartbeat finds `last_seen` newer than every build's heartbeat under the name, it saves that time in a new column, `hosts.unknown_build_seen`, so the board knows a worker of unknown build ran then (D2). Workers of different builds under one name aren't refused, since a restart after an upgrade would otherwise fail for up to a minute while the old row is still healthy. Spec edit for #543: §10's `hosts` row should read "build IDs (each build heartbeating under the name, with its last heartbeat), and when a worker that records no build was last seen", and §6.4 should say a worker records its build ID with its heartbeat beside the builds of other workers under the same name.
- **D8** [gap] TECHNICAL-SPEC §11 `host check`: `help` describes it as "List work pinned to an agent-loop version no healthy worker runs; the host bootstrap check follows (v0.3, FR-14 AC4)". Why: §11 keeps the "(v0.3, FR-14 AC4)" mark, and the command now does something before v0.3.

## Verification

Standard checks only. No live test: the live tier 1 upgrade test is #531.

## Risks and open questions

- Visibility may lag a just-started workflow by a moment; the next board read catches it.
- Temporal's versioning info is experimental API; `TemporalWorkflows.Pinned`'s mock test pins the fields it reads.

## Outcome

Done as planned. Workers record their build with each heartbeat in `hosts.build_id`, beside the other builds under the same host name (D9). `api.TemporalWorkflows.Pinned` lists the running item, mint and materialise workflows and their pinned build; `api.Stranded` applies the rule; the board puts `build <id>` on item, minting and plan rows, after the slot and capable-host waits so it replaces them; the server passes its build to the board. `agent-loop host check` is now built for this check only (D7, D8). Tests: `TestFR11AC4_BoardShowsBuildWait` and the other `TestFR11AC4_*Build*`, `TestFR11AC4_TemporalListsPinnedWorkflowsWithTheirBuild` (Temporal SDK mock client), `TestFR11AC4_HostCheck*`, and the projection tests for the build columns and their migration.

Review round 1: R1 (a 0.4.0 worker sharing a name with a 0.5.0 worker left a false `build 0.4.0` wait) led to per-build heartbeats in `host_builds` and `hosts.unknown_build_seen` (D9, D2 and D3 updated), with `TestFR11AC4_AnOldWorkerUnderTheSameNameIsAnUnknownBuild`, `TestFR11AC4_HostsRecordEachBuildUnderAName` and `TestFR11AC4_NoBuildWaitWhileAnOldWorkerSharesTheName`. R2 corrected D7's line format. No pushbacks.

Review round 2: R3 (D9 moved the build ID out of `hosts`, which departs from §6.4 and §10, under a [gap] label). Instead of relabelling it a conflict, the builds moved back into the `hosts` table: `hosts.build_id` now holds each build under the name with its last heartbeat, and the `host_builds` table is gone. D9 is an [ambiguity] (how one "build ID" column holds several builds) and states the §6.4 and §10 wording #543 should adopt; D3 updated. `TestFR11AC4_HostsRecordEachBuildUnderAName` also checks the builds are stored in `hosts.build_id`.

Deviation: none from the approach. The board describes every open pinned-type workflow on each read (one visibility list plus one describe per workflow); with WIP-sized item counts that is cheap, and it keeps the workflow out of it as §6.4 asks. No follow-up issues: the CHANGELOG entry and the GETTING-STARTED "Upgrading" section are T7 (#533).
