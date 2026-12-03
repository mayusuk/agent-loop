# Work plan: Specs: fold the v0.2 hosts, slots and limits spec follow-ups #168, #184, #204, #210, #217, #221, #177, #175

**Issue:** [#248](https://github.com/mayusuk/agent-loop/issues/248) (feature), with #168, #184, #204, #210, #217, #221, #177, #175
**Branch:** `issue/248-specs-fold-the-v0-2-hosts-slots-and`
**Base:** `origin/main @ db20aa6` (checked before branching)
**Status:** Done

## Summary

Writes the decisions of eight v0.2 spec follow-ups into TECHNICAL-SPEC §3, §6.2–§6.4, §10 and §11 and INTEGRATION-SPEC §5.1 and §12.4, as the merged code on `main` behaves. Docs only: no code change.

## Context

Follows #170 / PR #171. Each decision was read against the specs and spot-checked against `main` (`internal/workflows/slots.go`, `deployment.go`, `internal/core/providerlimit.go`, `internal/api/service.go`, `internal/projection/runs.go`, `cmd/agent-loop/client.go`). Several decisions had already been folded by the v0.2 work itself (PRODUCT-SPEC FR-16 AC5 and its diagram, INTEGRATION-SPEC `PlanAt`, `Proposals` and the `init` hook, TECHNICAL-SPEC §11 `plan validate`, §13 limits and image).

## Approach

| Issue | Decision | Where |
|---|---|---|
| #168 | D1, D2, D9, D10, D14 | already in specs (§15 v0.2 row, §13 `image`, INTEGRATION-SPEC §12.4, T0) |
| #168 | D3 | TECHNICAL-SPEC §6.4, §11 `worker` |
| #168 | D4 | TECHNICAL-SPEC §6.4 (kept: health is not the check in v0.2) |
| #168 | D5, D6 | already in specs (INTEGRATION-SPEC §8.3 `PlanAt`, `Proposals`, C19; §5.2 `mint-<n>`) |
| #168 | D7 | already in specs (§13 deployment limits) |
| #168 | D8 | superseded by #184 D3; TECHNICAL-SPEC §6.4 |
| #168 | D11, D12 | already in specs (§11 `plan validate`; INTEGRATION-SPEC §3 `init` hook) |
| #168 | D13 | already in specs (PRODUCT-SPEC FR-16 AC5, INTEGRATION-SPEC §5.1) |
| #184 | D1, D10 | TECHNICAL-SPEC §11 `worker`, §6.4, §10 HOST |
| #184 | D2, D3, D4, D6, D7 | TECHNICAL-SPEC §6.4 (replaces the `DescribeTaskQueue` rule) |
| #184 | D5 | TECHNICAL-SPEC §11 `board` |
| #184 | D8 (`open`) | TECHNICAL-SPEC §6.4 last sentence, and the open question below |
| #184 | D9 | TECHNICAL-SPEC §3 (workers on the server's machine in v0.2) |
| #204 | D1 | TECHNICAL-SPEC §6.4 "Names" |
| #210 | D1, D2, D3, D4, D5, D6, D7, D11, D12, D13 | TECHNICAL-SPEC §6.3 "Slots" |
| #210 | D8 | already in specs (§13 deployment limits, 1 to 32) |
| #210 | D9 | TECHNICAL-SPEC §6.2 |
| #210 | D10 | TECHNICAL-SPEC §6.3 "Workflow code changes" |
| #217 | D1 | skipped: test naming (FR-16 AC2, not FR-9), no spec detail |
| #221 | D1, D2 | INTEGRATION-SPEC §5.1 (D2's parse rules were partly there) |
| #221 | D3, D4, D6, D7, D8, D9, D11, D12, D14, D15, D16 | TECHNICAL-SPEC §6.3 "Slots" (provider-limit hold, waits and bounds); PRODUCT-SPEC AC5 already states D6, D7, D15, D16 in outline |
| #221 | D5 | already in specs (§13 `limits.provider_wait`) |
| #221 | D10 | TECHNICAL-SPEC §6.3 |
| #221 | D13 | INTEGRATION-SPEC §12.4 |
| #177 | the gap | settled by T15 (#168 D13, #221); closed by this PR's "closes #177" |
| #175 | D1 | TECHNICAL-SPEC §11 |

Open question: #184 D8, the mint workflow's board rule for a capable-host wait. Mint runs are already recorded as stage runs, but the board does not apply the rule to the mint's planning row. That gap against FR-14 AC2 is bug #254; the spec says so.

## Steps

- [x] Check each decision against the specs and code.
- [x] Edit TECHNICAL-SPEC and INTEGRATION-SPEC.
- [x] Run the checks.

## Acceptance criteria

- Every decision in the eight issues is in the section it cites, was already there, or is listed above as skipped or open.
- #177 is closed by the PR body's closing keyword once merged.
- No product behaviour changes.

## Decisions

None.

## Verification

Standard checks (`wf.py verify --plan`).

## Risks and open questions

Two other coders edit the same spec files (#246, #247); merge `origin/main` before shipping.

## Outcome

Edited TECHNICAL-SPEC §3, §6.2, §6.3, §6.4, §10, §11 and INTEGRATION-SPEC §5.1, §12.4. No deviations. Not folded: #217 D1 (test naming) and #184 D8 (settled as a bug, #254).

Review round 1 (#251): R1 reworded the mint capable-host sentence and this open question, and filed bug #254. R2 made the attempt reuse conditional on the limited stage. R3 cites work plan numbers (#178, #174). No pushback.
