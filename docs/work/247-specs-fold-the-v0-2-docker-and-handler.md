# Work plan: Specs: fold the v0.2 Docker and handler spec follow-ups #202, #213, #195, #219, #232, #198, #180

**Issue:** [#247](https://github.com/mayusuk/agent-loop/issues/247) (feature)
**Branch:** `issue/247-specs-fold-the-v0-2-docker-and-handler`
**Base:** `origin/main @ db20aa6` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #202, #213, #195, #219, #232, #198 and #180 into TECHNICAL-SPEC (T10, §3.1, §6.5, §7.2, §7.3, §15) and INTEGRATION-SPEC (§3.5), as the merged code on `main` behaves. Docs only: no code change.

## Context

Follows #170 / PR #171. Decisions were checked against `internal/runners/docker*.go` (labels, `SweepInterval`, `ProxyStartLimit`, `--network none`, `.starting` lock files), `images/base/`, `.github/workflows/base-image.yml` and the handlers' imports test. The user-facing side is already in GETTING-STARTED §7.

## Approach

| Issue | Decision | Where |
|---|---|---|
| #202 | D1, D2 | TECHNICAL-SPEC §7.3 |
| #202 | D3 to D7, D12, D13 | TECHNICAL-SPEC §7.2 "The docker runner" |
| #202 | D8 | TECHNICAL-SPEC §6.5 |
| #202 | D9 | TECHNICAL-SPEC §7.2 (capability) |
| #202 | D10 `[open]` | resolved by #213, recorded in §7.2 "Skip-permissions" |
| #202 | D11 `[open]` | resolved by #219, recorded in §7.2 "Sweep" |
| #213 | D1 | already in INTEGRATION-SPEC §3.1, §3.5 and TECHNICAL-SPEC §7.2 reserved variables, skipped |
| #213 | D2 to D4 | TECHNICAL-SPEC §7.2 "Skip-permissions" |
| #195 | D1 to D4, D6 | TECHNICAL-SPEC T10 and §15 "Base image" (D4 cites §7.2 but went to T10) |
| #195 | D5 | already in TECHNICAL-SPEC §13 and INTEGRATION-SPEC §13, skipped |
| #219 | D1 to D7 | TECHNICAL-SPEC §7.2 "Sweep" |
| #232 | D1 to D3 | TECHNICAL-SPEC §7.2 "Sweep" |
| #198 | D1, D7 | already in INTEGRATION-SPEC §3.5 and §12.2/§12.4, skipped |
| #198 | D2, D3, D4, D5, D6 | INTEGRATION-SPEC §3.5 (wording added). D2 to D4 cite §12.2 step 6, but went to §3.5, since step 6 points there and already had the outcome codes; D5 ("not configurable in this release") is in the Time limit row |
| #198 | D8 | skipped: handlers changelog detail, not spec |
| #180 | D1, D2, D9 | already in TECHNICAL-SPEC §15 "Starter handlers", skipped |
| #180 | D3 | TECHNICAL-SPEC §15 "Starter handlers" (release title, footer and caveat link added) |
| #180 | D4, D5 | TECHNICAL-SPEC §3.1 |
| #180 | D6, D7, D8 | left open below, not spec behaviour |

## Steps

- [x] Check each decision against the code and the specs.
- [x] Edit TECHNICAL-SPEC and INTEGRATION-SPEC.
- [x] Run the checks.

## Acceptance criteria

- Every decision in the seven issues is in the spec section it cites, or was already there or skipped (mapping table above).
- Open decisions are listed, not invented.
- No product behaviour changes.

## Decisions

- **D1** [open] PRODUCT-SPEC NFR-7: the docker sweep (#207, #227) is cited against NFR-7 AC1, whose text covers stopping a never-exiting handler at its FR-16 limit (with every process it started), not removing what a crashed worker left behind. It does not clearly cover the sweep. The sweep is specified in TECHNICAL-SPEC §7.2 only; the owner may add an NFR-7 criterion or confirm that reading.
- **D2** [open] #180 D6: `handlers/docs/specs/agent-loop-excerpts.md` is a redundant vendored copy of the specs; deleting it is the owner's call.
- **D3** [open] #180 D7, D8: old links to `mayusuk/agent-loop-handlers#n` and the filter-branch history rewrite are history, not spec text.

## Verification

Standard checks (`wf.py verify --plan`).

## Risks and open questions

The spec sections here are also edited by #246 and #248; the merge with origin/main may need conflict resolution.

## Outcome

Specs updated as in the table. The Docker runner now has one section in TECHNICAL-SPEC §7.2 rather than being only in GETTING-STARTED. No code changed.

Review round 1 (R1 to R5): all five accepted. D1 reworded (NFR-7 has AC1 and AC2; AC1 does not clearly cover the crash sweep), `#164` qualifiers on the docker-runner citations, the sweep lock-file rule now states both cases, the mapping table corrected, and #180 D3 details added to §15. No pushbacks.
