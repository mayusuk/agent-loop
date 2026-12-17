# Work plan: Specs: fold the GitHub adapter, trust and conformance follow-ups

**Issue:** [#466](https://github.com/mayusuk/agent-loop/issues/466) (feature)
**Branch:** `issue/466-specs-fold-the-github-adapter-trust-and`
**Base:** `origin/main @ 3a5c564` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #311, #324, #326, #332, #337, #341, #344, #346, #349, #363, #377, #384, #399, #402, #408, #411 and #435 into the specs. Docs only. Two decisions need an owner ruling and are not folded: #384 D1 (which 409s are `HeadMoved`) and #349 D1 (whether the adapter drops duplicate label events).

## Context

Earlier fold: #267. Owner rulings already in the specs: #343 option 2 (PRODUCT D46, FR-13 AC2, INTEGRATION §9.1, §9.7, C18, IQ4), #376 (PRODUCT D47, INTEGRATION I11, §9.8 step 6, TECH §8.3, PRODUCT §11.1 step 5), #332 (owner ruling 2026-12-13 in #329 D1), #331 (owner ruling 2026-12-13 in #331 D1), #377 comment 2026-12-16 (D2 and D7 accepted).

## Approach

Each entry is written into the section it cites, or marked as already covered (where) or needing no change (why). INTEGRATION is "INT", TECHNICAL is "TECH".

- **#311** D1, D2: INT §9.1, the bot-user read with the loop token and `identity_unreadable`.
- **#324** D1: INT §11, GitHub notes (one worker-scoped token per identity).
- **#326** D1: INT §6.1 (in-memory memory of created objects; the "creator list shows an issue at once" sentence corrected). D2: TECH §9 and a new open question TECH Q8. D3, D4, D5: INT §11 GitHub notes; D5 also INT §9.8 step 3 (`Trust` is `ErrTransient` before the first feed read).
- **#332** D1 (owner ruling), D2, D3, D4: INT §9.8 step 1 patterns, pattern rules and drift. D5: INT §9.8 step 1 optional ruleset, in its final form with #411 D1.
- **#337** D1 (owner ruling): INT §9.8 step 2 and §11 GitHub notes. D2: INT §11 C17 row and notes.
- **#341** D1, D6: INT §9.7 Merge. D2: INT §9.7 ContainsBase. D3: INT §11 notes (stub). D4: INT §8.3 PlanAt. D5: TECH §14 (`--run`). D7, D9: INT §11 notes. D8: settled by the owner on #343; covered (PRODUCT D46, INT §9.1, §9.7, IQ4). D10: no change; explained by #344 D1 and #349 D1, folded here.
- **#344** D1, D4: INT §11 notes. D2: INT §9.8 step 3 (how a commit is dated; the existing rule of work plan #16 D2, whose spec text went with the push window), with the limit the code has: only a host with no cursor dates a head already there as pushed before every ruleset; after a restart the worker's kept cursor dates it. D3: same as #341 D7.
- **#346** D1 (owner ruling), D4, D5, D6: covered by PRODUCT D46 and FR-13 AC2, INT §9.1 table, §9.7, C18. D2: covered by the INT §9.1 table (reviewer handler keeps `contents: read`). D3: covered by INT IQ4 (a). D7: INT §11 notes (stub).
- **#349** D1: the suite's wait is written into INT §11 notes; whether the adapter should drop duplicate events is a question for the owner.
- **#363** D1, D2: INT §9.8 step 3 (the trust window starts just after the previous poll, which is the last `Changes` call that read the feed to its end, with or without events, and not one that stopped at a full page). D3: INT §9.8 step 3 (the trust window has no margin). Only the 30 s margin and the pusher-attribution parts of D1 and D3 were replaced by #377 and PRODUCT D47 (the push window and `pusher_unknown` are gone).
- **#377** D1, D3, D4, D5: covered by PRODUCT D47 and INT §9.8 step 6. D2 (owner accepted): covered, `pusher_unknown` appears in no spec text but D47's history. D7 (owner accepted): covered by PRODUCT §11.1 step 5. D6: TECH §10 table gains `coder_runs`; INT §5.2 and §5.3 stop pointing at §9.8 step 6 for it.
- **#384** D2: INT §9.7 Merge (pin check before the call). D1: question for the owner.
- **#399** D1: TECH §14. D2: TECH §8.3. D3: INT §9.8 step 3. D4: answered by #402.
- **#402** D1, D3: INT §6.5. D2: INT §6.5 and TECH §8.3.
- **#408** D1: INT §6.3. D2: TECH §6.5. D3, D4: INT §9 (errors).
- **#411** D1: INT §9.8 step 1 optional ruleset.
- **#435** D1, D2: INT §9.7 Merge. D3: INT §11 C7 row and notes.

## Steps

- [x] Edit INTEGRATION-SPEC
- [x] Edit TECHNICAL-SPEC
- [x] Verify

## Acceptance criteria

Every decision in the listed issues is reflected in the specs, marked as covered, or listed as a question for the owner. `wf.py verify --plan` passes.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

Questions for the owner, left open (`Refs`): #384 D1 and #349 D1. See the PR.

## Outcome

Done as in Approach. PRODUCT-SPEC needed no change: its parts of these issues (D46, D47, FR-13 AC2, §11.1 step 5) were folded when the rulings were made.

Not folded, questions for the owner (spec issues stay open):

- #384 D1: INT §9.7 says only 409 "Head branch was modified" is `HeadMoved` and anything else `Failed`, but the adapter maps every 409 to `HeadMoved` (work plan #16 D15), so a 409 ruleset timeout is retried from the top instead of escalating as cause 5. The §9.7 line is left as it was.
- #349 D1: whether the adapter should drop a label event GitHub's feed reports twice. The suite's workaround is folded (INT §11); the adapter's behaviour is not specified.

Follow-up filed: #469 (bug), two `cmd/agent-loop` init hook tests fail when `agent-loop-claude` is installed on the host `PATH`; found while verifying, unrelated to this change.

Review round 1 (PR #474): R2 and R3 led to changes. INT §9.8 step 3 now dates a push at the start of a window that ends at the first `Changes` read that saw it (the latest it can have happened) and starts just after the previous poll, and limits "pushed before every ruleset" to a host with no cursor (hostfeed.go `windowStart`, `feedEnd`, `dateHeadMoves`; trust_test.go `FreshHostWaitsForTheFeed`). #363 D1–D3's trust-window parts are folded there; only the margin and pusher attribution went with D47. R1 (macOS CI job cancelled without running) needed no change: the push re-runs CI.
