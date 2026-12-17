# Work plan: Docs and the 0.3.0 release notes

**Issue:** [#431](https://github.com/mayusuk/agent-loop/issues/431) (feature)
**Branch:** `issue/431-docs-and-the-0-3-0-release-notes`
**Base:** `origin/mint-0.3.0` (integration branch, owner decision; baseline checked on `origin/main @ fd8348e`)
**Status:** Done

## Summary

The starter handler's real mint (#425–#429) and the release gate's live step 10 (#430) ship as 0.3.0 (real-mint plan D9). The handler README and the getting-started guide stop telling owners to leave `mint` out and show `[stages.mint]`; both CHANGELOGs get a `## 0.3.0` section and `Release` becomes `0.3.0`.

## Context

- Plan: `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`, task T7, D9 (release 0.3.0).
- INTEGRATION-SPEC §12.4 already describes the mint subcommand, its self-check and its fix pass (#425).
- `handlers/cmd/agent-loop-claude/docs_test.go` `TestI12_4_ReadmeProfileLeavesMintOut` holds the README to no `[stages.mint]` until these docs.
- `cmd/agent-loop/release_test.go` `TestIssue451_GuideNamesTheCurrentReleaseBaseImage`: the guide's base image must be the newest CHANGELOG release.
- PR #460 (#430) is not merged into `mint-0.3.0` yet; its gate change is described as in its body. `docs/RELEASING.md`, `docs/LIVE-SCENARIO.md`, `internal/releasegate`, `tools/release-gate` and `scripts/` are left to it.

## Approach

Docs and one constant. Turn the leave-mint-out test into one that requires a `[stages.mint]` entry with `["agent-loop-claude", "mint"]` and contract `1.0`, and that no README text says mint is unsupported.

## Steps

- [x] Test: README profile has `[stages.mint]` and does not say mint is unsupported (fails first).
- [x] `handlers/README.md`: mint supported, `[stages.mint]` in the profile, self-check and fix pass, prompt override `mint.md`.
- [x] `docs/GETTING-STARTED.md`: minting with the starter handler, base image 0.3.0.
- [x] `## 0.3.0` in `CHANGELOG.md` and `handlers/CHANGELOG.md`; `Release = "0.3.0"`.

## Acceptance criteria

- No doc tells owners to leave `mint` out.
- Both CHANGELOGs have a `## 0.3.0` section, and `Release` matches.
- The release-notes and version tests pass.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §12.4, real-mint plan T7: the README profile's `[stages.mint]` has the same defaults block as the other stages (`capabilities = ["agent"]`, `runner = "local"`, `time_limit = "2h"`), and `TestI12_4_ReadmeProfileHasMint` requires it with command `["agent-loop-claude", "mint"]` and contract `"1.0"`. Why: the profile example shows every stage the same way.
- **D2** [ambiguity] PRODUCT-SPEC §12: release 0.3.0 is not the PRODUCT-SPEC v0.3 milestone (several projects, remote server). The guide keeps its "v0.2" milestone references, and the 0.3.0 CHANGELOG says v0.3's features are not in it. Why: D9 chose the version number for the real mint only; the milestone scope is unchanged.
- **D3** [gap] TECHNICAL-SPEC T10: the guide's Docker example moves to `agent-loop-base:0.3.0` with this release. Why: the guide must name the newest release's base image (#451 D4).

## Verification

`wf.py verify --plan`, `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

- If #460 changes in review, the 0.3.0 CHANGELOG's gate line may need an edit.

## Outcome

Done as planned. `TestI12_4_ReadmeProfileLeavesMintOut` became `TestI12_4_ReadmeProfileHasMint`, which also checks the guide; `TestI12_4_VersionIsTheRelease` moved to 0.3.0. The guide's base image moved to `agent-loop-base:0.3.0`, as `TestIssue451_GuideNamesTheCurrentReleaseBaseImage` requires. The 0.3.0 CHANGELOG describes #430's gate change from PR #460's body, which is not merged into `mint-0.3.0` yet. No follow-up issues.
