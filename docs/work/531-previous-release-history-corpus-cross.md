# Work plan: Previous-release history corpus, cross-version replay, and the tier 1 upgrade test

**Issue:** [#531](https://github.com/mayusuk/agent-loop/issues/531) (feature)
**Branch:** `issue/531-previous-release-history-corpus-cross`
**Base:** `origin/main @ fd6245f` (checked before branching)
**Status:** Done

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
5. **`TestLiveTemporal_Upgrade`** (`internal/workflows/live_upgrade_release_test.go`): extracts the previous tag with `git archive` (leaving the repository's worktrees alone), copies in `upgrade_oldworker_test.go` (build tag `upgradeworker`), builds that package's test binary there, and runs it as the old build's workflow worker against a dev server the test starts. This process runs the activities (for both builds) on one fake. In one project it stops items in in_review, paused, escalated (needs-owner) and checking and a mint in progress; in a second, a plan in `materialise_escalated` (a project refuses a mint while a plan is unmaterialised, so the two can't share one). stops the old worker, starts the current build's workers, makes it current, runs `MovePinned` with `TemporalMover`, then resumes, removes `needs-owner`, pauses and aborts, releases the held handlers, and waits for each to merge, escalate, end or materialise. A workflow that gets no workflow task within the deadline fails it. `AGENT_LOOP_UPGRADE_NO_MOVE=1` skips the move, to show it fails.
6. **Tier 1**: the gate's tier 1 runs and expects `_Upgrade` and `_FR12AC5_MovedItemRunsOnTheNewBuild`; `release-gate.yml`'s tier 1 job fetches tags.

## Steps

- [x] 1. Recorder and its build check (`go vet -tags recordhistories` in a test).
- [x] 2. `scripts/record-histories.sh`, and the 0.4.0 corpus recorded with it.
- [x] 3. Corpus replay test, and the machine-details check over the corpus.
- [x] 4. Release-notes corpus check with tests, and docs/RELEASING.md.
- [x] 5. `TestLiveTemporal_Upgrade` with the old-build worker.
- [x] 6. Tier 1 list and `release-gate.yml` tags.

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
- **D7** [ambiguity] TECHNICAL-SPEC §14 "Upgrade test": "builds the previous release's `agent-loop` from its tag" is read as building the previous release's workflow code from its tag (its `internal/workflows` test binary with `upgrade_oldworker_test.go`, build tag `upgradeworker`, copied in when the tag lacks it) and running it as that build's workflow worker in its own process. The activities, for both builds, run in the test's process on one fake adapter, and server start's move is `MovePinned` with the Temporal mover run in the test. Other reading: run the previous release's `agent-loop server start` binary. Why: the released binary has no fake adapters, so it can't run without GitHub, which the spec rules out; the workflow code is what versioning pins and what the move replays. The agent runs held across the upgrade finish on the old build's activity workers, which stop after the move.
- **D8** [gap] TECHNICAL-SPEC §14 tier 1 (#530 D7): `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild` is added to tier 1's pattern and required list next to `TestLiveTemporal_Upgrade`, not folded into it. Why: it checks what the upgrade test doesn't (an unmoved item gets no task, the listing, the log line, the override event, an idempotent second start) on a same-code move, so a failure there points at the move rather than at cross-version code. The tier 1 job fetches the tags (`fetch-depth: 0`), since the upgrade test needs the previous tag, and fails naming `git fetch --tags` without it.
- **D9** [gap] TECHNICAL-SPEC §14 "Upgrade test": the previous release is N-1 as in D2, its tag `v<N-1>`; `AGENT_LOOP_UPGRADE_NO_MOVE=1` skips the move so the test can be seen failing, naming each workflow still on the stopped build. Why: the acceptance criteria ask for that failure to be shown.
- **D10** [gap] TECHNICAL-SPEC §6.3 "Upgrades" (#530 D3): when the SDK's replay error names the diverging event only by its ID or position (`lookup failed for scheduledEventID ... scheduleEventID: 64`, `... expected in history event position 113`), the replay check (`ReplayCheck`, used by server start's move, and the corpus replay) names it by its type and activity from the history: `history event ActivityTaskScheduled (activity CheckGates), event 64, which the replay doesn't produce`. Why: #530 D3 names the event, and these errors give only a number. (The first push also recovered replayer panics; review R5 showed the SDK already reports these as errors, so that was removed.)
- **D11** [gap] #511 acceptance criterion "removing a `workflow.GetVersion` guard from an existing change makes the replay test fail": the corpus's merging history has a review with one non-blocking finding (score 2), so the `address-threshold` guard (#564, added after 0.4.0) is exercised. Deleting that guard, keeping the new path, fails the replay naming `0.4.0/item_merging.json` and event 113. Deleting a guard that 0.4.0 already had does not fail on the 0.4.0 corpus: its histories recorded version 1 for it and the Go SDK skips a version marker no call asks for; the older hand-recorded histories (TestT16) cover those. Why: the criterion needs a corpus history that takes a guarded change's old path.
- **D12** [gap] TECHNICAL-SPEC §14 "History corpus" (review R4): beyond the listed states, the corpus also records the other states an open item or plan waits in: escalated for needs_owner, blocked (on an open dependency), aborted (the workflow stays open), and the project holding a plan in mint_escalated and in plan_proposed. `materialising` is not recorded: the materialise activity runs on the fake with no handler to hold, so there's no stable point to record; the plan workflow's open wait is covered by `materialise_escalated`. corpus.json's state strings must match `corpusStates` exactly (review R3).

## Verification

Standard checks. Locally: `scripts/record-histories.sh v0.4.0` (recorder on a dev server), and `AGENT_LOOP_LIVE=1 go test ./internal/workflows -run 'TestLiveTemporal_(Upgrade|FR12AC5)'`, once as is and once with `AGENT_LOOP_UPGRADE_NO_MOVE=1` (must fail); and a throwaway run with a `GetVersion` guard removed (must fail naming the history and event).

## Risks and open questions

- The v0.4.0 harness may differ in ways `git grep` doesn't show; the script run proves the recorder compiles there.
- The old build's activities run on the current code in this process, since the fake's state can't cross processes; the workflow code, which is what versioning pins, is the old release's.

## Outcome

- The recorder (`record_corpus_test.go`, tag `recordhistories`) records 16 histories plus `corpus.json`, recorded again after rebasing onto #563 and #564 so the merging history carries a non-blocking finding (D11); `scripts/record-histories.sh v0.4.0` recorded the committed `testdata/histories/0.4.0/` (1.1 MB) with v0.4.0's code in about 45 s. `TestFR12AC5_RecorderBuilds` vets both build-tagged files so they can't rot.
- `TestFR12AC5_ReplayPreviousReleaseCorpus` replays all 16 on this code and checks the corpus covers every state; the machine-details check covers the corpus.
- Demonstrations (throwaway, not committed): deleting the `address-threshold` guard in `item.go` (keeping its new path) fails the replay test with `0.4.0/item_merging.json (item/p/3, merging) doesn't replay on this code: history event SignalExternalWorkflowExecutionInitiated, event 113, which the replay doesn't produce`. Replacing the gates-before-review guard with its old branch fails every item history past implementing with `history event ActivityTaskScheduled (activity CheckGates), event 64, which the replay doesn't produce`; that divergence panicked the SDK's replayer, which would also have crashed server start's move: fixed (D10).
- `TestLiveTemporal_Upgrade` passes locally in about 35 s (it builds v0.4.0's worker, then two projects); with `AGENT_LOOP_UPGRADE_NO_MOVE=1` it fails: `item 3 merges or escalates after the upgrade: not within 3m0s; ... item/.../3 on build "0.4.0-...": workflow task Scheduled since ... (stopped getting workflow tasks)`, naming every item and the mint.
- Deviations: the upgrade test extracts the tag with `git archive` instead of a worktree; it runs the plan in a second project, since a project refuses a mint while a plan is unmaterialised; an item whose base moved when another merged first escalates on its base updates in this harness (its fake git can't merge bases), so items are checked to merge or escalate after the move, as the spec says.
- Live tests run in CI only through the release gate's tier 1 (they skip without `AGENT_LOOP_LIVE=1`).
