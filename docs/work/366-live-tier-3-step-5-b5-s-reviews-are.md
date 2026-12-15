# Work plan: Live tier 3 step 5: B5's reviews are [round/1 round/2]

**Issue:** [#366](https://github.com/mayusuk/agent-loop/issues/366) (bug)
**Branch:** `issue/366-live-tier-3-step-5-b5-s-reviews-are`
**Base:** `origin/main @ 76af323` (checked before branching)
**Status:** Done

## Summary

Live tier 3 step 5 pushes as the owner right after B5's implement and review runs ended, inside the push window of a poll that began before B5's implement run. The adapter then attributes the push to the coder (as INTEGRATION-SPEC section 9.8 step 6 reads), so the review after it is a counted `round/2`, not `owner_push`. The scenario is wrong, not the product: step 5 now waits for a feed poll that starts after B5's last run ended before it pushes.

## Context

Evidence (run 20261214-120041-def478e, B5 = item 500): the project polls at 12:16:50 (claim) and 12:17:59. B5's implement run ran 12:17:01-08 and its review 12:17:08-15, then CheckMerge held. The owner's push was first seen by the 12:17:59 poll, so its window is [12:16:50, 12:17:59], which overlaps B5's own implement run. `pusherIn` (trust.go) with an own run overlapping judges only the gaps for other items' runs; there were none, so the result is Coder. The next review, 12:18:25, was `round/2`. No test log records the push time, but any push after 12:17:15 and before 12:17:59 gives the same result. The fake adapter step passes because its feed polls between the run and the push.

Spec: section 9.8 step 6 says the own run's window is [t - delta, t], and that once a run of this item overlaps it the gaps are judged without it. It accepts one gap: a push during the implement run. A push after the run, inside the same poll window, is not named. The product follows the written rule, so this is not a defect. Whether a push after the item's own run ended, in the same window, should be `Owner` instead was ruled on by the owner (D1: keep as is, so it is attributed Coder); this change does not touch the product.

## Approach

`cmd/agent-loop/scenario_live_test.go`: add `lv.pollGap` (poll interval plus 30 s) and sleep it in step 5 after B5 reaches `merging` and before the owner's push. By then a feed poll has started and finished after B5's runs ended, so the push window starts after them and no own run overlaps it: the push is `Owner`.

## Steps

- [x] Step 5 waits one poll interval plus margin before the owner pushes.

## Acceptance criteria

- Live tier 3 step 5 sees B5's reviews `[round/1 owner_push]`.
- No product change.

## Decisions

- **D1** [ambiguity] INTEGRATION-SPEC 9.8 step 6: an owner push after the item's own coder run ended, inside a poll window that also holds that run, is attributed Coder (the written rule: Owner needs no token live in the window). I read it literally and fixed the scenario. Why: the spec accepts only a push during the implement run; a different rule (for example, starting the item's window at the run's end, which the loop knows) is a product change that needs an owner ruling. Owner: "Keep as is" (#366 comment by mayusuk, 2026-12-14): an owner push first seen in a poll window that also contains the item's own ended coder run counts as Coder, so the next review is a counted `round`, not `owner_push`. No product change; INTEGRATION-SPEC 9.8 step 6's accepted gap is widened to say so.

## Verification

Standard checks, then live tiers 0,3 against mayusuk/agent-loop-sandbox.

## Risks and open questions

Real owners who push within a minute of the coder run get a counted round, not `owner_push`. The owner ruled to keep this (D1).

## Outcome

Root cause found from the run's logs (a scenario timing fault, not a product bug); step 5 now waits a poll interval plus 30 s before the owner pushes. The live re-run could not reach tier 3: the gate's reset of mayusuk/agent-loop-e2e-project failed (`agent-loop init --yes` exit 1), a repository outside this issue's live approval, so it was not retried. The owner ruled on D1 (keep as is).

Review round 1 (PR #370): R3 fixed with `TestC15_PusherInOwnEndedRunInWindowIsCoder` (github) and `TestC15_OwnerPushAfterOwnEndedRunInTheSameWindowIsCoder` (fake); the test showed the fake attributed this case Unknown while the GitHub adapter says Coder, so the fake now matches `pusherIn`. R2 fixed (stale open-question text). R1 declined: the owner limited the spec change to INTEGRATION-SPEC 9.8 step 6.
