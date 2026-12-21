# Plan: Release 0.5.0: safe upgrades and live profile changes

**Status:** Issues created
**Base:** `origin/main @ 99c0c44`
**Tracking issue:** #526

## Goal

An owner can upgrade agent-loop and change a project's profile without touching Temporal. After `brew upgrade` and a server restart, every in-flight item, mint and materialise run moves to the new build and keeps running (#510). Every release is tested against the work the previous release leaves in flight (#511). A profile change takes effect on restart or with `agent-loop project reload`, and the board shows which config a project is running with (#480, #523, #524, #525). Alongside: a worker never runs one project's work with another project's adapters (#477), stages can pass allowed flags to their agent CLI (#479), and the small bugs found on Focus and in the 0.4.0 release gate are fixed (#498, #509, #470). Twice in the week before this plan (2026-12-17 and 2026-12-20, on mayusuk/Focus) the owner had to run a manual Temporal procedure to unblock items. After 0.5.0 neither should happen.

This is release 0.5.0, not a PRODUCT-SPEC §12 milestone. Per-project container environments (#512, PR #522) follow as 0.6.0.

## Context

- **Worker versioning.** `internal/workflows/worker.go` registers `ItemWorkflow`, `MintWorkflow` and `MaterialiseWorkflow` as `VersioningBehaviorPinned`, and `ProjectWorkflow` and `DeploymentWorkflow` as `AutoUpgrade`, in worker deployment `agent-loop` with the release version as build ID. TECHNICAL-SPEC §6.3 ("Workflow code changes") says only that changes are guarded with worker versioning. Nothing moves pinned workflows when the build changes, so after an upgrade they get no workflow tasks and the board still shows them as normal (#510).
- **Replay tests.** `TestT16_ReplayRecordedHistories` replays the hand-recorded histories in `internal/workflows/testdata/histories/` (16 files, unversioned). Nothing records histories with the previous release's code (#511).
- **Profile changes.** `cmd/agent-loop/serverstart.go` `startServerWorkflows` starts `ProjectWorkflow` with `WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING`, so a running project keeps its first config through continue-as-new (`internal/workflows/project.go`). Only the deployment limit is signalled (`SignalLimits`, #161 D4). #523 holds the owner's rulings D-a to D-c. #524 (restart applies config) and #525 (`project reload`) implement them. #480's ask for waking `waiting_limit` items when the limit is raised, and for showing the running config, is covered by neither, so T6 covers it.
- **Projects.** `cmd/agent-loop/worker.go` binds activities to the one registered project (`onlyProject`). Project activities such as `PollRequest` carry no project name (#477).
- **Release gate.** TECHNICAL-SPEC §14: a `v0.Y.0` release needs live tiers 0, 1, 2 and 4 (#392). Tier 1 (`TestLiveTemporal_*`) runs against a real `temporal server start-dev` with the worker-versioning dynamic config. `docs/RELEASING.md` lists the release steps.
- **Handlers.** `agent-loop-claude` builds `claude` arguments in `handlers/internal/claude/claude.go` (`Args`). The setup hook `<program> init --check` (INTEGRATION-SPEC §3.5) is the only handler hook besides the stages.
- **Rules.** Specs are the source of truth (PRODUCT-SPEC wins). `internal/core` imports only the standard library and `contract/`. Tests are named after requirements, and never call GitHub or real Temporal without `AGENT_LOOP_LIVE=1`. Workflow changes need `workflow.GetVersion` and replay histories. Changes to `.github/workflows/` need the owner's approval.
- **Sources read:** PRODUCT-SPEC §6, FR-8, FR-11, FR-15, FR-16, §11, §12; TECHNICAL-SPEC §6.1 to §6.4, §11, §13, §14, §15; INTEGRATION-SPEC §2, §3.5; docs/GETTING-STARTED.md; docs/RELEASING.md; `internal/workflows/worker.go`; the open issues, in particular #470, #477, #479, #480, #498, #509, #510, #511, #523 to #525, and the spec follow-ups listed in T2.

## Approach

**Move pinned workflows on start (#510, owner decision).** When `server start` comes up on build B, it lists open item, mint and materialise workflows pinned to any other build. For each, it fetches the history and replays it against B's registered workflows with Temporal's replayer. When the replay passes, it moves the workflow to B with a pinned versioning override, logs a decision and prints a line. When the replay fails, it leaves that workflow where it is and prints it with the event that diverged and what the owner can do (D2). The board shows any workflow pinned to a build with no live worker as waiting, with the build named, and `host check` reports it too. So a stranded item is never shown as normal again.

**Prove it every release (#511).** Each release records a corpus of histories with its own code, covering every state an item, mint, materialise, project or deployment workflow can stop in, under `testdata/histories/<version>/`. CI replays the previous release's corpus against the current code. A tier 1 release-gate test builds the previous release from its tag, starts work on it, stops it in those states, starts the current build and drives every item to merge or escalation. It fails if any item stops getting workflow tasks.

**Profile changes.** #524 sends the profile's server settings to a running project with a `config` signal on every `server start`, and #525 adds `project reload`. T6 adds what #480 asked for that those two don't cover: a raised daily limit wakes items waiting on it, and the board shows the running config's hash and when it was applied, with `project reload --dry-run` listing what differs from the file.

**The rest.** #477 makes activities carry their project, so a stale workflow can't use another project's adapters. #479 passes allowed `claude` flags through the stage's `command`. #498, #509 and #470 are small bug fixes. T1 records the decisions these issues need in the specs. T2 folds the open spec follow-ups from 0.4.0 and earlier. T7 writes the docs and changelog and runs the release.

**Order.** T1 first: every behaviour change waits for its spec. #510's tasks (T3, T4) come before the other workflow changes (#524, T6), so the 0.4.0 → 0.5.0 upgrade itself is covered: the move runs in 0.5.0's `server start`, which is what owners upgrade to.

**Already filed, part of this release** (not recreated as tasks; the tracking issue lists them):

| Issue | Kind | Depends on |
|---|---|---|
| #524 Restart applies the profile's server settings | bug | T1 (#523) |
| #525 `agent-loop project reload` | feature | #524 |
| #477 Activities carry their project; worker refuses foreign work | bug | T1 |
| #479 Pass allowed agent CLI flags per stage | feature | T1 |
| #498 Follow-up rows link to the finding | bug | — |
| #509 Test driver retries on contents API 409/5xx | bug | — |
| #470 Hook tests isolate `PATH` | bug | — |

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.3 "Workflow code changes", PRODUCT-SPEC (new upgrade AC under FR-12): on start, the server moves every open item, mint and materialise workflow pinned to another build to the current build. It moves one only after its recorded history replays without error against the current code, and does it with a pinned versioning override. Owner decision 2026-12-20 (#510): move them, not drain them or switch to AutoUpgrade.
- **D2** [gap] TECHNICAL-SPEC §6.3: a workflow whose replay fails is left pinned to its build. The server still starts and moves the others. It prints the item, the build, the event that diverged and the owner's options (run the old build's worker until the item ends, or abort the item), notifies the owner once per workflow and build, and the board shows the item as waiting. Why: refusing to start would stall every project for one item, and the item can't run on the new build anyway.
- **D3** [gap] PRODUCT-SPEC FR-11, TECHNICAL-SPEC §6.4: an item, mint or materialise run pinned to a build that no healthy host is running shows the wait reason `build <id>` on the board, in place of its other wait. `host check` lists such workflows. Why: #510 found the board showing stranded items as normal.
- **D4** [gap] TECHNICAL-SPEC §14: upgrade compatibility is N-1. Release X.Y must take over every workflow the previous release left open. Upgrades that skip a release aren't supported, and the changelog says to upgrade through each minor release. Why: #511 asks for at least N-1, and each N-1 step chains.
- **D5** [gap] TECHNICAL-SPEC §14: the corpus is kept in `internal/workflows/testdata/histories/<version>/`. A recorder test (build tag `recordhistories`) writes it, and `scripts/record-histories.sh <tag>` runs that test in a worktree of the tag. For 0.4.0, the script copies the recorder into the v0.4.0 worktree. No 0.4.x is released for it. Making a release records the corpus for the new version (docs/RELEASING.md), and the release test fails when the previous version's corpus is missing.
- **D6** [gap] TECHNICAL-SPEC §14: the upgrade scenario is `TestLiveTemporal_Upgrade` in live tier 1. It needs a real Temporal dev server with worker versioning and fake adapters, not GitHub, and tier 1 runs for every minor release (#392). It builds the previous release's `agent-loop` from its tag.
- **D7** [gap] PRODUCT-SPEC FR-16 AC4: a raised daily limit, from the project's profile (restart or reload) or the deployment's `[limits]`, wakes items in `waiting_limit` for the daily limit, as the day boundary does. A lowered limit applies only to stages that haven't started. From #480.
- **D8** [gap] PRODUCT-SPEC FR-11: the board shows, per project, a short hash of the running server config and when it was applied. `agent-loop project reload --dry-run` lists the server and worker settings that differ between the profile file and the running config, and changes nothing. From #480 ("a drift is visible").
- **D9** [gap] PRODUCT-SPEC FR-15, TECHNICAL-SPEC §6.1 (#477): every project activity's input carries the project name. A worker refuses, non-retryably, an activity for a project it doesn't serve, and logs it. `server start` lists running project workflows of projects that aren't registered and refuses to start until they're stopped. `agent-loop project remove <name>` stops a project's workflows and removes it from `deployment.toml`. Why: the issue's second option keeps the worker safe however the stale workflow got there, and FR-15 needs it. The first option needs a supported way to clear the stale workflow without Temporal.
- **D10** [gap] TECHNICAL-SPEC §7.2, handlers README (#479): `agent-loop-claude <stage> -- <claude flags>` accepts only an allow list: `--model`, `--fallback-model`, `--effort` and `--append-system-prompt`, each with its value. Any other flag fails the run before `claude` starts, naming the flag. Adding a flag to the list takes a handler release. Owner decision 2026-12-20 (an allow list, not a deny list).
- **D11** [gap] INTEGRATION-SPEC §3.5 (#479): a new optional handler hook, `<program> check-args <stage> <args...>`, runs on the owner's machine like `init --check`. It exits 0 to accept, 64 when the handler has no such hook, and any other code to refuse, with the reason on stderr. `project validate` and `init` run it for each stage's `command`. This is a hook, not a contract change, so the contract version stays 1.1. Why: the core can't know a handler's flags, and the issue asks for refused flags to be reported before any run.
- **D12** [gap] #479 questions 2 and 3: there's no profile-level default for agent flags, so each stage's `command` carries its own. `agent-loop-claude` doesn't report the `claude` version in this release. Why: this keeps the profile and the contract unchanged, and the allow list (D10) makes version checks less urgent.
- **D13** [ambiguity] #480, #523 to #525: #523 is folded into T1, and #480 closes once #524, #525 and T6 merge. Why: #480's expected behaviour is split across those three.
- **D14** [conflict] TECHNICAL-SPEC §13 "Takes effect", PRODUCT-SPEC FR-12 AC5: §13 lists `stages.<stage>.contract` as a worker key, but the address stage's contract sets whether items get gate fixes in the server's `ProjectConfig`, so the server reads it. By PRODUCT-SPEC precedence it takes effect on a server restart or reload (#524 D8); §13 must name `stages.address.contract` as a server-read key, next to the mint stage's command. Filed in #545; the owner has not ruled yet.

## Out of scope

- Per-project container environments (#512 to #521, PR #522) and building the base image in CI (#455). These are 0.6.0.
- Upgrades that skip a release (D4).
- Watching the profile file for changes (#523 D-c).
- Apple Developer ID signing (#138), and the self-hosted macOS CI runner (#393, whose PR #395 was closed). The owner decides separately whether to revive or close #393.
- The PRODUCT-SPEC §12 v0.3 milestone (several projects, a remote server). #477 only makes the worker safe for it.

## Risks and open questions

- Temporal's versioning override is a public preview API. T4 must pin the SDK and server behaviour it relies on, and the tier 1 test (T5) must fail if the override stops working.
- The v0.4.0 code may not build the recorder unchanged (D5). The recorder must use only APIs that 0.4.0 already has, or the script patches the worktree, and T5 notes which.
- #524 and T6 change `ProjectWorkflow`. They must land after T3 and T4 and be guarded with `workflow.GetVersion`, or the 0.5.0 corpus won't replay in 0.6.0.
- Live tier 2 flakes (#509, #384) could still fail the gate. Fix #509 before the gate run.

## Tasks

### T1: Spec: safe upgrades, profile changes, project scoping and agent flags (#527)
Docs only. Record #523's rulings D-a to D-c and this plan's D1 to D13 in the specs, then close #523. PRODUCT-SPEC: an upgrade AC under FR-12 (D1, D2), the `build <id>` wait in FR-11 and §6 (D3), the raised-limit wake in FR-16 AC4 (D7), the running-config display in FR-11 (D8), project scoping and `project remove` in FR-15 (D9), and the profile-change AC with D-a to D-c, all in the decision list. TECHNICAL-SPEC: §6.3 "Workflow code changes" with the move-on-start procedure (D1, D2), §6.2 for the `config` signal, §6.4's capable-host paragraph reworded as #523 asks, §11 for `project reload [--dry-run]` and `project remove`, §13 with a "takes effect" column, §14 for N-1 compatibility, the corpus and the tier 1 upgrade test (D4 to D6), and §7.2 for the agent-flag allow list (D10). INTEGRATION-SPEC §3.5: the `check-args` hook (D11, D12).

**Depends on:** —

**Acceptance criteria:**
- Every decision D1 to D13 and #523 D-a to D-c appears in the spec section it cites, with its issue or plan reference.
- TECHNICAL-SPEC §13's key table has a "takes effect" value (server restart or reload, or worker restart) for every key.
- TECHNICAL-SPEC §14 names `TestLiveTemporal_Upgrade` in tier 1 and the corpus path.
- `sh scripts/validate-plans.sh` and the doc tests pass. #523 is closed by the PR.

### T2: Specs: fold the 0.4.0 gates follow-ups and the older release-gate follow-ups (#528)
Docs only. Fold each `spec` follow-up's decisions into the spec section it cites, as #464 to #468 did after 0.3.0: #490, #492, #494, #496, #499, #501, #503, #505 and #507 (the gates-before-review plan), and #349, #384, #396 and #405 (release-gate and live-flake details). Close each follow-up in the PR. For #393's follow-up #394: PR #395 was closed without merging, so close #394 as its body says.

**Depends on:** —

**Acceptance criteria:**
- Each listed follow-up's decisions are in the cited spec section, or the PR says why one is dropped.
- #507 D4's open point (no PRODUCT-SPEC §11 step for gate fixes) is either given a §11 step or recorded as open in PRODUCT-SPEC §16 or the equivalent open-questions list.
- The PR closes #349, #384, #394, #396, #405, #490, #492, #494, #496, #499, #501, #503, #505 and #507.

### T3: Show items pinned to a build that no worker runs (#529)
In `internal/api` and `internal/projection` (board) and `cmd/agent-loop` (`host check`): find open item, mint and materialise workflows whose pinned build has no healthy host. Use Temporal visibility (the deployment version search attribute) or `DescribeWorkflowExecution`, and the `hosts` table's build per worker. Record each worker's build ID with its heartbeat if it isn't recorded yet. The board's row for such a workflow shows the wait `build <id>`, which takes precedence over the other waits (D3). `host check` lists them. No workflow code changes.

**Depends on:** T1

**Acceptance criteria:**
- With a fake Temporal client reporting an item pinned to `0.4.0` and only `0.5.0` hosts healthy, the board row shows `build 0.4.0` and `host check` lists the item. Test name: `TestFR11_BoardShowsBuildWait` or the FR the spec assigns.
- An item pinned to the current build, or to a build a healthy host runs, shows no such wait.
- The board's other rows and the capable-host wait behave as before (existing board tests pass).

### T4: Move pinned workflows to the current build when the server starts (#530)
In `cmd/agent-loop/serverstart.go`, with a helper in `internal/workflows` (for example `upgrade.go`): before the project workflows start, list open `ItemWorkflow`, `MintWorkflow` and `MaterialiseWorkflow` executions pinned to another build ID in deployment `agent-loop`. For each, fetch the history, replay it with `worker.NewWorkflowReplayer` against the current build's registrations, and on success call `UpdateWorkflowExecutionOptions` with a pinned versioning override to the current build. Log a decision and print `moved <workflow> from <old> to <new>`. On a replay failure, leave the workflow, print it with the diverging event and the owner's options, and notify once per workflow and build (D2). Make the step idempotent, so a second start moves nothing twice. Closes #510.

**Depends on:** T1, T3

**Acceptance criteria:**
- Temporal testsuite or dev-server test: an item started on build A and blocked on a signal is moved to build B on start, and then gets workflow tasks and reacts to the signal. Name the test after the upgrade AC that T1 adds.
- A history that fails replay against B is not moved. The start prints the item and the event, the owner gets one notification, and the board shows `build A` (T3).
- A second `server start` on B makes no further override calls and sends no notifications.
- Mint and materialise workflows are moved the same way as items.
- `ProjectWorkflow` and `DeploymentWorkflow` (AutoUpgrade) are never overridden.

### T5: Previous-release history corpus, cross-version replay, and the tier 1 upgrade test (#531)
Covers #511 (close it with this PR). Add a recorder test in `internal/workflows` (build tag `recordhistories`) that drives fake-adapter scenarios to every stop state #511 lists: implementing, in_review, addressing, checking, merging, escalated (round limit, gate failed), paused, waiting_limit, waiting for a slot, a mint in progress, a plan in `materialise_escalated`, and just before continue-as-new. It writes each history to `internal/workflows/testdata/histories/<version>/`. Add `scripts/record-histories.sh <tag>`, which runs the recorder in a worktree of the tag (copying the recorder in where the tag lacks it, D5), and record the 0.4.0 corpus. Extend the replay test to replay every corpus version back to N-1 (D4). Add `TestLiveTemporal_Upgrade` to live tier 1 (`tools/release-gate`, D6): build the previous release from its tag, start items on it against a dev server, stop it in the corpus states, start the current build's server and worker (which runs T4), signal the items (resume, remove `needs-owner`, pause, abort) and drive them to merge or escalation. Update docs/RELEASING.md so making a release runs `record-histories.sh` for the new version. Extend the release test that checks `CHANGELOG.md` sections to check that the previous version's corpus exists.

**Depends on:** T4

**Acceptance criteria:**
- `internal/workflows/testdata/histories/0.4.0/` holds a history for every listed state, and the replay test replays them all on the current code.
- Removing a `workflow.GetVersion` guard from an existing change makes the replay test fail and name the history and event (shown in the PR with a throwaway commit or a test).
- `TestLiveTemporal_Upgrade` passes on the dev server, and fails when T4's move is disabled (an item stops getting workflow tasks).
- The release test fails when the previous version's corpus directory is missing.

### T6: A raised daily limit wakes waiting items, and the board shows the running config (#532)
Covers the parts of #480 that #524 and #525 don't. In `internal/workflows/project.go`, when a `config` signal (#524) or `limits` signal raises the daily agent-run count or spend limit, wake every item waiting in `waiting_limit` for the daily limit, through the same path as `DayBoundary` (D7). Guard it with `workflow.GetVersion` and add a replay history. In the projection and board, show per project a short hash of the running server config and when it was applied (D8). Add `--dry-run` to `agent-loop project reload` (#525) to list the differences between the profile file and the running config, without signalling. Close #480 when this merges.

**Depends on:** #524, #525

**Acceptance criteria:**
- Temporal testsuite: an item in `waiting_limit` (daily limit) starts its next stage after a config signal that raises `daily_agent_runs`, with no day boundary. A lowered limit doesn't stop a running stage (FR-16 AC4).
- The same for a raised deployment limit through `SignalLimits`.
- The board shows the config hash and applied time, and both change after a reload.
- `project reload --dry-run` prints the changed keys, sorted into server and worker settings, and sends no signal (API test with a fake workflow client).
- Replay tests pass for histories recorded before the change, including the 0.4.0 corpus.

### T7: Docs, changelogs and the 0.5.0 release (#533)
Write the 0.5.0 sections of `CHANGELOG.md` and `handlers/CHANGELOG.md`, and set `Release` in `handlers/cmd/agent-loop-claude/main.go` to `0.5.0`. In docs/GETTING-STARTED.md, add short sections on "Upgrading" (what `server start` does with in-flight items, the `build` wait, N-1, upgrade through each minor release), "Changing the profile" (restart and `project reload`, and which settings need a worker restart), and "Removing a project" (`project remove`). In handlers/README.md, document the agent-flag allow list and `check-args`. Record the 0.5.0 history corpus (T5) and run the release gate for `v0.5.0`, including the tier 1 upgrade test.

**Depends on:** T2, T5, T6, #477, #479, #498, #509, #470

**Acceptance criteria:**
- Both changelogs have a `## 0.5.0` section listing every issue in this release, with the upgrade note "upgrade through each minor release".
- The guide's new sections are linked from its contents, and any example commands pass the doc tests.
- `internal/workflows/testdata/histories/0.5.0/` exists.
- The release gate run for `v0.5.0` passes tiers 0, 1, 2 and 4, and its report lists `TestLiveTemporal_Upgrade`.
