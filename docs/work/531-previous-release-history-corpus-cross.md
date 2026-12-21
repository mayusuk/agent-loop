# Work plan: Previous-release history corpus, cross-version replay, and the tier 1 upgrade test

**Issue:** [#531](https://github.com/mayusuk/agent-loop/issues/531) (feature)
**Branch:** `issue/531-previous-release-history-corpus-cross`
**Base:** `origin/main @ fd6245f` (checked before branching)
**Status:** Draft

## Summary

Each release now leaves a corpus of workflow histories, recorded with its own code, for every state an item, mint, plan, project and deployment workflow can stop in, and CI replays the previous release's corpus on the current code. A live tier 1 test, `TestLiveTemporal_Upgrade`, runs the previous release's workflow code built from its tag, stops items, a mint and a plan in those states, upgrades to the current build the way `server start` does, and drives each to merge or escalation. Closes #511.

## Context

- TECHNICAL-SPEC §14 "Upgrade compatibility" (N-1, the corpus under `internal/workflows/testdata/histories/<version>/`, recorder build tag `recordhistories`, `scripts/record-histories.sh <tag>`, the release step, `TestLiveTemporal_Upgrade` in tier 1), §6.3 "Upgrades" (the move, #530). Plan `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md` T5, D4 to D6; #511.
- Existing recorders (`TestT16_Record*`, `TestT8_RecordSlotHistories`, ...) drive the fake-adapter harness (`newWF`, `newMintWF`, handlers) on a dev server and save scrubbed histories with `saveHistory`/`scrub`. All the harness pieces the recorder needs exist at `v0.4.0` too (checked with `git grep`), so the same recorder file compiles in a `v0.4.0` worktree.
- `TestT16_ReplayRecordedHistories` replays a fixed list of hand-recorded histories.
- #530 gives `workflows.MovePinned` and `TemporalMover` (what `server start` runs) and `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild` (same-code move); its D7 left that test's place in tier 1 to this issue.
- Release gate tier 1: `internal/releasegate/run.go` runs `^TestLiveTemporal_(DevServer|ComposeStack|CapableHostWait)$` and expects each. `release-gate.yml` checks out with the default depth (no tags).
- The release check on `CHANGELOG.md` sections is `scripts/release-notes.sh` (tests in `cmd/agent-loop/release_test.go`), which `release.yml` runs before publishing.
- #532 (PR #563) left replaying the 0.4.0 corpus to this issue.

## Approach

1. **Recorder** `internal/workflows/record_corpus_test.go` (build tag `recordhistories`), `TestFR12AC5_RecordHistoryCorpus`. One dev server and one fake harness per scenario; each scenario drives the loop to its stop state and saves the open workflow's history (scrubbed as before) to `$AGENT_LOOP_CORPUS_DIR` (default `testdata/histories/$AGENT_LOOP_CORPUS_VERSION/`), plus a `corpus.json` manifest (file, workflow ID, state). Scenarios: item implementing, checking, in_review, addressing, merging, escalated (round limit), escalated (gate failed), paused, waiting_limit, waiting for a slot (with the deployment workflow), a mint in progress, a plan in `materialise_escalated`, and the first runs of a project and an item that continued as new. Uses only harness code `v0.4.0` has.
2. **`scripts/record-histories.sh <tag>`**: adds a detached worktree of the tag in a temp directory, copies the recorder in when the tag lacks it, runs it with `AGENT_LOOP_LIVE=1`, writes into this checkout's `internal/workflows/testdata/histories/<version>/`, removes the worktree. Then record the 0.4.0 corpus.
3. **Replay** `TestFR12AC5_ReplayPreviousReleaseCorpus`: N-1 is `CHANGELOG.md`'s second version heading; every corpus version from N-1 on is replayed, each history under its manifest's workflow ID, and a failure names the history and the diverging event (`divergedEvent`). A missing N-1 corpus fails. The machine-details check covers the corpus.
4. **Release check**: `scripts/release-notes.sh <tag>` (full mode) fails when the version before the tag's in `CHANGELOG.md` has no corpus directory, for tags from 0.5.0 on. Tests in `release_test.go`. `docs/RELEASING.md` gets the corpus step.
5. **`TestLiveTemporal_Upgrade`** (`internal/workflows/live_upgrade_test.go`): adds a worktree of the previous tag, copies in `upgrade_oldworker_test.go` (build tag `upgradeworker`), builds that package's test binary there, and runs it as the old build's workflow worker against a dev server the test starts. This process runs the activities (for both builds) on one fake. It stops items in in_review, paused, escalated (needs-owner) and checking, a mint in progress and a plan in `materialise_escalated`, stops the old worker, starts the current build's workers, makes it current, runs `MovePinned` with `TemporalMover`, then resumes, removes `needs-owner`, pauses and aborts, releases the held handlers, and waits for each to merge, escalate, end or materialise. A workflow that gets no workflow task within the deadline fails it. `AGENT_LOOP_UPGRADE_NO_MOVE=1` skips the move, to show it fails.
6. **Tier 1**: the gate's tier 1 runs and expects `_Upgrade` and `_FR12AC5_MovedItemRunsOnTheNewBuild`; `release-gate.yml`'s tier 1 job fetches tags.

## Steps

- [x] 1. Recorder and its build check (`go vet -tags recordhistories` in a test).
- [x] 2. `scripts/record-histories.sh`, and the 0.4.0 corpus recorded with it.
- [x] 3. Corpus replay test, and the machine-details check over the corpus.
- [x] 4. Release-notes corpus check with tests, and docs/RELEASING.md.
- [ ] 5. `TestLiveTemporal_Upgrade` with the old-build worker.
- [ ] 6. Tier 1 list and `release-gate.yml` tags.

## Acceptance criteria

- `internal/workflows/testdata/histories/0.4.0/` holds a history for every listed state, and the replay test replays them all on the current code.
- Removing a `workflow.GetVersion` guard from an existing change makes the replay test fail and name the history and event (shown in the PR with a throwaway commit or a test).
- `TestLiveTemporal_Upgrade` passes on the dev server, and fails when T4's move is disabled (an item stops getting workflow tasks).
- The release test fails when the previous version's corpus directory is missing.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 "History corpus": each corpus directory has a `corpus.json` manifest listing each history's file, workflow ID and state, and the replay runs each under its workflow ID. Why: some histories (slot tokens) name their workflow ID, and the manifest makes the states each corpus covers visible.
- **D2** [gap] TECHNICAL-SPEC §14 "History corpus": N-1 is the second `## X.Y.Z` heading of `CHANGELOG.md` (the first is the version in development). The replay test replays every corpus whose version is at least N-1 and fails when N-1's is missing. Why: the code's own version is the top section, and the changelog is already the release's source of the version.

- **D3** [gap] TECHNICAL-SPEC §14 "History corpus": the recorder is `TestFR12AC5_RecordHistoryCorpus`, run with `AGENT_LOOP_LIVE=1`, `AGENT_LOOP_CORPUS_VERSION=<version>` and an optional `AGENT_LOOP_CORPUS_DIR`; `scripts/record-histories.sh <tag>` records with the tag's code into `testdata/histories/<tag without v>/`, replacing that directory, and uses this checkout's recorder when the tag has none (0.4.0). Why: the spec names the script and the tag, not the interface.
- **D4** [gap] TECHNICAL-SPEC §14 "History corpus": the corpus's waiting_limit history is a provider-limit wait (reason `provider_limit`); a daily-limit wait isn't recorded separately, since the item workflow code that waits is the same and the daily count lives in the projection. The project and deployment histories are a project holding a slot with a waiter and the deployment that granted it, and a project run that continued as new with an item open. A continue-as-new history is the first run, ended by continue-as-new (an item paused past its event limit). Why: the spec lists the states, not how to reach them.
- **D5** [gap] TECHNICAL-SPEC §14 "History corpus": every corpus must hold a history for each listed state (the replay test checks `corpus.json`), so a recorder change can't drop one silently. Why: AC1 asks for every state.
- **D6** [gap] TECHNICAL-SPEC §14 "Release step": the release check is `scripts/release-notes.sh` (full mode, run by `release.yml` before publishing). For a tag from 0.5.0 on it fails when the next `## X.Y.Z` heading below the tag's section in `CHANGELOG.md` has no `testdata/histories/<that version>/corpus.json`; a tag with no section below it, and tags before 0.5.0, aren't checked. The corpus is recorded after the tag is pushed (`docs/RELEASING.md` step 5), patch releases included, and merged to `main`. Why: a release's corpus has to be recorded from its tag, so it can only exist after the tag; the check therefore sits on the next release.

## Verification

Standard checks. Locally: `scripts/record-histories.sh v0.4.0` (recorder on a dev server), and `AGENT_LOOP_LIVE=1 go test ./internal/workflows -run 'TestLiveTemporal_(Upgrade|FR12AC5)'`, once as is and once with `AGENT_LOOP_UPGRADE_NO_MOVE=1` (must fail); and a throwaway run with a `GetVersion` guard removed (must fail naming the history and event).

## Risks and open questions

- The v0.4.0 harness may differ in ways `git grep` doesn't show; the script run proves the recorder compiles there.
- The old build's activities run on the current code in this process, since the fake's state can't cross processes; the workflow code, which is what versioning pins, is the old release's.

## Outcome

_Filled in before shipping._
