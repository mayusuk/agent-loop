# Work plan: validate's up_to_date_not_required hint leads owners to put required checks in the loop-bypassed base ruleset

**Issues:** [#542](https://github.com/mayusuk/agent-loop/issues/542), [#572](https://github.com/mayusuk/agent-loop/issues/572), [#553](https://github.com/mayusuk/agent-loop/issues/553) (bugs)
**Branch:** `issue/542-validate-s-up-to-date-not-required-hint`
**Base:** `origin/main @ 4a6a54a` (checked before branching)
**Status:** Done

## Summary

Three follow-ups, in one PR:

- **#542**: on a base branch with no required checks, `project validate` gave a fix that can't be followed and that led the owner to break the loop's base ruleset. It now gives a warning of its own, `required_checks_missing`, with a fix that works.
- **#572**: conformance case C15 read GitHub's feed once after each push. It now waits for the head move, as the other cases that hit GitHub's lag do.
- **#553**: the test driver could take a write that never landed for one that did. It now also checks that the branch's tip has moved.

## Context

- Specs: INTEGRATION-SPEC §9.7 ("Base moving during the call"), §9.8 step 1, §9.8 step 6, §11 (C15), §12.2 steps 5, 7 and 8.
- **#542 root cause:** `readBaseRules` kept only `strict`, so "no required checks" and "checks, but not up to date" gave the same warning. The setting exists only inside a required-checks rule.
- **#572 cause (suspected, not proven):** GitHub's feed lagging the merge. What supports it:
  - The failed run (`20261221-085901-a772b69`) and the passing run 21 minutes later (`20261221-092046-a772b69`) tested the same commit. In the kept release-gate results the case, under its current name, passed 18 of 19 times.
  - In the failed run only the first read after the merge found nothing. The next step's assertion (the owner's push) and the repeat read passed, so the feed was working again one push later. The log doesn't say whether the merge's own event arrived with it: the case doesn't count that.
  - The issue found no change to `MergeBaseInto` or the host feed between v0.4.0 and a772b69.
  - A fake host that withholds the merge's `HeadMoved` for three reads fails with the live message, "the worker's base merge: 0 HeadMoved, want 1".
  - Lag on this repository is already known in other reads (#339, #348, #434), which is why `Env.Settle` exists.
  - What would disprove it: C15 failing again after this change. The case still fails if the head move doesn't show within the wait (15 more reads, 2 s apart, live).
- **#553 root cause:** `writeContents` compared what it sent with the read it was built from. When that read was stale, content the file already held looked new, so finding it later looked like the lost write had landed.

## Approach

- #542 parts 1 to 3: `baseRules.checks`, and two warnings instead of one. Part 4 (`init` creating a ruleset for the checks) is left out: it needs an owner decision.
- #572: `settleCount` in `conformance/trust.go`, used for the three head moves in C15. The adapter isn't changed: the worker polls, so a late event reaches it at a later poll.
- #553: `Push` and `PushFiles` already read the branch's tip, so they pass it to `writeContents`, with no extra call for a write that succeeds.

## Steps

- [x] #542: failing validate tests, then the new warning, the guide and the changelog
- [x] #572: a lagging fake host that fails C15, then the wait
- [x] #553: the A, B, B sequence as a failing test, then the tip check

## Acceptance criteria

- No required checks gives `required_checks_missing`, not `up_to_date_not_required`, and the fix names a ruleset other than `agent-loop: base branch` and the profile's gates.
- Required checks in another ruleset give `up_to_date_not_required` when not strict, and nothing when strict.
- Required checks inside `agent-loop: base branch` still give `ruleset_missing`.
- C15 passes on a host whose feed shows the merge late, still reads once on a host that doesn't settle, and its wait is bounded.
- `PushFiles` A, B, B with a stale read and a 500 that did not land returns a new commit.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §9.7: a base branch with no required checks is the warning `required_checks_missing`, and `up_to_date_not_required` is only for a branch that has some. Why: §9.7 says validate warns when "up to date" is off, but not what to say when there is nothing to turn it on in.
- **D2** [gap] INTEGRATION-SPEC §9.7: "up to date" set with an empty list of checks counts as no required checks, also when another rule has the checks: only a rule with checks can turn it on. `init` reads it the same way. Why: GitHub's REST docs say the setting has no effect until at least one check is required.
- **D3** [gap] INTEGRATION-SPEC §9.7: the fix names the profile's `gates` when it lists any, and otherwise says "the checks a merge should wait for". Why: those are the checks the loop already waits for.
- **D4** [ambiguity] INTEGRATION-SPEC §12.2 step 5: `init` doesn't show the new warning among its push-rule warnings. Why: that step reports rules the loop can't meet, and this isn't one; step 8 runs validate, which shows it once.
- **D5** [open] INTEGRATION-SPEC §12.2 step 5: whether `init` should offer to create a separate ruleset with the profile's gates as required checks (#542 part 4). Needs the owner.
- **D6** [gap] INTEGRATION-SPEC §11 C15: on a host whose reads lag, the case reads the feed again until the head move shows, at most 15 more times. The count it asserts doesn't change, and the final check that a repeat read reports nothing doesn't wait. Why: the spec doesn't say how soon the event must show.

## Verification

- Each issue's tests were seen to fail before its fix, for the reason in the issue.
- The full check suite. No live tests were run, so #572's fix is shown only against a fake host.

## Risks and open questions

- #572 hides nothing the case checked, but a real delay in the feed of up to 30 s now passes.
- C12 also reads the code-host feed once after its pushes, so it could fail on lag in the same way. It hasn't in the kept results, so it isn't changed here.
- #553: if the tip read before the write is stale too, a lost write can still look landed. Both reads would have to be stale, and the write lost, in one call.

## Outcome

- #542 parts 1 to 3, #572 and #553 are done as planned. Part 4 of #542 waits for an owner decision (D5).
- User docs: a row in GETTING-STARTED §9 and a changelog entry. #572 and #553 change only tests and the test driver, so they need none.
- No live tests were run: whether #572 is gone will show in the next release gate's tier 2.

**Review round 1 (PR #613).** R2: validate and `init` count "up to date" only on a rule that has checks (D2). R3: the late-feed C15 test delays all three head moves and checks that the delays were used. R1 was only CI waiting for a macOS runner, with no change asked for.
