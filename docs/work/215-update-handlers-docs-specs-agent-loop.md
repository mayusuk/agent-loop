# Work plan: Update handlers/docs/specs/agent-loop-excerpts.md for the Docker sandbox (follow-up from #214 R4)

**Issue:** [#215](https://github.com/mayusuk/agent-loop/issues/215) (bug)
**Branch:** `issue/215-update-handlers-docs-specs-agent-loop`
**Base:** `origin/main @ 066ca9b` (checked before branching)
**Status:** Done

## Summary

Refresh `handlers/docs/specs/agent-loop-excerpts.md` so every excerpted section matches the current specs (after #214/#206: `AGENT_LOOP_SANDBOX`, reserved variables, deadline, handlers now in this repo). Docs only.

## Context

The excerpts were copied at 9e4f006. #214 and later spec changes (spec issue #213 D1-D4) changed INTEGRATION-SPEC §3.1, §3.3, §4.1, §5.2, §5.3, §12.4, §13, PRODUCT-SPEC FR-18, D38 and TECHNICAL-SPEC T7, §7.2. PRODUCT-SPEC §8 is not excerpted, so it is unchanged.

## Approach

Replace each excerpted section body with the spec text verbatim (scripted by heading), keep the file layout, and update the source commit link to 6761e84 (last commit touching specs/).

## Steps

- [x] Refresh the excerpts from the specs.
- [x] Update the source commit reference.

## Acceptance criteria

- Every non-heading line of each excerpted section matches the spec text on main.

## Decisions

None.

## Verification

Script check: every line of the excerpts after the intro is present verbatim in specs/.

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Refreshed the excerpts at 6761e84 and checked them against specs/ line by line. Round 1 review: added INTEGRATION-SPEC §3.5 (Setup hook), moved the §13 `caches` row to the spec's order, and reworded handlers/README.md about the excerpt. No pushbacks, no follow-up issues.
