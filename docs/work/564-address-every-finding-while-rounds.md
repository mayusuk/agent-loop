# Work plan: Address every finding while rounds remain; after the last round, escalate at or above the threshold and file a follow-up below it

**Issue:** [#564](https://github.com/mayusuk/agent-loop/issues/564) (feature)
**Branch:** `issue/564-address-every-finding-while-rounds`
**Base:** `origin/main @ 00d6dbb` (checked before branching)
**Status:** Done

## Summary

While the item has round allowance left, the coder addresses every unresolved reviewer finding, whatever its score, instead of only blocking ones. Once the allowance is used up, a finding at or above `blocking_threshold` escalates (unchanged) and findings only below it merge and file the FR-8 follow-up. Owner decision 2026-12-20 (#564): on mayusuk/Focus 39 of 45 merges filed a follow-up because score 1–3 findings skipped the coder.

## Context

- PRODUCT-SPEC FR-6 AC2/AC3/AC6, FR-8 AC1, §6 summary and diagram, §11.1 step 2; TECHNICAL-SPEC §8.2 rule 5.
- `internal/core/stages.go` `reviewDone` decides merge / escalate / address on `Blocking` only; `nextstage.go` rule 5 likewise.
- The address input already lists every unresolved finding (`answer_findings`, INTEGRATION-SPEC §4.2), and the address prompt answers every finding listed, so the contract does not change.

## Approach

1. Specs: PRODUCT-SPEC FR-6 AC2 (new table), AC3 wording, AC6 (`round` after a findings run), FR-8 AC1, §6 summary and diagram, §11.1 step 2, new D50; TECHNICAL-SPEC §8.2 rule 5.
2. Core: `reviewDone` — no unresolved → merge; blocking and allowance used up → escalate; allowance used up → merge (follow-up at merge); a finding at or above `address_threshold` with allowance left → address; findings only below `address_threshold` → merge (follow-up at merge). `chooseNext` rule 5 — a blocking finding, or a finding at or above `address_threshold` while allowance is left → address. Merge-time FR-7 AC2 check unchanged.
3. Handler: reviewer prompt notes that findings under the threshold are addressed now and filed as a follow-up only if still open after the last round; update goldens.
4. Tests named after the ACs for every row of the table, uncounted reviews, rule 5 and a round-limit resume; fix the existing tests that assumed a sub-threshold finding merges early.

## Steps

- [x] Spec changes (PRODUCT-SPEC, TECHNICAL-SPEC).
- [x] Core change and tests.
- [x] Reviewer prompt note and goldens.
- [x] Full local checks.

## Acceptance criteria

- Core tests named after the changed ACs cover each row of the table, the uncounted-review cases, and a round-limit resume.
- Address run facts list sub-threshold findings.
- Full local check suite passes (CLAUDE.md).

## Decisions

- **D1** [gap] FR-6 AC2: "round allowance left" means another counted round could start (`rounds used < round allowance`), the same test FR-6 AC8 uses to refuse a round. Why: the issue's table says "allowance left" without defining it, and this reading keeps one test for both the review table and the round refusal.
- **D2** [gap] FR-6 AC2, AC6: an uncounted review (`base_update`, `manual_reply`, `owner_push`) follows the same table. With allowance left, an unresolved finding at or above `address_threshold` starts an address run in `findings` mode, so the review after it is a counted `round`; findings only below `address_threshold`, or sub-threshold findings with the allowance used up, merge. Why: the issue suggests this, and a findings run is what answers findings.
- **D3** [gap] TECHNICAL-SPEC §8.2 rule 5, PRODUCT-SPEC FR-10 AC2 and the §6 `next_stage` diagram: after a wait, a latest review that left an unresolved finding at or above `address_threshold` while allowance is left starts an address run; a blocking finding still does so whatever the allowance (unchanged); findings only below `address_threshold`, and sub-threshold findings with the allowance used up, fall through to merge (rule 6). Why: rule 5 must agree with the FR-6 AC2 table, or a wait would merge findings the coder never saw.
- **D4** [gap] INTEGRATION-SPEC §4.2: no contract or run-facts change. `answer_findings` already lists every unresolved finding, and the address prompt answers every finding listed; with `address_threshold` above 1, the run still answers the findings below it too (FR-5 AC1). The decision record's `blocking_findings` basis stays as it is: a decision to address sub-threshold findings shows an empty list there, and its rule names D50. Why: the facts the coder needs already reach it; a new basis field would only change the decision log's shape.
- **D5** [gap] FR-7 AC2: the merge-time guard (a blocking finding on the reviewed head goes to address) is unchanged, and sub-threshold findings at the merge check never send the item back. Why: the item reaches merging with sub-threshold findings only once the allowance is used up, or while it is left when every open finding is below `address_threshold`; either way those findings are the FR-8 follow-up, not a merge blocker.
- **D6** [gap] Reviewer prompt: step 6 now says open findings go back to the coder while rounds remain, by default at every score, and that an unfixed finding under the blocking threshold is filed as a follow-up. Why: the issue asks for it; the run facts carry only `blocking_threshold`, so the prompt doesn't name `address_threshold`.
- **D7** [gap] D49 (a), TECHNICAL-SPEC §6: an item workflow that started before this change (no `address-threshold` version marker) runs with `address_threshold` equal to `blocking_threshold`, the old rule, so its recorded history replays after an upgrade. Why: changing a running item's decisions would break replay.
- **D8** [gap] FR-6 AC2, TECHNICAL-SPEC §13 (owner decision 2026-12-20): `address_threshold` is a profile setting, default 1, range 1 to `blocking_threshold`; a larger value is a profile error on `address_threshold`. While allowance is left, findings only below it merge with a follow-up. It takes effect on the server like `blocking_threshold`, so `agent-loop project reload` applies it to items started afterwards (#523 D-b). Why: the owner wants it tunable without a rebuild; equal to `blocking_threshold` it gives the behaviour before D50.

## Verification

The CLAUDE.md suite plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

More address runs and rounds per item (cost); bounded by `max_rounds`. Items in flight before the upgrade keep the old rule (`address_threshold` equal to `blocking_threshold`) through the `address-threshold` version marker, so their history replays (D7); items started afterwards follow the new table.

## Outcome

Done as planned. PRODUCT-SPEC FR-6 AC2 now holds the review table, with AC3, AC6, FR-8 AC1, the §6 summary and diagram, §11.1 step 2 and new D50; TECHNICAL-SPEC §8.2 rule 5 matches. `reviewDone` and `chooseNext` follow the table; the merge-time guard is unchanged. The reviewer prompt says sub-threshold findings are addressed while rounds remain (goldens updated). The §11.1 step 2 scenario (fake and live) now has a second address run and a third round before the base update. Deviation: the handler changelog note went into the core changelog's 0.5.0 section, since `handlers/CHANGELOG.md`'s newest section must match the released handler version. Later, on the owner's decision, `address_threshold` became a profile setting (D7, D8). No follow-up issues filed.

Review round 1 (PR #566): all six findings led to changes, none pushed back. R2: PRODUCT-SPEC FR-10 AC2 and the §6 `next_stage` diagram now follow `address_threshold`, and D50 lists FR-10 AC2. R3: D2, D3, D5, Approach step 2 and Risks reworded to match `address_threshold` and D7. R4: the release gate sets and checks `address_threshold = 1` (LIVE-SCENARIO.md too). R5: owner_push review test. R6: profile→policy and reload-change tests. R7: GETTING-STARTED explains the setting.
