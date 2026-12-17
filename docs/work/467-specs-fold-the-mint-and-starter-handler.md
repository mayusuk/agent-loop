# Work plan: Specs: fold the mint and starter-handler follow-ups

**Issue:** [#467](https://github.com/mayusuk/agent-loop/issues/467) (feature)
**Branch:** `issue/467-specs-fold-the-mint-and-starter-handler`
**Base:** `origin/main @ 3a5c564` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #432, #437, #442, #447, #449, #456 and #461 (the real-mint plan and its tasks #425 to #431) into the specs. Docs only: INTEGRATION-SPEC §5.2 and §12.4, TECHNICAL-SPEC §3.1 and T10, PRODUCT-SPEC §12, and a note under the real-mint plan's T5.

## Context

The real-mint plan (`docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`) shipped as 0.3.0. Its T1 (#425) already wrote the plan's main decisions into INTEGRATION-SPEC §12.4 and PRODUCT-SPEC D38. The handlers' agent-draft format lives in `handlers/docs/agent-draft.md` (TECHNICAL-SPEC §3.1 layout). Earlier fold: #266 (PR #267).

## Approach

Each entry is written into the section it cites, or marked as already covered:

- **#432** (real-mint plan): D1, D2, D4, D5, D6 already in INTEGRATION §12.4 Mint and PRODUCT D38. D3 added to TECHNICAL §3.1 (`contract/` includes `contract/tasklist`). D7 added to §12.4 Mint (open issues through `gh issue list`, as data only). D8 already in TECHNICAL §14 tier 4 row and the release-gate paragraph ("real-mint plan D8"). D9 already in §12.4 ("from 0.3.0"), D38 and TECHNICAL §12 v0.2 row; PRODUCT §12 now also says 0.3.0 is not the v0.3 milestone.
- **#437** (#425): D1 is how #425 recorded the plan's decisions (D38 owner ruling, inline "real-mint plan D<n>" in §12.4); already applied, no change. D2 already applied (§12.4 cites real-mint plan D5).
- **#442** (#426): D1, D2, D3 are already in `handlers/docs/agent-draft.md` ("mint `done` and `complete`", Rules, the files table with `proposal-body.md`); §12.4 Mint now states them and points there. D4 added to §12.4 Prompts (mint run facts, `--skill`). D5 added to §12.4 Mint (repository instructions, hand-written plan directories, commit only under the plan directory).
- **#447** (#427): D1, D2, D3 added as §12.4 Mint details (base tip ref, commits counted from the base tip, HEAD must build on the workspace head). D4 added to §5.2 mint (the worker's `plans_dir` reading) and referenced from §12.4.
- **#449** (#428): D1 to D6 added as §12.4 Mint details (committed tree at HEAD, `tasks.yaml` file problems in the fix pass, fix-pass prompt, fix-run draft and re-check, summed usage, failure reason).
- **#456** (#429): D1, D2 are fixtures of the handlers' live smoke test; no spec section covers handler live-test fixtures, so they are recorded under the real-mint plan's T5, the place they cite.
- **#461** (#431): D1 added to §12.4 after the profile example (README profile and `TestI12_4_ReadmeProfileHasMint`). D2 added to PRODUCT §12 (0.3.0 is not the v0.3 milestone; already in `CHANGELOG.md` 0.3.0), including that `docs/GETTING-STARTED.md` keeps its "v0.2" milestone references (lines 3, 131, 173, 218), which need no change. D3 added to TECHNICAL T10 (the guide's Docker example names the newest release's base image; `docs/GETTING-STARTED.md` already uses `0.3.0`).

## Steps

- [x] Edit the specs and the real-mint plan's T5
- [x] Verify

## Acceptance criteria

- Every decision in the listed issues is reflected in the specs, marked as covered, or listed as a question for the owner.
- `wf.py verify --plan` passes.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

None. No decision in the listed issues changes product behaviour beyond what an owner ruling or the spec already settled, so there are no questions for the owner.

## Outcome

Done as in Approach. All seven spec issues are fully folded. Filed #470: two `cmd/agent-loop` hook tests fail when `agent-loop-claude` is installed on `PATH` (found while running the checks; not fixed here).

Review round 1: R2 (PRODUCT §12 note said "its features") led to a change: the note now names the v0.3 milestone's features and says the guide keeps its "v0.2" milestone references; the work plan records that part of #461 D2. No pushbacks.
