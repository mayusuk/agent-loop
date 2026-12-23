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
- **D3** [conflict] TECHNICAL-SPEC §8.5: an owner's commit on top of a coder's unchecked commit carries it to the review and the merge, although D1 keeps the owner's own push out of the check. Owner: 2026-12-23, check the branch if it still contains a coder's unchecked commit; without such a commit, the owner's own pushes still get no check. "Still contains" is read from git (D16). The review keeps its kind, `owner_push`.
- **D4** [gap] TECHNICAL-SPEC §8.5: such a commit is held with nothing to post, under the stage `address`, whichever stage pushed it, since it has a change by then. A pass goes on to `checking` with the review the item was heading for. An abort or a release drops it with no check, since there is nothing to post.
- **D5** [gap] TECHNICAL-SPEC §8.4, §8.5: the check comes after the round-allowance check and before the gates are read. An address or implement run that comes next starts first: its own result is checked.
- **D6** [gap] TECHNICAL-SPEC §6.3: the head read and the rule of D14 are behind `workflow.GetVersion("coder-push-read")`, asked once when an item workflow in a project with an environment starts (`Policy.NoPushCheck`). Why: no release has items with an environment yet, but a build of `main` can, and a recorded head move must decide as it did. An item that started before keeps the old behaviour to its end.
- **D7** [conflict] TECHNICAL-SPEC §8.5 "A lost result": only the workflow knows which commits are unchecked, so an item released and claimed again reviewed an unchecked head, against FR-3 AC4. Owner: 2026-12-23, when an item is claimed again, check its pull request's latest commit if no review covers it yet, also when the owner opened the pull request. Readings: "claimed again" is a claim number above 1 (TECHNICAL-SPEC §6.1), so it includes an item whose workflow was lost. "A review covers it" is what §8.2 rule 4 uses to choose the next stage: the latest review record that isn't stale is of that commit. A stale review doesn't count (FR-4 AC3), and neither does a manual one (FR-7 AC9). The rule holds until one pass, also for a change found or reopened later in that claim. An item's first claim, and a project without `[environment]`, are as before.
- **D8** [gap] TECHNICAL-SPEC §6.4: which queues items in progress use. Owner: 2026-12-23, workers also poll those queues, only for sets their own capabilities cover. The worker reads the sets from `stage_runs` (runs that haven't ended and have no host), at its start and on each 15 s heartbeat. Why: the set is already recorded there for the board (#525 D9), so no workflow changes, and an item's next run shows up when it starts to wait. A row left by a terminated workflow costs one idle poller. An added queue is dropped once no run waits on it (review R3), and a run in progress on it goes on: the added Temporal workers have a stop timeout longer than any stage.
- **D9** [gap] TECHNICAL-SPEC §6.4, §13: which runner such a run gets. The specs settle it: `stages.<stage>.runner` is a worker key, so it is the worker's profile's. Two rules keep the run off a weaker sandbox. A retired set needs `docker` too once a stage of the profile uses it. And a worker whose stages differ from the profile on disk adds no queue, since a set it doesn't know may belong to an item newer than its profile. For the same reason it stops polling the queues it added once its profile is outdated (review R3). It looks every 15 s, so a run that starts to wait within that time can still be taken under the old runner. The profile's own queues are as before: after a reload without a restart, a run there uses the old runner until the worker restarts (§13).
- **D10** [gap] TECHNICAL-SPEC §6.4 "Capable-host wait": the board counts `docker` for a retired set by the same rule, so it names what the item waits for. It doesn't show that a worker's profile is outdated: the worker's log does.
- **D11** [conflict] TECHNICAL-SPEC §6.4, PRODUCT-SPEC FR-14 AC2: when only some stages moved to Docker, a worker without `docker` still polls `cap:agent` for the others, so it can take an older item's stage that moved. That run can't start without Docker and fails; it doesn't run on a weaker sandbox. This was so before. Owner: 2026-12-23, accepted for now. FR-14 AC2 and §6.4 say so, and #650 has the fix: the worker hands the run back without using an attempt, and the workflow queues it again with `docker`.
- **D12** [conflict] INTEGRATION-SPEC §3.6: "The worker and the starter handler use the same words". Owner: 2026-12-23, the worker's reason for an environment fix that replied no longer ends with "nothing was pushed", and the starter handler keeps the words, because it checks before it pushes (#517 D11, #518 D1).
- **D13** [open] INTEGRATION-SPEC §5.2: it says the worker's reason for a gate fix that replied ends with "; nothing was pushed" too, but `contract/validate.go` never had that ending. Left as it is: the ruling is about §3.6. Proposal: correct §5.2 to the code.
- **D14** [gap] TECHNICAL-SPEC §8.5: a coder's push can land after the read of D2 (review R1). One rule covers it: every commit the core takes for a coder's is unchecked until it passes, wherever the core learns of it, and D47 already says which head moves are the coder's. An owner's push while the item runs is the coder's under D47, so it is checked too. A lost run's push that lands while the item is paused or escalated is the owner's under D47 and isn't, unless D3 applies. A run with a change also counts the head when it isn't the one the core started the run with (review R12), and a run that is refused before it starts reports such a head too. The loop's own conflict-free base merge is excluded, as §8.5 says. With no change there is no head move to hear of, so an implement run after the claim's first counts a commit it finds on its branch.
- **D15** [gap] TECHNICAL-SPEC §8.5 "Closing": a dropped held result's commit stays unchecked (review R2), so an adopted or reopened change with it is checked. For a run that closing the change stopped, the item keeps the head it knew then, and a reopened change with another head is checked. An owner's push between the close and the reopen can't be told apart, so it is checked as well: the ruling of D1 puts the coder's commit first, and a check too many costs only its time.
- **D16** [gap] TECHNICAL-SPEC §8.5: how the loop tells whether a head contains a coder's unchecked commit (review R11, D3). The core has no git, and the feed lists every commit of a push, possibly after a resume, so an event alone can't say whether a commit is new. With an unchecked commit known, the item goes to `verifying`, and the worker compares histories before it builds anything (activity `CoderCommits`). The coder's part of a push is what the owner's and the loop's own heads, the last passed head and the base branch don't contain. All of the owner's and the loop's heads count, because a late feed event can name an older one last (review R17). If the head has any of it, the head is checked; if not, the item goes on to `checking`. So R11's owner push gets no check, because the owner's head contains every commit the feed lists late. An owner's push on top of a coder's commit gets one. A force-push that removes a coder's push gets none, and one that leaves its first commit gets one. Commits are compared by SHA, so when the owner rebases, squashes or amends the coder's unchecked commits, the result counts as the owner's own push and gets no check, unless one of the coder's own commits is left (review R16). When the coder's commit can't be fetched any more, the head is checked, for D15's reason: a check too many costs only its time. The cost is a short stay in `verifying` when nothing needs a check.

## Verification

`GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...` besides the standard checks. The histories are recorded on a local Temporal dev server.

## Risks and open questions

None that block.

## Outcome

Review round 1: R1 and R2 led to the one rule of D14 and D15, R3 to dropping added queues, R8 to no check of a cut-short commit under an abort or a release, R7 and R9 to tests. R4 (D7), R5 (D3) and R6 (D11) waited for the owner's ruling.

Review round 2: the owner ruled on D3, D7 and D11 on 2026-12-23. D3 and D7 are built, and D11 is accepted for now (#650). R11 led to D16, R12 to the head a rerun starts on, R13 to tests of the added workers, and R14 to the rule in the log. A random walk over the core with a model of git (`internal/core/pushwalk_test.go`) looks for a coder's commit that reaches a review or a merge unchecked, a check that nothing needs, and an item stuck in `verifying`. It found the force-push that removes only part of a push, and a coder's commit learned of while the worker looks.

Review round 3: R15 restored `fork_change` for a fork's change whose head moves in `checking`, a regression of this branch. R16 is written down in D16, §8.5 and the guide, with no change of behaviour. R17 keeps every head known to be the owner's or the loop's: the walk over 110,000 seeds with 200 steps then finds nothing, where 60,000 seeds with 160 steps found two unneeded checks before. R18 added the missing edges to the state diagram.

A cut-short coder run's commit is read from the branch by the item workflow, kept in the item state and checked before its gates are read. Workers add the queues of waiting runs on each heartbeat. The worker's wording changed; `handlers/` didn't.

The environment guide came with #520. Its workaround for #639 is replaced by what #650 leaves.
