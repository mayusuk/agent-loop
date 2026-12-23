# Work plan: Spec follow-up from #517: Contract 1.2: environment input and `environment_failed` mode

**Issue:** [#625](https://github.com/mayusuk/agent-loop/issues/625) (feature)
**Branch:** `issue/625-spec-follow-up-from-517-contract-1-2`
**Base:** `origin/main @ b59bfce` (checked before branching)
**Status:** In progress

## Summary

Folds the decisions of spec follow-ups #625 (from #517), #628 (#516), #633 (#518), #635 (#632) and #641 (#637) into the specs, as the rules the merged code follows. Docs only.

## Context

Earlier folds: #266, #466, #605, #610. Later PRs replaced some decisions of earlier ones, so each entry was checked against the code on `origin/main` and only the final behaviour is written.

## Approach

INTEGRATION is "INT", TECHNICAL is "TECH", PRODUCT is "PRODUCT".

- **#625** (#517). D1: covered by INT §12.4 "Project environments" ("from the release that supports it"); #519 raises the version, and #630 holds the owner's question on the rest of that text. D2: INT §3.6. D3, D4, D5, D6, D13: TECH §7.2 "The parser", "One reading only" and "The frontend". D7, D9: TECH §11, "Validating the environment". D8: TECH §13, the `environment.dockerfile` row (`environment.context` has "the same path rules"). D10: TECH §7.2 "The frontend". D11 (open): needs the owner. D12: settled by #518; the event and the reason are in `records.schema.json` and INT §6.5.
- **#628** (#516). D1, D2, D10, D11: TECH §7.2 "The context". D3: TECH §8.5 "What failed means". D4: TECH §7.2 "The label check". D5: TECH §6.5 and §7.2 "What it is built from". D6: TECH §8.3. D7: replaced by #518 D13. D8: TECH §8.3 "Which commit was checked", with its last case replaced by #632 D6. D9: TECH §7.2 "The proxy hint". D12: TECH §7.2 "Private directories". D13: TECH §10.
- **#633** (#518). D1 (open): needs the owner. D2 to D8, D12, D15: TECH §8.5; D2's exit codes were covered by INT §3.6. D9, D13: TECH §8.3. D10: INT §9.8 step 3a. D11: INT §3.6. D14: TECH §6.3, as #637 D1 keeps it. D16: PRODUCT FR-5 AC9, FR-6 AC11 and the state diagram, TECH §8.4 and §8.5.
- **#635** (#632). D1, D2, D6: TECH §8.3 and §6.5. D3: TECH §8.1. D4: TECH §8.4, PRODUCT FR-6 AC11. D5: TECH §7.2 "Private directories".
- **#641** (#637). D1, D2, D3, D7, D8: TECH §6.3 "The owner's bypass". D4: INT §6.5. D5: TECH §6.5. D6: TECH §8.3.

Sentences the new rules contradicted, corrected as well: the bypass "kept in the project's state" (TECH §6.3); "the rest of the file isn't limited" (§7.2); the review that gets a trust check only when it uses the environment (§8.3, §8.4 rule 1).

One entry no longer holds as written: #517 D9 says that the runs of a project whose local image lacks the base label go on working. Since #516 the label check before every docker run fails them, so TECH §11 says that.

## Steps

- [ ] TECHNICAL-SPEC
- [ ] INTEGRATION-SPEC
- [ ] PRODUCT-SPEC: #518 D16 and #632 D4

## Acceptance criteria

Every decision in the listed issues is in the specs, marked as covered or replaced, or left open for the owner. No other sentence in the specs contradicts a folded rule.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

Left for the owner, with their text unchanged: "nothing was pushed" in INT §3.6 (#517 D11, #518 D1); INT §12.4 on the contract version, `init` and the profile example (#630); which queues a worker polls (#639); the environment check of a head pushed by a run that didn't end in `done` (#640). #518 D16 covers only the gate fix whose worker finds the head moved, not the other routes in #640.

## Outcome

Done as in Approach. No decision contradicts PRODUCT-SPEC. #628, #635 and #641 are fully folded; #625 stays open for D11 and #633 for D1 only. The user docs don't change: nothing a user sees does.
