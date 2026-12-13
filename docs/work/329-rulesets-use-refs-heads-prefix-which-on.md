# Work plan: Rulesets use refs/heads/<prefix>**, which on GitHub doesn't cover nested plan branches: the coder can't push agent/plan/<key>

**Issue:** [#329](https://github.com/mayusuk/agent-loop/issues/329) (bug)
**Branch:** `issue/329-rulesets-use-refs-heads-prefix-which-on`
**Base:** `origin/main @ 6deeb74` (checked before branching)
**Status:** Done

## Summary

Rulesets agent-loop creates used `refs/heads/<prefix>**` and `refs/tags/**`, which on GitHub do not cross `/`, so nested plan branches `<prefix>plan/<key>` were uncovered and the optional "other branches" ruleset blocked the coder from pushing them. The patterns now end in `**/*`, `refMatches` and the githubtest stub follow GitHub semantics, and init repairs old-pattern rulesets.

## Context

Live probes (mayusuk/agent-loop-sandbox, 2026-12-13): the coder app could create `agent/probe-N` but not `agent/plan/probe-N`; `GET /rules/branches/agent/plan/x` returned the "other branches" rules whose exclude was `refs/heads/agent/**`. So a trailing `**` behaves like `*`; only `**/` spans segments. Root: setup.go wantRuleset, trust.go includes, hostvalidate.go refMatches (#71 D2).

## Approach

trust.go: `loopInclude(prefix)` = `refs/heads/<prefix>**/*`, `tagsInclude` = `refs/tags/**/*`, `legacyIncludes` for the old ones. `aimsAt` accepts old patterns so the ruleset is a repair candidate, and `misfit` reports them as drift (so trust and validate treat them as not in place). setup.go uses the new patterns. `refMatches` and githubtest `refMatches` follow GitHub. Conformance C19, C20 and C22 already push nested plan branches (the human case is the non-bypass actor), and the stub now enforces the pattern, so they catch a regression.

## Steps

- [x] Fix patterns, refMatches, stub, drift repair
- [x] Tests: refMatches table, created patterns, old-pattern repair

## Acceptance criteria

- refMatches tests for agent/x, agent/plan/x, agent/a/b/c against old and new patterns
- Setup creates new patterns and repairs old-pattern rulesets
- Stub uses the same semantics; conformance covers nested plan branch pushes

## Decisions

- **D1** [gap] INTEGRATION-SPEC §9.8 step 1: the loop ruleset targets `refs/heads/<branch_prefix>**/*` and the tags ruleset `refs/tags/**/*`, and the optional "other branches" ruleset excludes `refs/heads/<branch_prefix>**/*` and the base branch. Why: on GitHub a trailing `**` does not cross `/`, so the spec's `<prefix>**` and `refs/tags/**` miss `<prefix>plan/<key>` (live probe above).
- **D2** [gap] INTEGRATION-SPEC §9.8 step 1, TECHNICAL-SPEC §9.8: a ruleset that still includes `refs/heads/<prefix>**` or `refs/tags/**` and not the new pattern is drift: `project validate` reports it as not in place and `agent-loop init` repairs it in place (PUT), without creating a duplicate. Why: installed repos must be fixed by re-running init, and an old-pattern ruleset must not be trusted.
- **D3** [ambiguity] Corrects #71 D2: ruleset ref patterns are fnmatch-style where `*` and a `**` not followed by `/` match within one segment, and `**/` matches zero or more whole segments. #71 D2 read a trailing `**` as crossing segments. Why: the live probes show GitHub does not.
- **D4** [gap] §9.8 step 1 optional ruleset: it counts as covering all branches when it includes `~ALL` or `refs/heads/**/*` (was `refs/heads/**`). Why: under D3 `refs/heads/**` no longer reaches nested branches.

## Verification

`$WF verify --plan`, plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

Done as approved in the issue. No deviations. Spec text in INTEGRATION-SPEC §9.8 step 1 still shows the old patterns; the spec follow-up issue covers it.