# Work plan: Spec follow-up from #550: A tracker cursor that fell out of the events feed is retried forever with no owner notice

**Issue:** [#610](https://github.com/mayusuk/agent-loop/issues/610) (feature)
**Branch:** `issue/610-spec-follow-up-from-550-a-tracker`
**Base:** `origin/main @ ba1b894` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #610, #612, #616, #618 and #619 into the specs, as the rules the merged code follows, and closes two leftovers from the reviews of PRs #617 and #622. Docs only.

## Context

Earlier folds: #266, #466, #605. PR #611 (#550) and PR #622 (#513) wrote most of their own rules into the specs. #612 D5 has no owner ruling, so it stays open and #612 with it.

## Approach

Each entry was checked against the code on `origin/main` and is written into the section it cites, or marked as covered or needing no change. INTEGRATION is "INT", TECHNICAL is "TECH".

- **#610** (#550) D1, D2, D3: covered by TECH §6.2 "Lost tracker cursor" and the §10 cursors row. D4: covered by INT §8.2 and §9.4. D5 (open): INT §9.4, the code host's cursor. D6: the rule was covered by INT §9.4, which gains the reason. D7: the check was covered by the INT §11 C12 row, which gains its limit.
- **#612** (#542) D1, D2, D3: INT §9.7 "Base moving during the call". D4: INT §12.2 step 5. D5 (open): not settled; it needs the owner. D6: INT §11, the paragraph on lagging lists.
- **#616** (#596) D1: TECH §7.2 "Sweep". D2, D3: TECH §7.2 "Failed stops and removals". D4: TECH §6.4 "Build wait".
- **#618** (#594) D1: no change; the specs don't describe this repository's issue-status workflow (as for #590 in the #605 fold), and `.github/workflows/wf-issue-status.yml` states the rule where it applies.
- **#619** (#455) D1: covered by TECH T10 (PR #622). D2, D3, D4: TECH §15 "Base image".
- **Leftovers:** PR #617 R5, the function names in the #596 work plan's Approach. PR #622 R22, TECH §7.2 "Reading the Dockerfile": an empty `ARG` default counts as no value.

## Steps

- [x] #610
- [x] #612, without D5
- [x] #616 and PR #617 R5
- [x] #619
- [x] PR #622 R22

## Acceptance criteria

Every decision in the listed issues is in the specs, marked as covered, or left open for the owner. No other sentence in the specs contradicts a folded rule.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

#612 D5: whether `init` should offer to create a separate ruleset with the profile's gates as required checks. It needs the owner and stays on #612.

## Outcome

Done as in Approach. No mismatch between the code and the specs was found. #610, #616, #618 and #619 are fully folded; #612 stays open for D5 only. The user docs don't change: nothing a user sees does.
