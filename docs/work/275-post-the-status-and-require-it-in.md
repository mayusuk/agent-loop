# Work plan: Post the status and require it in `release.yml`

**Issue:** [#275](https://github.com/mayusuk/agent-loop/issues/275) (feature)
**Branch:** `issue/275-post-the-status-and-require-it-in`
**Base:** `origin/main @ c2e6c6d` (checked before branching)
**Status:** Done

## Summary

`release-gate status --post` posts the `release-gate` commit status after a full passing run of HEAD. `status --check <tag>` and `scripts/check-release-gate.sh` gate `release.yml` before GoReleaser: patch tag, owner-created success, or a CHANGELOG waiver. `release-notes.sh` shows a waiver; `docs/RELEASING.md` documents the steps.

## Context

TECHNICAL-SPEC §15 Release gate bullet; release-gate plan D2, D5, D11; `internal/releasegate/run.go` Result (#273).

## Approach

Logic in `internal/releasegate/status.go` (CheckTag, PostableDescription, Waiver); CLI in `tools/release-gate/status.go`; the script runs `go run ./tools/release-gate status --check`. Tests use httptest fake APIs and a fake `go` on PATH.

## Steps

- [x] Status logic and CLI with tests
- [x] Script, release.yml, release-notes.sh with tests
- [x] docs/RELEASING.md

## Acceptance criteria

- Owner success passes; other account fails; failure or missing fails naming the gate command; patch tag passes; waiver passes and shows in notes; empty waiver fails.
- `status --post` refuses partial runs and other commits.
- `release.yml` runs the check before anything is published.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §15: when the tag's commit has several `release-gate` statuses, the newest one created by the owner decides, so a later owner failure overrides an earlier success. Why: the API lists newest first and a re-run should be able to withdraw a pass.
- **D2** [gap] TECHNICAL-SPEC §15: the waiver line must start at column 0 inside the `## <version>` section of `CHANGELOG.md` (the core section, not `handlers/CHANGELOG.md`); the first such line counts; a blank reason is not a waiver. The section is found with the same fence rules as `release-notes.sh` section() (a `## ` in a CommonMark fence is not a heading; review R2), so the check and the notes agree. Why: the notes show the waiver the check accepted.
- **D3** [gap] TECHNICAL-SPEC §15: `status --post` also refuses a result whose tiers do not include every tier 0 to 4 with status pass, in addition to Complete, Passed, not Dirty and Commit == HEAD, and refuses a token whose account is not `AGENT_LOOP_GATE_OWNER`. Why: defence in depth for a status that gates releases.
- **D4** [gap] TECHNICAL-SPEC §15: the repository for `status` is `--repo`, else `$GITHUB_REPOSITORY`, else `<owner>/agent-loop`; `--check` reads statuses with `$GITHUB_TOKEN` (release.yml grants `statuses: read`); `--post` uses the owner token like the other subcommands. Why: not stated.
- **D5** [gap] TECHNICAL-SPEC §15: status description is `tiers 0-4 passed; report sha256:<hex>`; a tag must match `vX.Y.Z` exactly (a pre-release suffix is refused), and Z with leading zeros such as `00` counts as 0. Why: the failure message must stay under GitHub's 140-character limit and be unambiguous.
- **D6** [gap] TECHNICAL-SPEC §15: the "Release gate" notes section is appended after the agent-loop-claude section, only for a non-empty waiver.

- **D7** [gap] TECHNICAL-SPEC §15: `--check` order is patch tag, then the CHANGELOG waiver, then the status. A non-blank waiver passes alone: no API call, no `AGENT_LOOP_GATE_OWNER`, no tag lookup (review R1). Why: §15 says the waiver is sufficient, and it is for when GitHub is down.
- **D8** [gap] TECHNICAL-SPEC §15: the status is read for `--sha` (default `$GITHUB_SHA`, else HEAD), the commit being built, and the check fails if the tag (`git rev-parse refs/tags/<tag>^{commit}`) points elsewhere (review R3). Why: "on the tag's commit" must mean the commit GoReleaser publishes.

## Verification

_Anything beyond the repository's standard checks._

## Risks and open questions

_If a question needs the owner, block the issue instead of guessing._

## Outcome

Implemented as planned. Review round 1: R1-R3 fixed in code (D7, D8, D2 amended), R4-R5 tests added. No follow-up issues.
