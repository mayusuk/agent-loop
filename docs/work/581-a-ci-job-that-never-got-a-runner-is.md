# Work plan: A CI job that never got a runner is treated as a failed gate: it starts a coder run and then waits for the owner

**Issue:** [#581](https://github.com/mayusuk/agent-loop/issues/581) (bug)
**Branch:** `issue/581-a-ci-job-that-never-got-a-runner-is`
**Base:** `origin/main @ ad4cbbf` (checked before branching)
**Status:** Done

## Summary

A required CI job that never got a runner was read as a failed gate: it cost a coder run that found nothing to fix, and then waited for the owner. Now the code host reports it as `not_started`, and the loop runs the job again itself, bounded and without an agent run, in `checking` and in `merging`. When it can't, it escalates with `gate_not_started` and a link to the job.

## Context

- Specs: PRODUCT-SPEC FR-6 AC11, D48; TECHNICAL-SPEC §8.1, §8.4, §9, §10, §13; INTEGRATION-SPEC §6.5, §8.3, §9.1, §9.7, §11, §12.2.
- Root cause: `checkRunState` (`internal/adapters/github/gates.go`) maps every completed run that isn't `success`, `neutral` or `skipped` to `Fail`, and `gateFailed` and `mergeChecked` in the core treat every `Fail` as the code's.
- #587 (#539) is in the base. It added rule 5 to §8.4 and handled replay by letting `Decide` act only on new fields of an activity's result; this change does the same.
- What GitHub reports, read from the real runs named in the issue and from cancelled runs:

  | Case | Runs | Job | Run and check suite |
  |---|---|---|---|
  | No runner took the job | Focus 50885432403, 50887048197 and 50938268918; agent-loop 50964145264 (attempt 1) | `cancelled`, runner 0, no steps | `failure` |
  | Cancelled while queued | Focus 50940801214, 50394017620; agent-loop 50959154034, 50952977570 | `cancelled`, runner 0, no steps | `cancelled` |
  | Cancelled after it started | Focus 50399355509, 50227851850; agent-loop 50961539151 | `cancelled`, a runner, steps | `cancelled` |

- What a rerun does (GitHub's REST and Actions docs, checked against attempt 2 of agent-loop 50964145264): the run keeps its ID and check suite and gets a new attempt; the job and its dependents run again; the other jobs keep their result, but every job gets a new ID and check run. Up to 30 days after the run and 50 times.

## Approach

- Port: gate state `not_started`, `GateResult.RerunRef`, `CodeHost.RerunGate`. GitHub adapter, stub, fake, the dry run's recording adapter and conformance case C28.
- Core: `internal/core/gatererun.go`, used by `gatesChecked` and `mergeChecked`; action `RerunGate`, event `GateRerun`, state `GateReruns`.
- Token use `loop-rerun`, issued on first use, in a client of its own that only `RerunGate` has.
- Profile key `max_gate_reruns`; an optional-permission warning in `project validate` and a note in `init`.
- R10 and R11 from #587: the `base_update_limit` text and the upgrade note.

## Steps

- [x] Specs
- [x] Port, adapters, stub and conformance C28
- [x] Core rule 4a and `merging` cause 5a
- [x] Activity, workflow, texts and scenarios
- [x] Rerun token, profile key, `validate` and `init`
- [x] Docs and changelog; R10 and R11

## Acceptance criteria

- A job with no steps in a run that wasn't cancelled is `not_started`; one cancelled after it started stays `fail`.
- It is run again with no agent run and no gate fix, in `checking` and in `merging`, at most `max_gate_reruns` times.
- Reruns used up, or no permission: `gate_not_started`, naming the gate and linking to its job, with no agent run.
- On the base tip it isn't a failure.
- A crash between the rerun and its record doesn't run the job twice.
- An installation without `actions: write` keeps working; `validate` and `init` say what is missing, not as an error.
- Histories and states recorded by 0.5.0 replay and decode.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §8.3: a never-started job is a fifth gate state, `not_started`, with a `RerunRef`. Why: a flag on `fail` would be missed by any code that looks only at the state. Results recorded before say `fail` and are decided as they were, and every new field is `omitempty`, so nothing needs a `workflow.GetVersion` guard (as #539 did). The history corpora check it.
- **D2** [ambiguity] INTEGRATION-SPEC §9.7, issue "no runner assigned and no steps": the adapter reads the check run's step count and its check suite, not the job's `runner_id`. Why: the job endpoint needs `actions: read`, which installations don't have, and detection must work without a new permission. A job that got a runner always has the "Set up job" step, so no steps means no runner.
- **D3** [gap] INTEGRATION-SPEC §9.7: a run cancelled by a person or a concurrency group is told apart by the run's own conclusion, `cancelled` against `failure`. Its never-started job is `not_started` with no `RerunRef`: the loop doesn't run it again, and escalates at once. Why: rerunning would work against the person or the group; a coder run would find nothing to fix, as nothing was tested. If another job of that run failed, the run says `failure` and the job is run again; the bound covers that. A run cancelled because of a push is not such a case: D20.
- **D4** [gap] INTEGRATION-SPEC §9.7: while the workflow run is still going, the gate is `pending`. Why: GitHub refuses to rerun a job of an unfinished run, and the run's conclusion isn't known yet.
- **D5** [gap] INTEGRATION-SPEC §9.7: a job with no steps and the conclusion `failure` (a spending limit, a rejected environment, a broken `runs-on`) counts as never started too. Why: nothing was tested, and the coder can't fix any of them (its token can't change workflows), so the reruns and then the owner are right.
- **D6** [gap] INTEGRATION-SPEC §9.1: the loop identity reruns jobs, with a token of its own that has only `actions: write`. Why: no handler ever gets a loop token, while the coder and reviewer apps issue handler tokens; and `actions: write` also cancels, deletes and dispatches runs, so the everyday loop token shouldn't carry it. It is issued on first use: GitHub refuses a token with a permission the installation lacks, which would otherwise stop the worker at start.
- **D7** [gap] INTEGRATION-SPEC §9.1, §12.2: `init` creates new loop apps with `actions: write`, the owner sees it in the prompt and on GitHub's page, and the release gate's loop manifest has it too. For an existing app without it, `validate` warns (`app_permission_optional`) and `init` prints a note that isn't drift. The release gate's app check doesn't ask for it.
- **D8** [gap] TECHNICAL-SPEC §8.4: `max_gate_reruns`, default 2, 1 to 10, counted per gate on one head since the last owner resume (or the end of a pause). Why: like `max_gate_fixes`; a lost job takes GitHub 15 minutes to give up, so two reruns end well inside the 2 hour limit. Not granting the permission is the way to turn reruns off.
- **D9** [gap] TECHNICAL-SPEC §9, §10: the count lives in the workflow state only, as for base updates from `checking` (#539 D8), and no record is posted for a rerun. A new claim starts it again. Why: the workflow history survives a crash, and a comment for each rerun would be noise.
- **D10** [gap] TECHNICAL-SPEC §9: a repeated rerun is recognised on GitHub, not by a record: the job was run again if its run has a higher attempt than the job or isn't completed. The core also keeps the last job it ran again, and waits while the code host still shows that one. So neither a lost answer nor a lagging read starts a second rerun. The rerun is counted when the code host has taken it. What remains: if a person reruns another job of the same run and the read still shows the old attempt, the loop takes its own job as run again, and that costs one rerun of the count.
- **D11** [ambiguity] TECHNICAL-SPEC §8.4: the rule is 4a, and `merging`'s is cause 5a, with no renumbering. Why: rules 5 to 7 were renumbered by #539 a day ago, and decision logs and code name them.
- **D12** [gap] TECHNICAL-SPEC §8.4: a gate that really failed comes first. Rule 4a comes before the conflict rule (5). Why: a run that exists can be run again although the change conflicts, and if another gate is missing because of the conflict, rule 5 follows on the next read.
- **D13** [gap] TECHNICAL-SPEC §8.4: a rerun doesn't move the deadline, and at the deadline a never-started job escalates with `gate_not_started`.
- **D14** [gap] TECHNICAL-SPEC §8.4: one job is run again at a time, with `POST /actions/jobs/{id}/rerun`. Why: the issue names it, GitHub refuses a second one while the run is going, and `rerun-failed-jobs` would also repeat jobs that really failed.
- **D15** [open] INTEGRATION-SPEC §9.7: a required gate that only collects other jobs' results (`needs` with `if: always()`) starts and fails when one of them never got a runner, so it is still a failed gate.
- **D16** [open] INTEGRATION-SPEC §9.7: GitHub doesn't document which permission the GraphQL `steps` field needs. It was read here with the owner's token on public repositories. If a private repository refuses it to the loop token, the gate stays `fail`, as before this change, and the worker logs it.
- **D17** [gap] INTEGRATION-SPEC §11: C28 can't be scripted on GitHub, so the live run records that and passes, as C10's owner case does.
- **D18** [ambiguity] PRODUCT-SPEC FR-6 AC11, D48 "no gate is ever re-run": amended by D52 for never-started jobs only. The issue records the owner's agreement.
- **D19** [ambiguity] #587 review R10: the `base_update_limit` text also covers a change that is only behind its base, since `merging` escalates with the same reason for both.
- **D20** [gap] TECHNICAL-SPEC §8.4 "A moved head": when a gate failed or never started, the activity reads the change's head after the gates and reports a new one (`GatesChecked.Moved`), and the merge check reads all its facts again. Why: a push makes a concurrency group cancel the old head's run, and the gates can be read before the feed reports the push (review R1). It covers failed gates too, because a running job cancelled the same way started a gate fix for a head that was gone. GitHub's pull request can show the old head for a moment after a push, which matters both ways. Right after the loop's own push it could show the head before the one checked: so when it shows another head, the tip of its branch decides, and the item never goes back (review R7). A fork's branch isn't read, and for a branch that is gone the pull request's head stands. What remains is the other way: when the pull request still shows the checked head, a push isn't seen yet. The tip isn't read then, since the core would get ahead of the pull request, which the trust check and the merge check read. Focus's group took 8 seconds to cancel the old run, by which time the pull request has caught up.
- **D21** [gap] TECHNICAL-SPEC §8.4, INTEGRATION-SPEC §8.3, §9.7: a rerun of a job whose commit is no longer the head of the change's branch is dropped (`ErrHeadMoved`): not sent, not counted, no escalation, and the new head's gates are read (review R2). What remains: GitHub's rerun has no "only if the head is" condition, so a push in the moment between the check and the request still gets the old job run again. In a repository whose concurrency group cancels older runs, that can cancel the new head's run: as a failed gate if it had started (one gate fix), otherwise as `gate_not_started`. Moving the check into the request isn't possible.
- **D22** [gap] INTEGRATION-SPEC §6.5: a `gate_not_started` escalation carries its causes (`used_up`, `refused`, `cancelled`, `deadline`), and the comment explains each, whatever the rerun count (review R4). The record in the marker is unchanged.

## Verification

The history corpora of earlier releases replay in `internal/workflows` (part of the standard checks). No rerun was sent to GitHub.

## Risks and open questions

D15 and D16. The first real rerun on Focus will show whether the loop token can read `steps` there; Focus is public, where any token can.

## Outcome

Done as planned. `RerunGate` was also added to the dry run's recording adapter, which would otherwise have sent it.

Review round 1: R1 to R5 all led to changes (D20 to D22; R3 is one more condition in rule 4a). Nothing was pushed back.

Review round 2: R6 added the push scenarios for a job that was already running, in `checking` and in `merging`, and a failed gate in `merging` with no push. R7 led to a change: the branch tip decides (D20). R8 is about CI and needed no change here.
