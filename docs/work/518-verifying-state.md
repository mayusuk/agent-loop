# Work plan: The `verifying` state and environment fixes in the item workflow

**Issue:** [#518](https://github.com/mayusuk/agent-loop/issues/518) (feature)
**Branch:** `issue/518-verifying-state`
**Base:** `origin/main @ 839d95b`
**Status:** Done

## Summary

In a project with `[environment]`, a coder's result is held until the project's own check passes in a container built from the pushed head. A failed check starts an environment fix, up to `max_fixes`.

## Context

- Spec: TECHNICAL-SPEC §8.5, §8.2 rule 1a, §8.3, §7.2 "The environment check's container", §6.4, §6.5; INTEGRATION-SPEC §3.6, §6.5, §9.8 step 3a; PRODUCT-SPEC FR-3 AC4 to AC7, FR-5 AC9. Plan: `docs/plans/2026-12-20-per-project-container-environments.md`.
- The commit under check may be hostile: nothing of it is built or run before its trust check, and its container gets no credential.
- An item in flight takes its policy when it starts, so an older one never enters `verifying` and needs no version guard.

## Approach

- `contract`: the `environment_fix` event and the `environment_check_failed` reason.
- `CodeHost.TrustBranch` in the port, both adapters, the conformance suite (C10) and INTEGRATION-SPEC §8.3.
- `internal/core/verify.go`: the held result, the check's answers, the fixes and their count, and what each hold does.
- `internal/workflows/verify.go`: the head and trust read, the check, and the post of a held result.
- `internal/runners`: a check mode of the docker runner, with no credential, no input and no `AGENT_LOOP_*` variable.

## Steps

- [x] Contract event, reason and schema
- [x] `TrustBranch` with its conformance cases
- [x] The core rules
- [x] The runner's check mode
- [x] Workflow and activities
- [x] Queues, policy, config changes, status texts
- [x] Docs and changelog

## Acceptance criteria

- Implement, then `verifying`, then the change opens only after the check passes.
- A failed check runs implement again in `environment_failed` mode with the exit code and the log; a pass then opens the change.
- After `max_fixes` failures the item escalates with `environment_check_failed`, and an owner resume starts the count again.
- With a contract 1.1 handler a failed check escalates with no new run.
- The count survives a restart, since it is read from the tracker's records.
- A project without `[environment]` behaves as before, and the replay tests pass.

## Decisions

- **D1** [open] INTEGRATION-SPEC §3.6: the worker's reason for an environment fix that replied ends with "nothing was pushed", which is wrong when the run did push: the worker reads the result after the run. The spec sets these words, so they stay until the owner decides (also #517 D11). Proposal: drop the ending in the worker, and keep it in the starter handler, which checks before it pushes.
- **D2** [gap] TECHNICAL-SPEC §8.5 "What failed means": the build's error carries `docker build`'s exit code, or -1 when `docker build` didn't fail itself (no Dockerfile, no base label). Why: the fix's input and the comments name it. A `docker build` that a signal killed, such as when the host is out of memory, is a fault of the host: no answer, and the log ends with the reason.
- **D3** [gap] TECHNICAL-SPEC §8.5: the held text is kept in the coder run's directory as `held.json`, already redacted. Why: the worker that posts it may have restarted and no longer know the run's tokens.
- **D4** [ambiguity] TECHNICAL-SPEC §8.5 "Holds": while the item is paused or escalated, a failed check starts no fix and no escalation. The result stays held, and the resume checks it again. A check that such a hold came before never started: it isn't counted as one that gave no answer, and an abort or a release still checks the result once.
- **D5** [gap] TECHNICAL-SPEC §8.5: a check that finds no branch gives no answer. A post that finds none is refused, like any post the code host refuses for good.
- **D6** [gap] TECHNICAL-SPEC §8.5: a held result that is lost or refused is made by an ordinary run of the stage, not by an environment fix.
- **D7** [gap] TECHNICAL-SPEC §8.5: a fix that a usage limit stopped goes on with its number and gets no second `environment_fix` record. Why: it hasn't been tried, so it mustn't use up `max_fixes` twice.
- **D8** [gap] TECHNICAL-SPEC §8.5: the commit that already passed isn't checked again and has no `stage_runs` row. Why: no check started.
- **D9** [ambiguity] TECHNICAL-SPEC §8.3: in a project with `[environment]`, every implement run with no change waits for the trust check of its branch, whatever its runner. Why: the core knows only that the project has an environment. A branch that doesn't exist has nothing to check.
- **D10** [gap] INTEGRATION-SPEC §9.8 step 3a: the case that dates every commit of the branch at the claim is a test of the GitHub adapter, not of the conformance suite. Why: the fake has no ruleset creation time.
- **D11** [gap] INTEGRATION-SPEC §3.6: if the check's log is gone when the fix starts, the log file says so. Why: the step and the exit code are still known, and a missing file would break the handler.
- **D12** [gap] TECHNICAL-SPEC §8.5: a held result whose item got another open change meanwhile adopts that change with the change's own head, as an implement run does.
- **D13** [gap] TECHNICAL-SPEC §8.3: an implement run with no change follows the same rules as #516's D8: its worker checks the tree's commit with `TrustBranch`, an untrusted one escalates, and a moved head starts the run again. This replaces #516's D7. `TrustBranch` gets the commit to check and names it in the report. Why: only that commit is built.
- **D14** [ambiguity] TECHNICAL-SPEC §6.3: the one-time bypass that an owner's resume of a provider-limit wait gives is "used up by the item's next admission". With a held result that admission is the environment check's, so the project gets the bypass only when the environment fix after it starts, and not at all if the check passes. Why: FR-16 AC5 lets the item's stage start despite the hold, and the check is not an agent stage. The core keeps it with the held result, so no project history changes.
- **D15** [gap] TECHNICAL-SPEC §8.3, §8.5: an environment fix runs only on the head its check failed on, with any runner, retries and crash reruns included. When the tree is at another head, such as one that an earlier attempt pushed, no handler starts and the item goes back to `verifying`. If the new head fails too, the same fix goes on with its attempt and crash counts, with no new record and the new check's log. Why: the old log says nothing about the new head, which may even pass. This is the rule that #632 D4 gives gate fixes.
- **D16** [gap] PRODUCT-SPEC FR-5 AC9, FR-6 AC11: in a project with `[environment]`, a gate fix whose head moved before it started (#632 D4) goes to `verifying` first, with no reply to post, and to `checking` once the check passes. Why: an earlier attempt of the gate fix pushed that head, and otherwise it would be reviewed and merged with no environment check.

## Verification

The standard checks, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`, and `AGENT_LOOP_LIVE=1 go test -run TestLiveD53_EnvironmentCheck ./internal/runners`, which runs checks in real containers.

## Outcome

- Built as planned. The acceptance criteria are proved in `internal/workflows/verify_test.go` and `internal/core/verify_test.go`. The replay tests pass with no version guard.
- The user guide has only what this change made wrong; #520 writes the rest.
- Review round 1: R2 (the bypass, D14), R6 (a check that never started, D4) and R8 (a killed `docker build`, D2) changed the code. R3, R4, R5 and R7 added tests, and each fails on the fault it is for. R1 was CI still running. Nothing was pushed back.
- The fault of R2 is also on `main` for a review that a provider limited: its gate check uses up the bypass. That is #637, not this change, since it affects items in flight.
- Merging #636 (#632): the worker stops both kinds of fix on a moved head in one place (`inputMoved`), an implement run with no change gets the same trust check before its handler as other runs, the fix of an environment that didn't build included, and D16 was added.
- After the round, D15 was added: until then a fix whose head had moved started with the old head's log.
