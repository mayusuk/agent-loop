# Work plan: Docs, changelogs and the 0.6.0 release

**Issue:** [#657](https://github.com/mayusuk/agent-loop/issues/657) (feature), with [#653](https://github.com/mayusuk/agent-loop/issues/653) (bug)
**Branch:** `issue/657-docs-changelogs-and-the-0-6-0-release`
**Base:** `origin/main @ d26f022` (checked before branching)
**Status:** Done

## Summary

Prepares 0.6.0: the changelogs, `Release`, and the docs that called it "the release after 0.5.0". It also settles #653 with the owner's ruling: `init` declares the latest contract for every stage it writes, and says so when the owner typed the command.

## Context

- docs/RELEASING.md step 1 lists what a release bumps. `TestIssue451_GuideNamesTheCurrentReleaseBaseImage` and `TestI12_4_VersionIsTheRelease` check two of them.
- CLAUDE.md, "Keep the user docs current": the guide's version line changes in a release.
- 0.6.0 is a minor release, so its tag needs the release gate's tiers 0, 1, 2 and 4 on the tagged commit. The 0.5.0 history corpus that `scripts/release-notes.sh` needs is there (#575).
- #653: `profileText` in `cmd/agent-loop/init.go` already writes `starterContract` (1.2) for every stage. INTEGRATION-SPEC §12.2 step 6 says it only for the starter handler's stages.

## Approach

- `cmd/agent-loop/init.go`: after the owner types a command for another program, one line names the contract that `init` declares and says to lower it for a handler written for an older one. The profile it writes doesn't change.
- `specs/INTEGRATION-SPEC.md` §12.2 step 6 and §12.4, the guide §7, both changelogs, `handlers/README.md`, `Release` and its test.

## Steps

- [x] #653: a failing test, the line in `init`, the spec and the guide
- [x] The 0.6.0 changelogs, `Release`, and the docs that name the release

## Acceptance criteria

- Both changelogs have a `## 0.6.0` section covering the changes since v0.5.0, with the upgrade notes.
- `Release` is `0.6.0`, and so is everything docs/RELEASING.md step 1 says to bump.
- The guide and the handlers README no longer say "the release after 0.5.0".
- `scripts/release-notes.sh v0.6.0` prints the notes.
- The history recorder passes on the commit to tag, and `base-image-check` passes on `main`.
- #653: §12.2 step 6 says which contract `init` declares for a typed command, and `init` does that.

## Decisions

- **D1** [conflict] INTEGRATION-SPEC §12.2 step 6: which contract `init` declares for a command the owner typed (#653). The ruling of 2026-12-23 (leave `contract` out) can't be applied, because the key is required (§13). Owner: 2026-12-27, `init` declares the latest contract. Folded into §12.2 in this change.
- **D2** [gap] INTEGRATION-SPEC §12.2 step 6: `init` prints one line with the stage and the declared version after a typed command, and not for `agent-loop-claude`, with a path or not, with other arguments. Why: the ruling of 2026-12-23 also asked `init` to tell the owner about the version, and a handler written for an older contract would otherwise get runs it doesn't know. Folded into §12.2 in this change.

## Verification

- `scripts/release-notes.sh v0.6.0`.
- The recorder: `TestFR12AC5_RecordHistoryCorpus` with the build tag `recordhistories` (docs/RELEASING.md step 5).
- `base-image-check` on `main`, started by hand on 2026-12-27.

## Risks and open questions

- The release gate, the tag and the 0.6.0 history corpus come after the merge.
- #650 stays open and is a known issue of 0.6.0 (guide §7).

## Outcome

- CI on the pull request hit a flaky test, #660, which also runs in `release.yml`. Fixed here: the test's check took a late `docker start` for a proxy that wasn't removed. No product code changed.
- Both steps are done as planned. `init` already declared 1.2 for a typed command, so #653 changed its output, the spec and the guide, and not the profile it writes.
- `base-image-check` passed on `main` (`d26f022`) on 2026-12-27, its first run there. This change doesn't touch `images/base`.
- The history recorder passed with this branch's code.
- #655 has nothing left: its D1 to D3 were folded in #656, and its D4 is D1 here.
- After the merge: the release gate on the merged commit, the owner's status, the tag, and the 0.6.0 history corpus in its own pull request.
