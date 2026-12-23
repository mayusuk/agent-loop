# Work plan: A pushed head can reach review without an environment check when a limit or pause delays the coder's rerun

**Issue:** [#640](https://github.com/mayusuk/agent-loop/issues/640) (bug)
**Branch:** `issue/640-a-pushed-head-can-reach-review-without`
**Base:** `origin/main @ b43028b` (checked before branching)
**Status:** Done

Also covers [#639](https://github.com/mayusuk/agent-loop/issues/639), and the decisions left open in [#625](https://github.com/mayusuk/agent-loop/issues/625) (D11) and [#633](https://github.com/mayusuk/agent-loop/issues/633) (D1).

## Summary

In a project with `[environment]`, a commit that a coder run pushed before it was cut short now gets the environment check before it is reviewed. A worker also polls the queues that runs in progress wait on, so an item no longer waits forever after its stages move to Docker. And the worker's reason for an environment fix that replied no longer says that nothing was pushed.

## Context

- Spec: TECHNICAL-SPEC §8.5, §8.2, §8.4, §6.4, §13 "Takes effect"; INTEGRATION-SPEC §3.6; PRODUCT-SPEC FR-3 AC4 to AC7, FR-5 AC9, FR-6 AC10, FR-14 AC2.
- **#640, root cause:** only a valid `done`, or a gate fix whose head moved, leads to `verifying`. A run that pushed and ended in any other way leaves its head in the item, and `nextStage` (§8.2 rule 4) sends an unreviewed head to `checking`.
- **#639, root cause:** a run goes to the queue of the capabilities its item started with, but a worker polls only the sets of the profile it read at its start.
- An item workflow that is running must replay. The histories in `internal/workflows/testdata/histories` show it.

## Approach

- `internal/core`: the item state remembers the commit a cut-short coder run pushed (`Unchecked`). Entering `checking`, and starting a review, send that commit to `verifying` first, as a held result with nothing to post that keeps the review.
- `internal/workflows`: after a coder run that ended with no held result, the item workflow reads the branch's head and gives the core the pushed commit, behind `workflow.GetVersion`.
- `internal/projection`, `cmd/agent-loop/worker.go`: at its start and on every heartbeat, a worker reads the capability sets of the runs that wait for a host, and starts polling the queues it may take.
- `internal/api`: the board judges a queued run by the same rule.
- `contract/validate.go`: the worker's words for an environment fix that replied.

## Steps

- [x] #640: record the history of a cut-short run on the code before the change
- [x] #640: the core rule, tests first
- [x] #640: read the pushed head in the workflow, with the version gate and both histories
- [x] #639: the queues of waiting runs, tests first, and the board
- [x] #625 D11, #633 D1: the worker's words
- [x] Specs, docs and changelog

## Acceptance criteria

- #640: a commit pushed by an implement, `findings` or gate-fix run that was then cut short by a provider limit, the daily limit, a pause or a crash gets the environment check before its gates are read for a review, and before any review or merge.
- #640: an owner's own push gets no environment check from this rule.
- #640: histories recorded before the change replay.
- #639: an item whose stages used `cap:agent` when it started goes on after every stage moved to Docker, on a worker with `agent,docker`, and its run uses the profile's docker runner. A worker without `docker` doesn't take it, and the board says what the item waits for.
- #625, #633: the worker's reason is `an environment_failed address run must not reply (FR-5 AC9)`.

## Decisions

- **D1** [conflict] TECHNICAL-SPEC §8.5: "Nothing else does" lets a commit from a cut-short coder run reach review and merge with no environment check, against the reason FR-3 AC4 gives for the check. Owner: 2026-12-23, such a commit also gets the environment check, so it can't reach review or merge unchecked, and an owner's own push stays out of it.
- **D2** [gap] TECHNICAL-SPEC §8.5: the commit is the branch's head read when a coder run ended in anything but a held result, if the run didn't start on it. So the rule also covers `failed` with its retries used up, `needs_owner`, `blocked`, the time limit, the fourth crash, and a run that finds a pull request opened by hand from its own branch. Why: each leaves a pushed commit that the next stage would review.
- **D3** [ambiguity] TECHNICAL-SPEC §8.5: the rule is about that commit only. When the owner pushes on top of it while the item is stopped, and its check hasn't started, the head is the owner's and gets no check, although it contains the coder's commit. Once the check has started, FR-3 AC7 holds as for any held result: the branch's current head is checked. Why: the ruling keeps an owner's own push out, and D47 already tells whose push it is.
- **D4** [gap] TECHNICAL-SPEC §8.5: such a commit is held with nothing to post, under the stage `address`, whichever stage pushed it, since it has a change by then. A pass goes on to `checking` with the review the item was heading for. An abort or a release drops it with no check, since there is nothing to post.
- **D5** [gap] TECHNICAL-SPEC §8.4, §8.5: the check comes after the round-allowance check and before the gates are read. An address or implement run that comes next starts first: its own result is checked.
- **D6** [gap] TECHNICAL-SPEC §6.3: the head read is behind `workflow.GetVersion("coder-push-read")`. Why: no release has items with an environment yet, but a build of `main` can, and without the read the core decides as before.
- **D7** [open] TECHNICAL-SPEC §8.5 "A lost result": only the workflow knows the commit. An item that is released, or whose workflow is lost, and is then claimed again reviews an unchecked head, as §8.5 already says for a lost workflow.
- **D8** [gap] TECHNICAL-SPEC §6.4: which queues items in progress use. Owner: 2026-12-23, workers also poll those queues, only for sets their own capabilities cover. The worker reads the sets from `stage_runs` (runs that haven't ended and have no host), at its start and on each 15 s heartbeat. Why: the set is already recorded there for the board (#525 D9), so no workflow changes, and an item's next run shows up when it starts to wait. A row left by a terminated workflow costs one idle poller.
- **D9** [gap] TECHNICAL-SPEC §6.4, §13: which runner such a run gets. The specs settle it: `stages.<stage>.runner` is a worker key, so it is the worker's profile's. Two rules keep the run off a weaker sandbox. A retired set needs `docker` too once a stage of the profile uses it. And a worker whose stages differ from the profile on disk adds no queue, since a set it doesn't know may belong to an item newer than its profile. A queue it already polls is as before: after a reload without a restart, a run there uses the old runner until the worker restarts (§13).
- **D10** [gap] TECHNICAL-SPEC §6.4 "Capable-host wait": the board counts `docker` for a retired set by the same rule, so it names what the item waits for. It doesn't show that a worker's profile is outdated: the worker's log does.
- **D11** [open] TECHNICAL-SPEC §6.4: when only some stages moved to Docker, a worker without `docker` still polls `cap:agent` for the others, so it can take an older item's stage that moved. That run can't start without Docker and fails; it doesn't run on a weaker sandbox. This was so before.
- **D12** [conflict] INTEGRATION-SPEC §3.6: "The worker and the starter handler use the same words". Owner: 2026-12-23, the worker's reason for an environment fix that replied no longer ends with "nothing was pushed", and the starter handler keeps the words, because it checks before it pushes (#517 D11, #518 D1).
- **D13** [open] INTEGRATION-SPEC §5.2: it says the worker's reason for a gate fix that replied ends with "; nothing was pushed" too, but `contract/validate.go` never had that ending. Left as it is: the ruling is about §3.6. Proposal: correct §5.2 to the code.

## Verification

`GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...` besides the standard checks. The histories are recorded on a local Temporal dev server.

## Risks and open questions

None that block.

## Outcome

A cut-short coder run's commit is read from the branch by the item workflow, kept in the item state and checked before its gates are read. Workers add the queues of waiting runs on each heartbeat. The worker's wording changed; `handlers/` didn't.

The environment guide in `docs/GETTING-STARTED.md` is left to #520: its workaround for #639 goes away.
