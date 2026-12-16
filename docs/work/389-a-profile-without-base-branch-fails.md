# Work plan: A profile without base_branch fails every stage: 'workspace: base branch: branch name is empty' (spec default is the repo's default branch)

**Issue:** [#389](https://github.com/mayusuk/agent-loop/issues/389) (bug)
**Branch:** `issue/389-a-profile-without-base-branch-fails`
**Base:** `origin/main @ 7fae2f3` (checked before branching)
**Status:** Done

## Summary

An empty `base_branch` now resolves once, at worker start, to the repository's default branch read from GitHub. The workspace, host, handler input and change creation all see that one value. Explicit values win.

## Context

TECHNICAL-SPEC §14 and FR-1 AC4 default `base_branch` to the repository's default branch. Root cause: the worker passed `p.BaseBranch` ("") to `workspace` and handler input, while the GitHub host fell back to "main". `project validate` already read the default branch in its own inline code.

## Approach

`github.ResolveBaseBranch(ctx, client, configured)` is the single resolver. `resolveGitHub` (worker start) calls it and the worker sets `prof.BaseBranch` before building adapters and activities. `project.go` uses the same helper. No workflow code changes (the value arrives through activity config, so no `GetVersion` is needed).

## Steps

- [x] Add `ResolveBaseBranch` with FR-1 AC4 tests (empty on main, empty on trunk, explicit wins).
- [x] Use it in the worker and in project validate.

## Acceptance criteria

- A profile without `base_branch` works; the value is the repository's default branch.
- A non-"main" default branch is honoured.
- An explicit `base_branch` wins.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14: the default is read when the worker starts, so a default-branch rename needs a worker restart. Why: the spec does not say when it is read; once per start keeps every user consistent.

## Verification

Local checks plus linux and darwin (no cgo) builds.

## Risks and open questions

None.

## Outcome

Done as planned. No port method was added (the read is a GitHub client call in the wiring), so the conformance suite is unchanged.
