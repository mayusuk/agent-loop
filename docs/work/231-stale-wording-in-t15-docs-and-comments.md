# Work plan: Stale wording in T15 docs and comments (follow-up from #222 R9, R10)

**Issue:** [#231](https://github.com/mayusuk/agent-loop/issues/231) (bug)
**Branch:** `issue/231-stale-wording-in-t15-docs-and-comments`
**Base:** `origin/main @ a93d3e8` (checked before branching)
**Status:** Done

## Summary

Wording fixes from #222 R9 and R10. No behaviour change.

## Context

The #178 work plan still named `ReleaseProviderHold` (gone) and D14 said "owner's release"; three comments cite D6 for the hold lasting until `retry_at`, which is D15; the replay recording comment is reordered to match the recorded signals.

## Approach

Edit docs/work/178-*.md, internal/core/providerlimit.go, providerlimit_test.go, internal/workflows/replay_provider_test.go comments only.

## Steps

- [x] Fix the wording.

## Acceptance criteria

- Wording only; checks pass.

## Decisions

None.

## Verification

Standard checks.

## Risks and open questions

None.

## Outcome

Done as planned. The replay comment already listed refusal before bypass; reworded to follow the recorded signal order (hold, refusal, bypass, grant).