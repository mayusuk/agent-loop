# Work plan: Live tier 2: C10 trusted changes report ruleset_changed/pushed_before_ruleset, and a ruleset-refused ref returns 422 not ErrPermission

**Issue:** [#340](https://github.com/mayusuk/agent-loop/issues/340) (bug)
**Branch:** `issue/340-live-tier-2-c10-trusted-changes-report`
**Base:** `origin/main @ 7a35a31` (checked before branching)
**Status:** Done

## Summary

Live C10 Trusted and PushOutsideBypassList reported `ruleset_changed` and `pushed_before_ruleset` for a coder change because the live host had not read its change feed when the case pushed, so the head counted as already there when the host started (pushed at any time). The suite now starts each case with the host's first feed read, as the worker does. C13's tag half is the same bare 422 as #339 D7 and is fixed there.

## Context

Root cause: `Host.Trust` dates a commit's push by the feed read that first saw it. A head seen by a host's first read (`seeHeads`) gets the window [earliest time, now] because it may have been there before the host started (work plan #16 D2). Every ruleset update and creation is later than the earliest time, so such a head is `ruleset_changed` and `pushed_before_ruleset`. The stub's helper reads the feed at host creation ("The worker reads the feed when it starts, before any change exists"), the live test's factory does not, so the first read came from `Trust`'s transient retry after the case's push. The adapter is right; the live harness did not do what the worker does. The re-created ruleset IDs the issue suspected do not matter: each case builds its host after the previous case's cleanup. Local clock was not behind GitHub's (checked with the Date header).
A second cause showed once `pushed_before_ruleset` was gone: the live factory gave the host no ruleset record store, so every hidden bypass list was unverified and `Trust` reported `ruleset_changed` for every change (the adapter's documented rule, #101 D1, tested by the existing `NoRecords` case of trust_test.go). The stub does what `agent-loop init` does: the owner reads the rulesets and records them. The live factory now does the same through `RecordRulesets`.
C13's tag: probed on the sandbox, the coder's `POST /git/refs` for a tag is refused by the tags ruleset with a bare 422 "Reference update failed" (the owner can create it). The fix is #339's D7 (PR #342), not repeated here to avoid conflicting edits.

## Approach

`conformance.suite.env` reads the host's feed from the start cursor once, right after the factory returns an Env with a Host.

## Steps

- [x] Test: each case's Env starts with one feed read.
- [x] Make env() do it.
- [x] Live run of C10 and C13.

## Acceptance criteria

- Unit test for the behaviour found: `TestC10_EachCaseStartsWithTheHostsFirstFeedRead`.
- Live C10 and C13 pass (needs #339's D7 for the tag).

## Decisions

- **D1** [gap] INTEGRATION-SPEC §11 (conformance suite) and §9.8 step 3: every conformance case starts with its host having read its change feed once, as the worker does at start. Why: the spec says a head the host saw at its first read may have been pushed at any time, so a host that reads first after a case's push cannot report that case's change as trusted. The suite did this only for the stub.
- **D2** [open] INTEGRATION-SPEC §9.8 step 3: a worker that starts (or restarts) with open coder changes treats every one of their heads as pushed before every ruleset, so each is untrusted until it gets a new push. That is the existing, deliberate rule (work plan #16 D2); noted only because live shows its reach.
- **D3** [gap] INTEGRATION-SPEC §11 (C13): the tag refusal is read as a permission refusal by #339 D7; this issue makes no change for it.
- **D4** [gap] INTEGRATION-SPEC §9.8 step 1 and §11: each live conformance case's host starts from the rulesets as the owner reads and records them (what `init` does), taken when the case's Env is built. Why: without records no change can be trusted on GitHub, where the loop's token cannot see bypass lists. A ruleset changed after that read, by the case or by anyone, makes the change untrusted, as C10 and C17 need.

## Verification

Live, on mayusuk/agent-loop-sandbox, from a throwaway merge of this branch with #339's branch (C13's tag needs #339 D7, `--run` is also from #339):
- First run `scripts/release-gate-bootstrap.sh run --tiers 2 --run '^TestC(10|13)_'`: C13 passed; C10 Trusted and PushOutsideBypassList still reported `ruleset_changed` (no `pushed_before_ruleset`), which led to the ruleset records (D4).
- Second run, same command: C10 (all subcases) and C13 pass; the gate says "a partial run is not a pass".

## Risks and open questions

None.

## Outcome

Done as planned; C13 is left to #339.
