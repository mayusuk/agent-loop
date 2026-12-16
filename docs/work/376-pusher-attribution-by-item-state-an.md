# Work plan: Pusher attribution by item state: an owner push is a push made while the item is stopped

**Issue:** [#376](https://github.com/mayusuk/agent-loop/issues/376) (bug)
**Branch:** `issue/376-pusher-attribution-by-item-state-an`
**Base:** `origin/main @ 9f86505` (checked before branching)
**Status:** Done

## Summary

Who pushed a head is decided by the item's state, not by a push window over coder-run tokens: a head that moved while the item was stopped (escalated or paused) is the owner's, and one that moved while it ran is the coder's. This follows the owner's 2026-12-15 ruling and removes the race behind #375, where the merge check saw the owner's new head before the change feed did and reused the coder as pusher.

## Context

Live tier 3 step 6 (#375) failed because attribution depended on when the feed listed a push. Under the ruling the owner stops the item before pushing, so the item's state at the time of the head move is enough. The feed can still list the push after the owner resumes, so the Poll activity reads the change's head and routes it ahead of the resume (needs_owner or paused removed). The ruleset checks of INTEGRATION-SPEC §9.8 step 3 still need each commit's push window, so that dating stays; only who pushed goes.

## Approach

- Specs first: PRODUCT-SPEC D47 and FR-6 AC6, FR-12 AC4 owner-push row, §11.1 step 5; INTEGRATION-SPEC I11, §8 events, §9.8 steps 3 and 6, C15; TECHNICAL-SPEC.
- Core: `HeadMoved` and `MergeChecked` lose `Pusher`; `headMoved` sets `OwnerPushed` when the item is stopped (escalated or paused, with no coder run in flight). `PusherUnknown`, `UnknownPushes`, `pusher_unknown` go.
- Ports and adapters: `ports.Pusher`, `PushWindowMargin`, `TrustPusherUnknown`, `github.RunLog`/`CoderRun`, `pusherIn`, the fake's `attribute` go. The GitHub host keeps only each commit's push window start for the ruleset checks. Conformance C15 now checks that every head move is reported once.
- Workflows: Poll routes a HeadMoved ahead of a needs_owner or paused removal.
- Live scenario: step 5 dropped, step 6 pushes before the resume (with the owner's ruleset re-read from #375).

## Steps

- [x] Specs
- [x] Core, ports, adapters, workflows
- [x] Tests: removed window and Unknown cases, added state-based cases and the resume ordering test
- [x] Live scenario and LIVE-SCENARIO.md

## Acceptance criteria

- A head that moved while the item is escalated or paused is an owner push (`owner_push` review, not counted).
- A head that moved while the item runs is the coder's.
- A push made before the resume is the owner's whatever the feed's lag.
- Commit trust checks (rulesets, forks, prefix, admins) are unchanged.

## Decisions

- **D1** [gap] PRODUCT-SPEC D47, INTEGRATION-SPEC §9.8 step 6: Owner: "The owner never pushes to an item's branch while loop is working on it. To push, the owner first stops the item (escalation or pause), pushes, then resumes. Any push made while loop is running is the coder's; any push made while the item is stopped is the owner's." Why: the ruling, recorded verbatim.
- **D2** [gap] INTEGRATION-SPEC §9.8 step 3, FR-13 AC5: the `pusher_unknown` trust cause (a push during another item's coder run) goes with the push-window attribution. The ruleset still lets only the coder app and owner accounts push, and every other trust check stays. Why: without the window there is nothing to tell another item's run from the item's own. Owner to confirm.
- **D3** [gap] INTEGRATION-SPEC §9.8 step 6: only a coder run (implement or address) still in flight under an owner's escalation or pause counts as the coder's. A review, merge call or dependency block in flight doesn't push, so a head move then is the owner's. Why: only a coder run can push until it ends.
- **D4** [gap] INTEGRATION-SPEC §9.8 step 6: when the owner removes needs-owner or paused, or resumes by command (the item workflow reads it), Poll reads the change's head and routes it before the resume, so a push made while stopped is the owner's even when the code host lists it late. Why: attribution by state would otherwise fail on lag, the race of #375.
- **D5** [gap] INTEGRATION-SPEC §9.8 step 6: an owner push made while the item runs is the coder's (a counted round). Why: the ruling says any push while running is the coder's.
- **D7** [ambiguity] PRODUCT-SPEC §11.1 step 5: kept in the live run in its rewritten form (escalate B, push, resume) rather than dropped as the issue listed, because the spec's step is runnable on GitHub. Owner to confirm.
- **D6** [open] TECHNICAL-SPEC §7.3: the worker still records coder runs in the `coder_runs` table, but nothing reads them now. Why: removing the recording is a wider change; follow-up.

## Verification

Full local checks plus a live run of tiers 0 and 3.

## Risks and open questions

D2 and D6.

## Outcome

Done as planned. Core, ports, both adapters, conformance, workflows, specs and the live scenario follow the rule. The `coder_runs` recording stays (D6).
