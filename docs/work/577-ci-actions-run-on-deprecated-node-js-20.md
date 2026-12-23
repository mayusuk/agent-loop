# Work plan: CI: actions run on deprecated Node.js 20; ci.yml isn't pinned by SHA

**Issue:** [#577](https://github.com/mayusuk/agent-loop/issues/577) (bug)
**Branch:** `pr-#577`
**Base:** `origin/main @ 7398624`
**Status:** In review

## Summary

Moves every action that ran on Node 20 to its first release whose `action.yml` says `using: node24`, and pins `ci.yml` by commit SHA like the other workflows.

## Approach

The runtime was read from each release's `action.yml`, not from its release notes.

| Action | From | To |
|---|---|---|
| `actions/checkout` | v4 / v4.4.0 | v5.0.0 |
| `actions/setup-go` | v5 / v5.6.0 | v6.2.0 |
| `actions/upload-artifact` | v4.6.2 | v6.0.0 |
| `actions/download-artifact` | v4.3.0 | v7.0.0 |
| `goreleaser/goreleaser-action` | v6.4.0 | v7.0.0 |

- `setup-go` v6.0.0's notes announce Node 24, but v6.0.0 and v6.1.0 still declare `node20`. The same holds for `upload-artifact` v5 and `download-artifact` v5 and v6, which had only preliminary support.
- `download-artifact` v5 changed the output path for a single artifact downloaded by ID. The gate downloads by `pattern`, so it isn't affected.
- `setup-go` v6 sets `GOTOOLCHAIN=local` for the whole job, so Go no longer downloads a newer toolchain. Nothing needs one now, but a step that does will fail instead.
- The release gate's seed project (`testdata/e2e-project`) gets the same `checkout` and `setup-go` pins: the gate's delivery tier depends on its `ci` check. (Review of PR #608.)
- The `docker/*` actions in `base-image.yml` already run on Node 24.
- These releases need Actions Runner 2.327.1 or newer, which matters only if `MACOS_RUNS_ON` points at a self-hosted runner.

## Steps

- [x] Update and pin the actions in the four workflows
- [x] Test that every workflow is pinned; update the handlers' mutation test
- [x] Verify

## Acceptance criteria

No action in `.github/workflows/` runs on Node 20, and each is pinned to a full SHA with a version comment.

## Decisions

None.

## Verification

The five local checks. `TestIssue577_EveryWorkflowPinsActionsToCommitSHAs` covers the pinning. The CI, release dry run and base-image logs are reported in the PR.
