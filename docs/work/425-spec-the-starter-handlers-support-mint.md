# Work plan: Spec: the starter handlers support mint

**Issue:** [#425](https://github.com/mayusuk/agent-loop/issues/425) (feature)
**Branch:** `issue/425-spec-the-starter-handlers-support-mint`
**Base:** `origin/main @ df2cc43` (checked before branching)
**Status:** Done

## Summary

The specs now say the starter handler `agent-loop-claude` supports the mint stage: it reads the source of truth and `plans_dir`, writes the plan directory, checks it with the task-list rules, runs one fix pass, and returns `done`, `complete`, `needs_owner` or `failed`. Spec text only; the handler change is T2 onward of the plan.

## Context

- Plan `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`, task T1, Decisions D1–D6 (tracking #424).
- INTEGRATION-SPEC §12.4 (starter handlers) lists only implement and review in its example and says nothing about mint. §5.2 mint and §7 define what the worker checks.
- PRODUCT-SPEC §9 handler row says the starter handlers are "available separately", which is out of date since v0.2 plan D14, and the D38 decision doesn't mention mint.

## Approach

- INTEGRATION-SPEC §12.4: add `mint` to the profile example and a bullet describing `agent-loop-claude mint`: inputs read, files written, the self-check (key, absent directory, diff scope, `plan.md`, `ValidateTasks` with `feature`/`bug` and no external refs), the one fix pass, the results, and when it pushes. Cite the plan's D1, D2, D4, D5, D6.
- PRODUCT-SPEC §9 handler row: the starter handlers live with the core and cover all four agent stages, mint included.
- PRODUCT-SPEC D38: add the 2026-12-16 ruling citing the plan's D1, D2, D4 and D6.

## Steps

- [x] Update INTEGRATION-SPEC §12.4 and PRODUCT-SPEC §9 row and D38.

## Acceptance criteria

- INTEGRATION-SPEC §12.4 describes the mint subcommand, its self-check and its fix pass.
- The PRODUCT-SPEC D38 row no longer implies the starter handlers lack mint.
- The spec's decision lists cite this plan's D1, D2, D4 and D6.

## Decisions

- **D1** [ambiguity] PRODUCT-SPEC D38: the plan's decisions are recorded as an added owner ruling in the D38 entry (the decision list), and cited inline in INTEGRATION-SPEC §12.4 as "real-mint plan D<n>", rather than as new I-numbers. Why: they are handler behaviour under D38, not worker contract rules; INTEGRATION-SPEC already cites plan decisions inline (for example "plan D12" in §3.5).
- **D2** [gap] INTEGRATION-SPEC §12.4: the spec text also cites the plan's D5 (the handler repeats the worker's key, directory and diff checks before pushing), though the issue lists only D1, D2, D4 and D6. Why: the self-check description is incomplete without it.
- **D3** [ambiguity] INTEGRATION-SPEC §12.4, real-mint plan D4: only plan-file problems (`plan.md` not a regular file, `tasks.yaml` failing the task-list rules) get the fix pass; a bad key, an existing plan directory at the base tip, a change outside the plan directory or no commit is `failed` at once with nothing pushed (review R1). Why: matches the plan's Approach ("when the task list is invalid") and T3/T4's acceptance criteria; those failures aren't something a second plan-writing run should repair.
- **D4** [gap] TECHNICAL-SPEC §15 v0.2 row: reworded "no `mint` handler yet" as history and added that from 0.2.1 `agent-loop-claude mint` supports the stage and T6 runs step 10 live (review R2). Why: the row read as current state after this change.

## Verification

Standard checks only (docs change).

## Risks and open questions

None.

## Outcome

Done as planned: INTEGRATION-SPEC §12.4 gains the mint profile example and a Mint bullet (self-check, fix pass, results, citing real-mint plan D1, D2, D4, D5, D6); the PRODUCT-SPEC §9 handler row says the starter handlers cover mint; D38 gains the 2026-12-16 decision citing D1, D2, D4, D6. Targets the `mint-0.2.1` integration branch, not main (owner instruction: main is releasing 0.2.0). No follow-ups.

Review round 1 (PR #438): R1 led to the §12.4 wording that limits the fix pass to plan-file problems (D3); R2 led to the TECHNICAL-SPEC §15 v0.2 row update (D4). No pushbacks.
