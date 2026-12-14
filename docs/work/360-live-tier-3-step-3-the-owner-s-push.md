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

`polled` records every call that read the feed to its end (not one stopped by a full page: its later head moves were pushed before it). `windowStart` is unchanged (just after the poll), so ruleset checks (`pushed_before_ruleset`, `ruleset_changed`) are not widened. `pusherIn` reaches back the margin before the window start for other items' runs only, and only when no run of the item overlaps the window; the item's own runs count from the window start, and the gap walk uses the unmargined window, so an owner's push shortly after the item's own run stays `Owner` and a coder's push during its live run stays `Coder`. The fake mirrors this. INTEGRATION-SPEC §9.8 step 6 names the margin.

## Steps

- [x] Test first: an owner's push after another item's run, with a busy poll between, is `Owner` (fails before the change).
- [x] Add `ports.PushWindowMargin`; `polled` records every call that read the feed to its end; `pusherIn` and the fake's `attribute` reach back the margin for other items' runs.
- [x] Amend INTEGRATION-SPEC §9.8 step 6.
- [x] Review R1: apply the margin only when no run of this item overlaps the unmargined window; own-run gaps use the unmargined window (D3).
- [x] Review R2: tests that a page-limited `Changes` call is not a poll (D2), in both adapters.
- [x] Review R3: margin boundary tests (exactly at the margin, just past it).
- [x] Review R4: conformance C15 cases that need no clock; D3 and the fake's D3 path tested per adapter.
- [x] Fill in this Steps section (R5).

## Acceptance criteria

- Another item's run ended well before the previous (busy) poll; the owner's push counts as Owner.
- Another item's run inside the margin counts as Unknown.
- The sentence "with a WIP limit of 2 this happens only when an owner pushes during the other item's coder run" stays true.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §9.8 step 6: the window starts at the previous poll, whether or not it returned events, less a margin for GitHub's list lag; this replaces work plan #16 D2's "last poll that returned no events". Why: with D2 a busy poll left the window reaching back over another item's finished run, so a plain owner push was `pusher_unknown` (issue #360). Owner: "Window = last poll − margin. §9.8 step 6's push window [t − Δ, t] starts at the previous `Changes` poll, whether or not that poll returned events, minus a safety margin for GitHub's list lag (about 2–5s observed; a margin of about 30s was proposed). This replaces work plan #16 D2's 'last poll that returned no events'. Accepted risk: a coder push that GitHub lists more than the margin late could be credited to the owner." (2026-12-14, mayusuk)
- **D2** [ambiguity] §9.8 step 6: "previous poll" is a `Changes` call that read the feed to its end, not one that stopped at a full page, since the head moves past that page were pushed before it. Why: a page-limited call dated later would hide earlier pushes.
- **D3** [ambiguity] §9.8 step 6: the margin applies to other items' runs only, and only to choose Owner or Unknown: when no run of this item overlaps the unmargined window [t − Δ, t]. Once one does, the gaps are worked out on [t − Δ, t] as before #360, so a coder's own push during its live run is never `Unknown` because another item's run ended just before the poll (review R1 of #364). This item's own runs count from the previous poll, not from the margin, so an owner's push shortly after this item's run stays `Owner` (not `Coder`, review kind `round`). The ruleset checks use the window without the margin. The margin is 30 s (`ports.PushWindowMargin`). The Owner ruling on #360 (2026-12-14, mayusuk) covers only the margin on the owner-push window; this narrowing is not part of it.

## Verification

`$WF verify --plan`, plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live gate was not run.

## Risks and open questions

None beyond the accepted risk in D1.

## Outcome

Done as in Approach. No follow-up issues.

Review round 1 (#364): all five findings fixed. R1 changed the code (the margin no longer reaches the gap walk, D3 revised to [ambiguity], spec sentence amended); R2 to R5 added tests, C15 cases and these steps. No pushbacks.
