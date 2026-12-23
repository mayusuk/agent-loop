# Work plan: The `verifying` state and environment fixes in the item workflow

**Issue:** [#518](https://github.com/mayusuk/agent-loop/issues/518) (feature)
**Branch:** `issue/518-verifying-state`
**Base:** `origin/main`, with `issue/516-environment-image` (which holds PR #626's branch) merged in
**Status:** In progress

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

- [ ] Contract event, reason and schema
- [ ] `TrustBranch` with its conformance cases
- [ ] The core rules
- [ ] The runner's check mode
- [ ] Workflow and activities
- [ ] Queues, policy, config changes, status texts
- [ ] Docs and changelog

## Acceptance criteria

- Implement, then `verifying`, then the change opens only after the check passes.
- A failed check runs implement again in `environment_failed` mode with the exit code and the log; a pass then opens the change.
- After `max_fixes` failures the item escalates with `environment_check_failed`, and an owner resume starts the count again.
- With a contract 1.1 handler a failed check escalates with no new run.
- The count survives a restart, since it is read from the tracker's records.
- A project without `[environment]` behaves as before, and the replay tests pass.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §3.6: the worker's reason for an environment fix that replied is "an environment_failed address run must not reply (FR-5 AC9)", without "nothing was pushed". Only the starter handler adds that, because it checks before it pushes. Why: the worker reads the result after the run, which may have pushed. The gate fix's reasons already differ in this way.
