# Work plan: Specs: fold the CI, image and profile follow-ups

**Issue:** [#468](https://github.com/mayusuk/agent-loop/issues/468) (feature)
**Branch:** `issue/468-specs-fold-the-ci-image-and-profile`
**Base:** `origin/main @ c8729a6` (checked before branching)
**Status:** Done

## Summary

Folds the decisions of spec follow-ups #390, #415 and #453 into TECHNICAL-SPEC. Docs only. #394 is not folded: its decisions describe the self-hosted macOS runner of PR #395, which is still open and unmerged, so whether that change lands is a question for the owner.

## Context

Earlier folds: #267, #474 (#466). The four issues cite TECHNICAL-SPEC only: T10 (base image), §7.3 (credentials in a run), §13 (the profile-key table, which #390 calls §14), §14 (Platform row, live tier 4) and the release-gate plan's tier 4. What is built on `origin/main @ c8729a6`:

- `images/base/Dockerfile` installs `gh` from the release tarball with pinned SHA-256s (#451, merged).
- `scripts/release-gate-bootstrap.sh` and `tools/release-gate/runcmd.go` build with `--pull --no-cache` and `--no-cache` (#451).
- `cmd/agent-loop/release_test.go` checks the guide's `agent-loop-base:<version>` against the newest CHANGELOG section (#451 D4).
- `CHANGELOG.md` has the 0.2.0 known issue and the 0.2.1 section (#451 D5).
- `github.ResolveBaseBranch` resolves an empty `base_branch` at worker start (#389, merged).
- `CredentialHelperMain` treats `ENOTCONN` from the half-close as not an error (#328, merged).
- `.github/workflows/ci.yml` still runs the macOS leg on `macos-latest`, and `docs/CI-RUNNER.md` does not exist: #393's PR #395 is open.

## Approach

Each entry is written into the section it cites, or marked as already covered (where) or needing no change (why). TECHNICAL is "TECH".

- **#390** D1: TECH §13 profile-key table, `base_branch` row (the default is read from the code host at worker start and by `project validate`; a rename needs a worker restart; a set value wins). The issue cites §14, but the key table is in §13.
- **#394** D1, D2, D3: not folded. They describe `ci.yml` and `docs/CI-RUNNER.md` as PR #395 changes them, and #395 is open, so the spec would describe CI that does not exist. #395 carries its own TECH §14 Platform row edit. Question for the owner; the issue stays open (`Refs`).
- **#415** D1: TECH §7.3, the credential helper bullet (one exchange is one request and one answer, the server closes after a complete request, the half-close is advisory and `ENOTCONN` is not an error).
- **#453** D1 (owner: issue #451): TECH T10, `gh` from the `cli/cli` release tarball with per-architecture SHA-256s, replacing "GitHub's signed apt repository". Work plan #163 D3 is a historical record and is not edited. D2: TECH T10 (bumping `GH_VERSION` updates both checksums; another architecture fails the build). That `GH_VERSION` stays 2.106.0 is a fact about one change, not a rule, so the version number is not written into the spec. D3: TECH §14 tier 4 row (the Docker run's builds and their flags; `release-gate.yml` builds on a fresh runner); the release-gate plan is not edited, since TECH §14 now holds the rule. D4: TECH T10 (the guide's `FROM` names the newest CHANGELOG version; a release test checks it). D5 (owner ruling 2026-12-16): TECH T10 (no `0.2.0` image; the first is `0.2.1`); the release notes part is covered by `CHANGELOG.md` `## 0.2.0` known issues and `## 0.2.1`, and the guide's move is covered by D4 (it is now at 0.3.0).

## Steps

- [x] Edit TECHNICAL-SPEC
- [x] Verify

## Acceptance criteria

Every decision in the listed issues is reflected in the specs, marked as covered, or listed as a question for the owner. `wf.py verify --plan` passes.

## Decisions

None.

## Verification

`wf.py verify --plan`.

## Risks and open questions

Question for the owner, left open (`Refs`): #394 (merge or close PR #395). See the PR.

## Outcome

Done as in Approach. PRODUCT-SPEC and INTEGRATION-SPEC needed no change: none of these decisions cite them, and none changes product behaviour.

Not folded, question for the owner (spec issue stays open):

- #394 D1–D3: the self-hosted macOS runner rule belongs in TECH §14 Platform once PR #395 is merged. #395 already makes that edit, so merging it folds #394; closing it unmerged closes #394 too, as the issue says.

Review round 1: merged `origin/main` (the T10 conflict kept both sides: this branch's #451 D1–D5 text plus main's `agent-loop-base:0.3.0` / #431 D3 reference). R1 led to a change: §7.3 now says the `ENOTCONN` rule covers only the local runner's `agent-loop credential-helper` (`credhelper.go`), not the `node` client in a docker run. The nit led to a change: `ResolveBaseBranch`'s comment cites TECHNICAL-SPEC §13. No pushbacks.
