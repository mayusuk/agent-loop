# Work plan: Address every finding while rounds remain; after the last round, escalate at or above the threshold and file a follow-up below it

**Issue:** [#564](https://github.com/mayusuk/agent-loop/issues/564) (feature)
**Branch:** `issue/564-address-every-finding-while-rounds`
**Base:** `origin/main @ 00d6dbb` (checked before branching)
**Status:** Draft

## Summary

While the item has round allowance left, the coder addresses every unresolved reviewer finding, whatever its score, instead of only blocking ones. Once the allowance is used up, a finding at or above `blocking_threshold` escalates (unchanged) and findings only below it merge and file the FR-8 follow-up. Owner decision 2026-12-20 (#564): on mayusuk/Focus 39 of 45 merges filed a follow-up because score 1–3 findings skipped the coder.

## Context

- PRODUCT-SPEC FR-6 AC2/AC3/AC6, FR-8 AC1, §6 summary and diagram, §11.1 step 2; TECHNICAL-SPEC §8.2 rule 5.
- `internal/core/stages.go` `reviewDone` decides merge / escalate / address on `Blocking` only; `nextstage.go` rule 5 likewise.
- The address input already lists every unresolved finding (`answer_findings`, INTEGRATION-SPEC §4.2), and the address prompt answers every finding listed, so the contract does not change.

## Approach

1. Specs: PRODUCT-SPEC FR-6 AC2 (new table), AC3 wording, AC6 (`round` after a findings run), FR-8 AC1, §6 summary and diagram, §11.1 step 2, new D50; TECHNICAL-SPEC §8.2 rule 5.
2. Core: `reviewDone` — no unresolved → merge; blocking and allowance used up → escalate; allowance used up → merge (follow-up at merge); otherwise address. `chooseNext` rule 5 — a blocking finding, or any unresolved finding while allowance is left → address. Merge-time FR-7 AC2 check unchanged.
3. Handler: reviewer prompt notes that findings under the threshold are addressed now and filed as a follow-up only if still open after the last round; update goldens.
4. Tests named after the ACs for every row of the table, uncounted reviews, rule 5 and a round-limit resume; fix the existing tests that assumed a sub-threshold finding merges early.

## Steps

- [ ] Spec changes (PRODUCT-SPEC, TECHNICAL-SPEC).
- [ ] Core change and tests.
- [ ] Reviewer prompt note and goldens.
- [ ] Full local checks.

## Acceptance criteria

- Core tests named after the changed ACs cover each row of the table, the uncounted-review cases, and a round-limit resume.
- Address run facts list sub-threshold findings.
- Full local check suite passes (CLAUDE.md).

## Decisions

None yet.

## Verification

The CLAUDE.md suite plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

More address runs and rounds per item (cost); bounded by `max_rounds`. Items in flight under the old rules simply follow the new table at their next decision.

## Outcome

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._
