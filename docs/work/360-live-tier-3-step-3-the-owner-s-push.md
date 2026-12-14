# Work plan: Live tier 3 step 3: the owner's push after the round-limit escalation is pusher_unknown

**Issue:** [#360](https://github.com/mayusuk/agent-loop/issues/360) (bug)
**Branch:** `issue/360-live-tier-3-step-3-the-owner-s-push`
**Base:** `origin/main @ efe64aa` (checked before branching)
**Status:** Done

## Summary

The push window of a head move now starts at the previous `Changes` poll whether or not it returned events, less a 30 s margin for GitHub's listing lag (`ports.PushWindowMargin`). An owner's push after another item's earlier run, with a busy poll between, is `Owner`, not `Unknown`.

## Context

Root cause: `lastPoll` was set only by a `Changes` call that returned no events (work plan #16 D2), so after a busy poll the window still reached back across another item's finished run, and `pusherIn` returned Unknown. Owner ruling on #360 replaces that rule. Code: `internal/adapters/github/hostfeed.go` (`polled`, `windowStart`), `trust.go` (`pusherIn`), and the fake adapter's `attribute`.

## Approach

`polled` records every call that read the feed to its end (not one stopped by a full page: its later head moves were pushed before it). `windowStart` is unchanged (just after the poll), so ruleset checks (`pushed_before_ruleset`, `ruleset_changed`) are not widened. `pusherIn` reaches back the margin before the window start for other items' runs only; the item's own runs count from the window start, so an owner's push shortly after the item's own run stays `Owner`. The fake mirrors this. INTEGRATION-SPEC §9.8 step 6 names the margin.

## Steps

- [ ] _Each step small enough to commit on its own._
- [ ] _For a bug, the first step is a test that fails because of it._

## Acceptance criteria

- Another item's run ended well before the previous (busy) poll; the owner's push counts as Owner.
- Another item's run inside the margin counts as Unknown.
- The sentence "with a WIP limit of 2 this happens only when an owner pushes during the other item's coder run" stays true.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §9.8 step 6: the window starts at the previous poll, whether or not it returned events, less a margin for GitHub's list lag; this replaces work plan #16 D2's "last poll that returned no events". Why: with D2 a busy poll left the window reaching back over another item's finished run, so a plain owner push was `pusher_unknown` (issue #360). Owner: "Window = last poll − margin. §9.8 step 6's push window [t − Δ, t] starts at the previous `Changes` poll, whether or not that poll returned events, minus a safety margin for GitHub's list lag (about 2–5s observed; a margin of about 30s was proposed). This replaces work plan #16 D2's 'last poll that returned no events'. Accepted risk: a coder push that GitHub lists more than the margin late could be credited to the owner." (2026-12-14, mayusuk)
- **D2** [ambiguity] §9.8 step 6: "previous poll" is a `Changes` call that read the feed to its end, not one that stopped at a full page, since the head moves past that page were pushed before it. Why: a page-limited call dated later would hide earlier pushes.
- **D3** [gap] §9.8 step 6: the margin applies to other items' runs only; this item's own runs count from the previous poll. Why: otherwise an owner's push shortly after this item's run would count as the run's (`Coder`, review kind `round`) instead of `owner_push`. The ruleset checks use the window without the margin. The margin is 30 s (`ports.PushWindowMargin`).

## Verification

`$WF verify --plan`, plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live gate was not run.

## Risks and open questions

None beyond the accepted risk in D1.

## Outcome

Done as in Approach. No follow-up issues.
