# Work plan: Trust result of another head, gate fix on a moved head, and leftover al-io directories

**Issue:** [#632](https://github.com/mayusuk/agent-loop/issues/632) (bug)
**Branch:** `issue/632-trust-result-of-another-head-gate-fix-on`
**Base:** `origin/main @ 839d95b`
**Status:** Done

## Summary

Three small bugs found around PR #629. A trust result is now used only for the commit it was made on, in the merge check and before a handler starts. A gate fix whose head moved goes back to `checking` instead of starting with the old head's failed gates. The docker runner's `al-io-*` directories of a killed worker are swept, as `al-build-*` already were.

## Context

- Specs: PRODUCT-SPEC FR-13 AC5, FR-5 AC8, FR-7; TECHNICAL-SPEC §7.2, §8.1, §8.3, §8.4.
- **Trust, root cause:** `Activities.CheckMerge` reads `CodeHost.Change` and `CodeHost.Trust` in two calls and never compared their heads. The other place with the same flaw is the pre-stage check of an implement or address run: the workflow checks the change, and the worker then prepares the tree from the branch's tip, which can be a later commit. Only runs that build the project's environment compared the two (#516 D8).
- Places that need no change: `UpdateBase` refuses any head but the one the core decided on, the merge call is pinned to the checked head, and a mint has no change.
- **Gate fix, root cause:** `runMoved` started every address run again with `planOf(r)`, which keeps `FailedGates` (R12 of PR #629's second review).
- **Directories, root cause:** `Docker.ioDir` used the fixed prefix `al-io-`, so no sweep could tell whose a directory was.

## Approach

- `CheckMerge` reads the head and the trust report again while they disagree, 3 times at most. Then it returns a transient error, which Temporal retries with backoff.
- `core.TrustReport.Head` carries the checked head to the workflow, which passes it to the worker as `StageRequest.Checked`. When the tree is at another commit, the worker makes the check itself, with the `refusedTree` of #516, and waits there for a code host that lags a push (D6).
- The worker compares a gate fix's tree with the head its gates failed on before anything else, and `runMoved` sends it through `checking` with the kept review, as `addressDone` does.
- `ioDir` names its directory after the instance, and the sweep and `Close` look at both kinds.
- Replay: no workflow schedules other commands for a recorded history. The new fields are optional activity data. An item in flight that has no checked head is checked by the worker.

## Steps

- [x] Trust: failing tests, then `CheckMerge` and the check before a handler
- [x] Gate fix: failing tests, then `runMoved`
- [x] Directories: failing tests, then the names, the sweep and `Close`
- [x] Changelog and guide

## Acceptance criteria

- The merge check never pairs one head with the trust result of another, and its rereads are bounded.
- No handler starts on a commit of the change that the trust check wasn't made on.
- A gate fix whose head moved reads the new head's gates before anything else runs.
- A sweep removes a dead worker's `al-io-*` directories and never a live worker's.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §8.3: outside an environment build too, a run that asks for the trust check starts only when a report is about its own tree's commit. When the workflow's report isn't, the worker checks again. An untrusted commit escalates as `TrustRefused`, and a head that moved again starts the run again as `RunMoved`. Why: §8.3 says this only for projects with `[environment]`, but FR-13 AC5 asks for the check before every implement and address run, and those run the commit's code.
- **D2** [gap] TECHNICAL-SPEC §8.3: outside an environment build, a tree at a later head than the run was started for goes on when that head is trusted, except for a gate fix (D4). Why: a crash rerun finds its own push there and has always gone on from it, and no other mode's input holds results read on one head.
- **D3** [gap] TECHNICAL-SPEC §8.1: when the head and the trust report still disagree after 3 reads, the merge check fails as a transient error and is retried with backoff. Why: a code host that lags catches up, and no fact may be used until it does.
- **D4** [gap] TECHNICAL-SPEC §8.3, §8.4: a gate fix runs only on the head its failed gates were read on, with any runner and whatever commit was checked. That head stays with the run through retries and crash reruns (`AddressSpec.GatesHead`), so a gate fix that finds its own push is stopped too. When the tree is at another head, no handler starts, and the item goes to `checking` with the kept review and a new deadline. The gate fix stays counted. Why: nobody has read the new head's gates, and its `gate_fix` record is already posted, from which a restart counts.
- **D5** [gap] TECHNICAL-SPEC §7.2: a run's input and result directory has the worker's instance ID in its name and is swept like a build's (#516 D12). Directories with no ID, such as those an earlier version left, are never swept. Why: nothing proves that their worker is gone.
- **D6** [gap] TECHNICAL-SPEC §6.5, §8.3: when the run's commit is the branch's tip and the code host's trust report still names another head, the worker checks again, with pauses that double up to 30 seconds, until the report is about that commit. The wait counts against the run's time limit and keeps the agent slot; at the limit the run ends as `TimedOut` and the item escalates as for any other time limit. It is never a crash, also for an environment build, which replaces the last case of #516 D8. A trust check that fails is still a host fault, and a crash after 3 tries. Why: a push followed by a slow code host is neither a lost heartbeat nor a run that couldn't be made, so it must not use up the crash reruns and escalate as `worker_lost`, and an unchecked commit must not run.

## Verification

Beyond the standard checks: `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

- #518 changes the same functions. A fix of an environment that didn't build skips the check in `environmentImage`; the new check in `runStage` covers its tree when it merges this. Its `environment_failed` runs also carry a result read on one head, so they need the answer D4 gives a gate fix.

## Outcome

As planned. `RunMoved` is in no release yet, so the changed answer to it in `runMoved` can't affect the replay of a released version's history.

Review round 1: R1 (a gate fix still ran on a moved head outside an environment build) and R2 (a late code host counted as a crash) changed the code, D2 and D4, and added D6. R4 fixed a comment. R3 was pending CI and needed no change.
