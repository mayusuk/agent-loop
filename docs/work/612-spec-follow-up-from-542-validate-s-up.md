# Work plan: Spec follow-up from #542: validate's up_to_date_not_required hint leads owners to put required checks in the loop-bypassed base ruleset

**Issue:** [#612](https://github.com/mayusuk/agent-loop/issues/612) (feature)
**Branch:** `issue/612-spec-follow-up-from-542-validate-s-up`
**Base:** `origin/main @ b43028b` (checked before branching)
**Status:** Done

## Summary

`agent-loop init` offers to create a separate ruleset that requires the profile's `gates` on the base branch when that branch has no required checks. Only repository admins bypass it, so GitHub holds the loop's own merges to those checks. This is the last open part of #612 (D5 there, #542 part 4); PR #627 folded the others into the specs.

## Context

- Specs: INTEGRATION-SPEC §9.7 ("Base moving during the call"), §9.8 step 1, §12.2 steps 3, 5, 7 and 8.
- `Setup.UpToDate` only turns "up to date" on where checks are already required, so `init` had nothing to offer a branch with none, and `required_checks_missing` left the owner to build the ruleset by hand.
- The loop app bypasses `agent-loop: base branch`, so a check in it doesn't bind the loop (#542). `init`'s repair of that ruleset removes such a rule.
- `init`'s other writes go through `confirm`: shown, then asked; `--yes` accepts, `--check` only counts them, and end of input is "no".

## Approach

- `internal/adapters/github/setup.go`: `Setup.RequireGates` returns the change, the gates never seen on the base tip, or a note when a ruleset of that name exists.
- `internal/adapters/github/hostvalidate.go`: `unknownGates`, taken out of `validateGates` so both use the same rule, and the `required_checks_missing` fix mentions the offer.
- `cmd/agent-loop/init.go` step 5: the offer, through `confirm` and `apply`.
- INTEGRATION-SPEC §9.7 and §12.2 step 5, GETTING-STARTED §3 and §9, CHANGELOG.

## Steps

- [x] The offer, with its tests
- [x] Specs, guide and changelog

## Acceptance criteria

- Accepted (asked or `--yes`): one ruleset with the gates and "up to date" on, bypassed only by repository admins; validate no longer warns.
- "No", end of input and `--check` write nothing to GitHub.
- No offer without gates, or when the base branch already requires a check. No ruleset of the owner's is changed.
- A refusal by GitHub is a failed step; the next run offers again.
- A rerun changes nothing and never makes a duplicate.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §9.7, §12.2 step 5: when the base branch has no required checks, `init` offers a separate ruleset that requires the profile's gates. Why: following validate's advice by hand led an owner to put the checks where the loop skips them (#542). Owner: approved 2026-12-23, `init` offers to set up a separate ruleset for required checks when the base branch has none.
- **D2** [gap] INTEGRATION-SPEC §9.7: the ruleset is named `agent-loop: required checks`, and only the Repository admin role bypasses it. Why: #542 suggested `<project>: required checks` with admin bypass; the name follows `init`'s other rulesets instead. Admins must all be owners (§9.8 step 2), and without their bypass an owner couldn't push to the base branch.
- **D3** [gap] INTEGRATION-SPEC §9.7: with `gates` missing or empty there is no offer, and step 7 warns as before. Why: there is no name to require, and an empty list means the owner wants no gates.
- **D4** [gap] INTEGRATION-SPEC §9.7: a gate with no check run or status on the base tip is named in a warning before the offer, which is still made, also with `--yes`. Checks are required by name from any source. GitHub refusing a name is a failed step. Why: GitHub takes any name, and one that never reports blocks every merge, but a gate that runs only on `pull_request` is valid and never reports on the base tip. Once required, a misspelt gate no longer gives `gate_unknown`, so this is the last place to say it. The loop also reads gates by name only.
- **D5** [gap] INTEGRATION-SPEC §12.2 step 5: after `init` changes the push rulesets it reads the base branch's checks again. Why: the repair takes required checks out of `agent-loop: base branch`, and the same run should then make the offer.
- **D6** [gap] INTEGRATION-SPEC §9.7: `init` only creates this ruleset, and never changes its checks (it still offers to turn "up to date" back on, as for any ruleset with checks). Any required check on the base branch means no offer, even if it isn't a gate. A ruleset of that name that requires nothing there is reported and left alone, and a later change to `gates` isn't copied into it. Why: turning it off or editing it is the owner's choice, and `init` never edits a required-checks list.
- **D7** [ambiguity] INTEGRATION-SPEC §12.2: "up to date" is on in the new ruleset, as part of the one offer. Why: §9.7 recommends it wherever checks are required, and off would only bring the next offer.
- **D8** [ambiguity] INTEGRATION-SPEC §12.2: the offer behaves like the optional ruleset for other branches: `--yes` accepts it, `--check` counts it as a change to make, and a "no" counts as a skipped step (exit 1). Why: the section gives these rules for every step.

## Verification

- The new tests run `init` against the in-memory GitHub stand-in. Nothing was run against the real GitHub API.

## Risks and open questions

- `--yes` on a profile with a misspelt gate requires it, after the warning (D4). Only an admin can then merge until the ruleset or the workflow is corrected.

## Outcome

- Done as planned, with no deviations. The specs are updated in this PR, so #612 has nothing left.
- User docs: GETTING-STARTED §3 and §9, and the changelog. README's "Get on board" doesn't describe the rulesets, so it needs no change.
