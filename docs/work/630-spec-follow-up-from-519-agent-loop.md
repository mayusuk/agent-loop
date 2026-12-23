# Work plan: Spec follow-up from #519: `agent-loop-claude`: record installs, and the `environment_failed` mode

**Issue:** [#630](https://github.com/mayusuk/agent-loop/issues/630) (feature)
**Branch:** `issue/630-spec-follow-up-from-519-agent-loop`
**Base:** `origin/main @ 249e971` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #630 (from #519) and #648 (from #520) into the specs, as the rules the merged code follows, records the owner's ruling for #554, and corrects two leftovers from the reviews of #643 and #649. Docs only.

## Context

Earlier folds: #266, #466, #605, #610, #625 (PR #643). Each entry was checked against the code on `origin/main`. PR #647 (#639, #640), still open, edits TECHNICAL-SPEC §6.4 and §8.5 and INTEGRATION-SPEC §3.6, so this change stays out of those paragraphs.

## Approach

INTEGRATION is "INT", TECHNICAL is "TECH".

- **#630** (#519). D1: already in INT §12.4 "Contract versions" (PR #631), and complete: it says what `resultVersion` does. Only its sentence on which release reports which version was out of date. D2: INT §12.4 "Project environments", because it is a rule of the starter handler and not of the contract. D3: INT §12.4, the bullet on the contract versions a release names. D4: INT §12.4 "Project environments". D5 (open): needs the owner; no text changes. D6: INT §12.2 step 6, and §12.4's profile example, its note and "Gate fix".
- **#648** (#520). D1: TECH T10. D2: a workaround for #639, which PR #647 fixes; the guide's note changes in the last commit. D3: about what that change listed in the changelogs, so nothing for a spec. D4: TECH §7.2 "The base rule". D5: already in TECH §7.2 "When it is built".
- **#554**: the ruling in `docs/work/524-*.md` D8, and the two phrases it makes stale. The change it suggests to `wf.py` isn't in this repository.
- **Leftovers**: TECH §8.1 (PR #643 R5): `CheckMerge` reads 3 times in all, not once and 3 times again. The guide's settings lists (PR #649 R11): the server reads the implement and address stages' `contract` for environment fixes. The worker reads `contract` too, so its list names it (TECH §13).
- **The plan `docs/plans/2026-12-20-per-project-container-environments.md`** doesn't change: plans here keep "Issues created" after their work is done, and have no task states. The tracking issue #512 has them.

## Steps

- [x] #630: INTEGRATION-SPEC
- [x] #648: TECHNICAL-SPEC
- [x] #554: the ruling
- [x] Leftovers
- [ ] Last, on its own: the guide's note for #639

## Acceptance criteria

Every decision in #630 and #648 is in the specs, marked as covered, or left open for the owner. `docs/work/524-*.md` D8 has the owner's ruling. No other sentence in the specs contradicts a folded rule.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

- #630 D5 is the owner's to settle: whether review and mint prompts say anything about the environment. #630 stays open for it.
- The last commit is true only once PR #647 is merged. If this merges first, drop that commit.

## Outcome

Done as in Approach. No decision contradicts PRODUCT-SPEC. #648 and #554 are finished; #630 stays open for D5 only. The guide changes in two places: which settings the server and the workers read, and, in the last commit, what happens to items in progress when stages move to Docker.
