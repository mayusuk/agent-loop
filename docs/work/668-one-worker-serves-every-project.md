# Work plan: One worker serves every project

**Issue:** [#668](https://github.com/mayusuk/agent-loop/issues/668) (feature)
**Branch:** `issue/668-one-worker-serves-every-project`
**Base:** `origin/main @ 644cc51` (checked before branching)
**Status:** Done

## Summary

One worker process serves every registered project: each project gets its own profile, tokens, adapters, workspace, activities and queues, and a project that can't be opened is skipped while the others run. The board names the hosts that couldn't load a project and why, and an item waits for a host that serves its project. A run that no worker takes gives its slot back after 5 minutes. `server start` and `worker` no longer refuse a second project. This also closes #680 and #683.

## Context

- Issue #668, T4 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md` (its D3, D4; cited here as plan D3, plan D4), and the owner's comments on it: the slot rule (#675 D17), the board's rows (#675 D3), R19 of #677, and bugs #680 and #683.
- The specs already have the behaviour (#676): PRODUCT-SPEC FR-11, FR-14 to FR-16, D54; TECHNICAL-SPEC §6.3 "A run that no worker takes", §6.4, §10 "A project that isn't loaded", §11, §13. R19 is the one point they leave open.
- Before this change `runWorker` (`cmd/agent-loop/worker.go`) opens the one project that `onlyProject` allows. Activities are named by method, so one Temporal worker can register one project's activities only. The project queues of #666 (`project/<name>/...`) are what makes a worker per project possible.
- `SetCurrentVersion` refuses a build whose workers don't poll every queue of the old build that has work (#680), and with several projects a queue of a project that no worker can load is normal.
- Not here: loading and dropping projects live, the retry of a skipped project and the settings hash (#669), two projects on one repository (#670), the hand-back of a run whose host has no Docker (#650, worked at the same time), the full docs for several projects (#672).

## Approach

- **`cmd/agent-loop`**: `workerprojects.go` opens each project on its own: profile, Keychain trust, GitHub App store, tokens, adapters, workspace, activities. The process shares the projection, the secret backend, the redactor, the runners with the Docker lock and sweep, the notifier and the Temporal client. Each project has its own Temporal workers with `ServeOnly` of that project, its own `queueSet` and its own added queues. A project that fails is printed, skipped, and recorded with every heartbeat.
- **`internal/projection`**: `hosts.projects`, a JSON object per host: when it last served each project, or when and why it couldn't load it.
- **`internal/api`**: a capable host is a healthy one that covers the capabilities and serves the project. The project line names each host that couldn't load it, and says when no healthy host has.
- **`internal/workflows`**: one small file, `untaken.go`, holds the slot of a run from the grant until `RunStage` ends, and the 5-minute limit on the activities scheduled while it is held. It has its own version guard, apart from #650's.
- **`internal/secrets`, `serverstart.go`**: the two bugs.

## Steps

- [x] 1. #683: a reference that doesn't parse isn't quoted.
- [x] 2. #680: `server start` makes the new build current while a queue of the old one has work and no worker.
- [x] 3. Projection: the hosts table records which projects a host serves and why it couldn't load others.
- [x] 4. Board: a capable host serves the project, and the project line names the hosts that couldn't load it.
- [x] 5. Worker: each project opened on its own, tested for isolation first, and the one-project limit removed.
- [x] 6. Workflows: the slot of a run ends with `RunStage`, and a run that no worker takes gives it back.
- [x] 7. Two projects at once: limits, pauses and slots, and the new history.
- [x] 8. Specs (R19) and user docs.

## Acceptance criteria

- Two projects on one worker each run a stage at the same time with their own repository, tokens and secrets, and neither project's token appears in the other's run or log.
- With one project's GitHub key missing, the other project's items run to merge, and the board names the host and the reason. That project's stages wait and use no attempt.
- The board's capable-host wait shows for a project that no healthy host serves, even when a host has the capabilities.
- Pausing one project, reaching its daily limit or its provider limit leaves the other working (FR-15 AC2).
- The deployment's `agent_runs` limit holds across both projects, and both get slots.
- An older projection database gains the new column and keeps its rows.
- From #675 D17: a slot is released as soon as `RunStage` ends, and a run that no worker takes within 5 minutes gives it back, with a version guard and a recorded history.
- From #680: `server start` of a new build succeeds while a queue of the old build has waiting work and no worker, and that work runs once a worker of the new build polls the queue.
- From #683: no error of `ParseRef` holds the value.
- The 0.5.0 and 0.6.0 histories still replay.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §6.3 "Upgrades": `server start` makes its build current also while a queue of the old build has work and no worker of the new build. Why: with several projects a queue without a worker is normal (FR-15 AC5), and Temporal's refusal would keep every project down (#680). The work waits on its queue and runs once a worker of the new build polls it.
- **D2** [gap] TECHNICAL-SPEC §10 `hosts`: `projects` holds `served` and `failed`, each in Unix nanoseconds, and the `reason` of the failure for each project. A heartbeat writes only the projects it knows of and keeps the others. An unreadable value counts as empty, is logged once, and the next heartbeat rewrites it. Why: the spec gives the content and not the form; the builds of a host work the same way (#529 D9, #596 D4). #669 can add the settings hash to an entry.
- **D3** [ambiguity] TECHNICAL-SPEC §10 "A project that isn't loaded": a host's reason shows for a minute after it was recorded, also when a worker under the same name serves the project by then. Why: two workers can share a name, and the record can't tell a second worker from one that was restarted. The project isn't said to have no host in that time.
- **D4** [gap] TECHNICAL-SPEC §10, §11: the board's reply carries the hosts' reasons as `ProjectBoard.hosts_not_loaded` (host and reason, by host name) and `no_host` when no healthy host serves the project. Why: the spec gives the text of the project line, not the reply.
- **D5** [gap] TECHNICAL-SPEC §6.4 "Loading projects", §11 `worker`: for a project it skips, the worker prints one line per problem on stderr, `agent-loop worker: project <name> not loaded: <problem>`, and records the problems joined with `; `, with every known token and secret hidden. When none loads it ends with `no registered project could be loaded`, and records nothing on the board, because it never becomes a healthy host. A Temporal worker that can't start or stops with a fatal error still ends the whole process, whichever project it was for. Why: the same words and rules as `server start` (#667 D3), and a queue that isn't polled must turn the host unhealthy (§6.4).
- **D6** [open] TECHNICAL-SPEC §7.2 "Denied reads", §7.3: a sandboxed run on the local runner can read other projects' trees, clones and run logs under the worker's cache directory, as it can read the owner's other files that aren't on the denied list. No token of another project is there: the logs are redacted and clones hold no credentials. An agent secret's name is one for the deployment, so a profile that names another project's variable gets it. Neither is changed here. Question for the specs: should the denied reads include the other projects' directories?
- **D7** [gap] 0.7.0 plan "Risks" (pollers): a worker keeps the SDK's default of 2 long polls per queue, with no cap of its own. Why: measured on a dev server, a worker with two projects and four queues held 8 long polls and used about 10 ms of CPU in 20 s.
- **D8** [gap] TECHNICAL-SPEC §6.3 "Older histories": the two steps have a version each. `untaken-run` is read when Temporal reports the 5-minute limit, and `release-slot-at-run-end` when a run ends. Why: Temporal keeps a version that was first read during a replay for the rest of the workflow run. With one version, read when a run ends, an item that moved from 0.6.0 could treat a run that no worker took as a crash. Such an item can keep the older order of the release only: its slot goes back after the run's end is recorded.
- **D9** [gap] TECHNICAL-SPEC §6.3 "Waiting for a host": before a second request the project reads every waiting `slot_released` signal, as it already does for `provider_wait`. Why: when no worker ran for a while, the release and the request reach the project in the same task. Read in the other order, the request would be granted on the old slot, and the release would then take the slot or the wait away from the run.
- **D10** [gap] TECHNICAL-SPEC §6.3 "Waiting for a host" (R19 of #677): a provider hold that refuses the second request ends the run with the result `provider_limit`, with no attempt used and no crash rerun. The run after the hold is a new run with the same attempt and its own daily-limit unit. A gate or environment fix whose record is posted stays the same fix. Why: an open row would keep the board on the capable-host wait and the worker polling a queue that nothing waits on. The day's count is rebuilt from the rows, so each row is one unit.
- **D11** [gap] TECHNICAL-SPEC §8.4 "The record": a gate fix that a hold refuses on its second request isn't counted when its record isn't posted. When it is, the fix goes on after the hold with its number, on the same head only; another head gets a new fix (#632 D4). That holds too when a limit then stops the run that goes on, or its retry or crash rerun. A run that ends in any other way ends the fix, so the next failed read counts a new one (R9, "The gate-fix count" below). No history from before this change holds such a run, so it needs no version guard (review of PR #687, R8). Why: §8.5 says this for environment fixes (#518 D7), and §8.4 said nothing, so a gate fix was counted twice (review of PR #687, R1). The same double count on the older paths, a limit that a run reports and a hold on a first request, is #688: it changes what recorded histories decide, so it needs a version guard.

## The gate-fix count

Every way the run of a gate fix can end, once a hold has refused the fix after its record (D11). `max_gate_fixes` stops the fixes in each case, because only a limit lets a fix go on without a new count, and the limits themselves wait: the provider's and the holds' waits use up `provider_wait`, and a run that the daily limit refuses doesn't start.

| The run | Then | Counted |
|---|---|---|
| is `done` with a new head, or finds that the head had moved | `checking`; with `[environment]`, `verifying` first | the next failed read is a new fix, also when the branch goes back to the old head |
| is `blocked` on a dependency that is done, or on an open one that then closes as done | `checking` on the same head | the next failed read is a new fix |
| fails, is `done` without a new head, or its result isn't allowed | a retry, then `retries_exhausted` | the same fix |
| crashes, with or without a push | a crash rerun, then `worker_lost` | the same fix |
| is refused by the daily limit, or by a hold on its first or second request | `waiting_limit`, then `checking` | the same fix on the same head, a new one on another |
| reports its provider's limit | `waiting_limit` until `provider_wait` is used up, then an escalation | the same fix on the same head, a new one on another |
| needs the owner, times out, is refused by the trust check, or is blocked on nothing or on a dropped dependency | an escalation | the owner's resume starts the count at 0 |

Around it:

| Before the run, or during a wait | Counted |
|---|---|
| A hold refuses the first run before its record, or the daily limit refuses it | not at all: it starts again with its number |
| The owner ends the provider wait | the same fix, with a new attempt count |
| A pause and its end, or the resume of an escalation | from 0 |
| The gates pass | the fix is over |

`TestFR6AC11_EveryEndOfAGateFixThatGoesOn` has each end. `TestFR6AC11_TheGateFixCountInEveryOrder` compares the core with a separate count in every order of these events up to 7 steps, and in 1,000 random runs of 80.

Not made right here, because recorded histories decide them: a fix that no hold has refused after its record, and a pause that ends while a first run waits for its admission, which can allow one fix more (both #688).

## Verification

- `wf.py verify --plan`, and `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- On Temporal dev servers that the tests start: the #680 case with two projects, one of which no worker can load, and the upgrade from 0.6.0 (`AGENT_LOOP_UPGRADE_FROM=0.6.0`).

## Risks and open questions

- #650 changes the stage run path at the same time. The slot code stays in its own file so that whoever merges second has a small conflict.

## Outcome

Done as planned. One worker opens every registered project with its own profile, tokens, adapters, trees and activities, and skips a project that it can't open. The one-project limit is gone.

- **Isolation** is tested first, in `cmd/agent-loop/workerprojects_test.go`: two projects run a stage at the same time, each with its own repository, tokens and secrets, and neither one's reach the other's run or log. What stays shared is D6.
- **Slots** are in `internal/workflows/untaken.go`: a slot goes back as soon as `RunStage` ends, and a run that no worker takes within 5 minutes gives it back and asks again. R19 of #677 is settled in TECHNICAL-SPEC §6.3 and §10 (D10). #677 stays open for R18 (#669).
- **Bugs closed:** #680 (`server start` while a queue has work and no worker of its build) and #683 (an error quoted a value that is no reference).
- **Histories:** `item_untaken_run.json` is new. The 0.5.0 and 0.6.0 corpora replay.
- **Live, on dev servers that the tests start:** the upgrade from 0.6.0, #680's case, one worker with two projects, a project with no key beside one whose item runs to its merge, and a project with no host beside one whose item merges on the deployment's only slot.
- **Until #669:** a skipped project stays skipped until the worker restarts, and a new project needs a restart of the server and the workers.
- **With #650 (PR #685):** main is merged with it. In `stageRun` its three activity calls go through `slot.execute`, so both waits of a handed-back run have the 5-minute limit and the run keeps its slot across the hand-back. Each project's activities get `onHost`. The test left over from #685 (its round 3, R3) is here: a handed-back run that times out or loses its worker.
- **No changelog entry:** `## 0.7.0` is #672's.
- **Review round 1:** a gate fix that a hold refuses on its second request is counted once (R1, D11; #688 has the older paths). New tests: a hold that refuses a gate fix, an environment fix or a mint on its second request (R2, R3), a worker that can open no project or finds the Keychain locked (R4), and the live missing-key test up to the merge (R5).
- **Review round 2:** a gate fix that goes on after a hold stays the same fix when a limit then stops that run, its retry or its crash rerun (R8, D11). New tests: the 5-minute limit on each activity it covers and on no other (R6), and each queue's worker refusing the other project's activities (R7).
- **Review round 3:** R9 came with R8's fix: a gate fix stayed kept while it ran, so one that ended as `blocked` started again with no count and no end. Now only a limit that stops a run keeps the fix, and the run carries the mark. The list of every end is under "The gate-fix count", with a test of each and of their orders.
