# Work plan: A project removed from the deployment keeps its workflow, and the worker runs it with the new project's adapters

**Issue:** [#477](https://github.com/mayusuk/agent-loop/issues/477) (bug)
**Branch:** `issue/477-a-project-removed-from-the-deployment`
**Base:** `origin/main @ 11c60df` (checked before branching)
**Status:** Done

## Summary

A worker runs every activity on the `core` queue with the one project's adapters it was built with, so a `ProjectWorkflow` left running after its project was removed from `deployment.toml` acts through the new project's tracker and code host. Now every activity a project, item, mint or materialise workflow schedules carries its project's name, and a worker refuses, non-retryably, an activity of a project it doesn't serve. `server start` refuses to start while a removed project's `project/<name>` workflow runs, and the new `agent-loop project remove <name>` stops a project's workflows and removes its entry from the deployment config (TECHNICAL-SPEC §6.1 "Project scoping", §11; PRODUCT-SPEC FR-15 AC3, D49 (f); 0.5.0 plan D9).

## Context

- **Root cause.** `cmd/agent-loop/worker.go` builds one `*workflows.Activities` for `onlyProject(dep)` and registers it on every queue it polls. Activities are registered by method name and their inputs (`PollRequest`, `MarkerRequest`, plain `string` item IDs and so on) carry no project. So an activity task from any workflow on `core` runs against that project's adapters, whichever workflow scheduled it. Neither `server start` nor `worker` looks for running workflows of unregistered projects, and there is no supported way to stop them short of the Temporal CLI.
- **Reproduction.** In the testsuite, a `ProjectWorkflow` whose config names project `mdtoc-e2e`, on a worker built for `mayusuk-focus`, runs its `Poll` activity against `mayusuk-focus`'s fake tracker. The test in step 1 asserts that the activity is refused and the adapters aren't called; it fails on the base.
- **Every workflow knows its project.** `ProjectInput.Config.Name`; `ItemInput`, `MintInput` and `MaterialiseInput` carry `Settings.Project` (set by the project workflow when it starts them). The workflow IDs name it too: `project/<p>`, `item/<p>/<n>` (`core.ClaimFor`), `mint/<p>`, `plan/<p>/<plan>`. `DeploymentWorkflow` (`deployment`) belongs to no project.
- **Replay.** The Go SDK matches a replayed `ScheduleActivityTask` command to its event by activity ID and type only (`internal_task_handlers.go` `isCommandMatchEvent`), not by input or header, so a header added to every activity changes no command and needs no `workflow.GetVersion`. The recorded histories (no header) must still replay with the interceptor installed, and a new history recorded with it must replay too (TECHNICAL-SPEC §6.3 "Workflow code changes").
- **What a refusal does to the stale workflow.** The workflows already treat a failed activity as they do today: `ProjectWorkflow` logs a failed `Poll` and goes on, and fails when `DailyRuns` fails, so in the step 1 test the stale project workflow ends failed at its first pass without touching the other project. Nothing is retried, since the error is non-retryable.
- **Deployment slots.** `DeploymentWorkflow` keeps the slots a project holds until the project releases them or registers again with `Fresh` (work plan #161 D6). A terminated project's slots would stay held, so `project remove` frees them.
- **Specs.** TECHNICAL-SPEC §6.1 "Project scoping", §11 rows for `project remove` and `server start`; PRODUCT-SPEC FR-15 AC3 and D49 (f). GETTING-STARTED says nothing about removing a project (the issue's "Also").

## Approach

**Project scope interceptor (`internal/workflows/scope.go`).** One `interceptor.WorkerInterceptor`:
- Workflow side: `ExecuteWorkflow` reads the project from the workflow's input; the outbound `ExecuteActivity` and `ExecuteLocalActivity` set the header `agent-loop-project` to it. `WorkerOptions` installs it, so the server's workflow worker sets it on every activity.
- Activity side, only when built with the projects a worker serves (`ServeOnly(opts, projects)`): before an activity runs, its project is the header, or else the project its workflow ID names (activities scheduled by an earlier build). A project the worker doesn't serve is refused with a non-retryable `ForeignProject` application error, logged with the workflow ID and activity type. An activity of a workflow that names no project (the deployment workflow) runs as before.
- `cmd/agent-loop/worker.go` builds its options with `ServeOnly(opts, []string{name})`.
- The replay test replays with the interceptor installed; a new history, recorded with it, joins the corpus.

**`server start`.** Before the workflow worker starts, list the open workflows (`ExecutionStatus = 'Running'`), pick the `project/<name>` IDs whose project isn't registered, and refuse to start, naming each and `agent-loop project remove <name>`. The listing is behind a small interface so it is tested with a fake.

**`agent-loop project remove [--config <path>] [--yes] <project>`.** Loads the deployment config (the project need not be registered), lists the project's open workflows (`project/<p>`, `item/<p>/…`, `mint/<p>`, `plan/<p>/…`), says what it will stop and that the entry will be removed, and asks. On yes it terminates the project workflow first, then the others; tells the deployment workflow the project's run is gone so its slots are freed; removes `[projects.<name>]` from the config as text, leaving the rest; and prints what it did and that the server and workers need a restart. Nothing is written to the tracker or repository.

**Docs.** GETTING-STARTED gets "Remove a project".

## Steps

- [x] Failing test: a project workflow's `Poll` for an unserved project runs on the worker's adapters (`TestFR15AC3_WorkerRefusesForeignProjectActivity`)
- [x] Scope interceptor: header from the workflow input, refusal on the activity side, workflow-ID fallback; installed by `WorkerOptions`, `ServeOnly` in `worker`; scenario harness runs with `ServeOnly("p")`
- [x] Replay: replay the corpus with the interceptor, record and add a history with the header
- [x] `server start` refuses while an unregistered project's workflow runs
- [x] `project remove`: list, ask, terminate, free slots, remove the config entry
- [x] GETTING-STARTED: removing a project; usage text

## Acceptance criteria

From the specs (the issue defers to them):
- A worker never runs one project's activity with another project's tracker, code host or credentials: an activity for a project it doesn't serve is refused, non-retryably, and logged (FR-15 AC3, TECHNICAL-SPEC §6.1).
- Every activity a project, item, mint or materialise workflow runs carries the project's name (§6.1).
- `server start` lists the running `project/<name>` workflows of unregistered projects and refuses to start while there are any, naming each and `agent-loop project remove <name>` (§6.1, §11).
- `agent-loop project remove <name>` asks before it stops anything, stops the project's workflows (project, items, mint, plans), removes `[projects.<name>]` from the deployment config, says what it stopped, and never writes to the tracker or repository (§11, FR-15 AC3).
- Recorded histories still replay (§6.3).
- GETTING-STARTED says how to remove a project (issue, "Also").

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §6.1 "carries the project's name in its input": the name is carried in the activity's Temporal header `agent-loop-project`, which a worker interceptor sets on every activity from the workflow's input (`ProjectInput.Config.Name`, `Settings.Project`), not as a field added to each request type. Why: it reaches every activity, including those whose argument is a plain string, a new activity can't leave it out, and headers aren't compared on replay. Local activities aren't scoped: they run in the workflow's own process (the server), never on a worker, and none is used.
- **D2** [gap] TECHNICAL-SPEC §6.1: an activity with no project header (scheduled by an earlier build, including retries of one in flight across the upgrade) is scoped by the project its workflow ID names (`project/<p>`, `item/<p>/<n>`, `mint/<p>`, `plan/<p>/<plan>`). An activity whose workflow ID names no project (the deployment workflow) runs. In `project/<p>` and `mint/<p>` IDs the rest of the ID is the name, slashes and all; in item and plan IDs it is everything before the last slash, since an item ref (a GitHub issue number) and a plan key (`[a-z0-9-]{1,64}`, INTEGRATION-SPEC §5.2) hold none. So `item/acme/web/3` belongs to `acme/web`, not `acme` (review R6). A tracker whose item refs hold a slash would need another separator. `server start`, the worker and `project remove <p>` all read workflow IDs with this one parser, so the command `server start` names always finds the workflows (review R4). Why: an activity keeps the header it was scheduled with, and the issue's stale `Poll` was one scheduled before the change.
- **D3** [gap] TECHNICAL-SPEC §6.1: the refusal is a non-retryable application error of type `ForeignProject`: "activity <type> of workflow <id> is for project <p>, and this worker serves <q>: remove the project with agent-loop project remove <p>, or start a worker for it". The worker logs it at error level.
- **D4** [gap] TECHNICAL-SPEC §6.1, §11 `server start`: the check runs once Temporal answers and before the server's workflow worker starts. It lists the running workflows and takes the `project/<name>` IDs whose name the deployment config doesn't register. The refusal (exit 1) names the config file and, for each, "project/<name>: stop it with agent-loop project remove <name>", then "then start the server again".
- **D5** [gap] TECHNICAL-SPEC §11 `project remove`: "stops" is a Temporal terminate with the reason `agent-loop project remove`, the project workflow first, then its items, mint and plans in ID order. A workflow that ended in the meantime counts as stopped. Why: cancelling would run the workflows' cleanup activities, which no worker serves once the project is removed, and stopping the project workflow first means it starts nothing new.
- **D6** [gap] TECHNICAL-SPEC §11 `project remove`: it lists what it will stop and remove and says the tracker and repository aren't changed, then asks "Remove it? [y/N]". Only y or yes goes ahead; anything else prints "Nothing changed." and exits 1. `--yes` doesn't ask, as `init --yes` doesn't.
- **D7** [gap] TECHNICAL-SPEC §11 `project remove`: the entry is removed as text: the `[projects.<name>]` header (bare, "basic" or 'literal' key) and its lines up to the next table, keeping the comments just before that table. The edit is checked before anything is stopped: if the project would still be registered afterwards (written another way, such as a dotted key) or the result wouldn't load, the command stops nothing, leaves the file as it was and says to remove the entry by hand, then run it again (review R3).
- **D8** [gap] TECHNICAL-SPEC §11 `project remove`: the project need not be registered (the issue's case: then it only stops the workflows), and a registered project with nothing running only loses its entry. A project that is neither registered nor running is an error (exit 1, "nothing to remove"). It needs Temporal and changes nothing if it can't reach it. It ends by saying to restart the server and every worker.
- **D9** [gap] TECHNICAL-SPEC §6.2, §11: after stopping the workflows, `project remove` sends the deployment workflow its existing register signal for `project/<name>` with `Fresh`, which frees the agent-run slots the project held (work plan #161 D6). Why: a terminated project never releases them, and the other projects would lose them for good.
- **D10** [open] TECHNICAL-SPEC §6.2: the deployment workflow keeps a removed project's ID in its project list, so a later pause change logs that it couldn't tell it. Dropping it needs an unregister signal, a workflow change this issue doesn't need.
- **D11** [open] TECHNICAL-SPEC §10 (#477 "Also"): a tracker cursor `conflict` that can't clear is retried on every pass with no owner notice. Filed as #550.

## Verification

- The step 1 test fails on the base and passes after step 2.
- `TestT16_ReplayRecordedHistories` replays every history, old and new, with the interceptor installed.
- `wf.py verify --plan`.

## Risks and open questions

- Visibility on `temporal server start-dev` (SQLite) supports `ExecutionStatus = 'Running'`; the ID filtering is done in Go so no `STARTS_WITH` support is needed.

## Outcome

Done as planned. The scope interceptor (`internal/workflows/scope.go`) sets the `agent-loop-project` header on every activity from the workflow's input and, in `agent-loop worker` (`ServeOnly`), refuses another project's activity with a non-retryable `ForeignProject` error. `TestFR15AC3_WorkerRefusesForeignProjectActivity` failed on the base (the stale `mdtoc-e2e` workflow read `mayusuk-focus`'s feed 121 times and moved its item to merge) and passes now. The scenario harness runs every workflow test with a worker scoped to project `p`, and the replay test replays all 16 earlier histories (no header) and the new `item_claim_to_merge_scoped.json` (recorded with the header on a dev server) with the interceptor installed. No `workflow.GetVersion` was needed: the header changes no command.

`server start` refuses while an unregistered project's `project/<name>` workflow runs (`cmd/agent-loop/projectremove.go`), and `agent-loop project remove` stops a project's workflows, frees its deployment slots and removes its config entry. GETTING-STARTED has "Remove a project" and a troubleshooting row.

Deviation: none from the approach. Follow-ups: #550 (the cursor conflict retried forever, the issue's second "Also"); D10 is left open for the spec issue.

Review round 1 (PR #552): R1 added a test that the refusal is logged at error level with the project and workflow. R2 added tests for a failed dial, listing, stop and deployment signal. R3: `project remove` now checks the config edit before it stops anything (D7). R4: `server start` and `project remove` read project workflow IDs the same way, so a name with a slash works (D2). R5 fixed a decision reference. The coverage pass added tests that the header reaches the worker and wins over the workflow ID, for an unscoped worker, for `ServeOnly` replacing the scope, and for config failures. The unused local-activity hook was removed (D1). No pushbacks.

Review round 2: R6 (removing `acme` also stopped `acme/web`'s items and plans) fixed. Item and plan IDs now name the project before their last slash, and `project remove` uses the same parser as `server start` and the worker (D2). `server start` matches `project/<name>` IDs exactly, so it had no prefix problem.
