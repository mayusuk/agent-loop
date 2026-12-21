# Work plan: Docs, changelogs and the 0.5.0 release

**Issue:** [#533](https://github.com/mayusuk/agent-loop/issues/533) (feature)
**Branch:** `issue/533-docs-changelogs-and-the-0-5-0-release`
**Base:** `origin/main @ fb23037` (checked before branching)
**Plan:** [docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md](../plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md) (task T7, tracking #526)
**Status:** Done

## Summary

Release step 1 of `docs/RELEASING.md` for 0.5.0, and the docs: the `## 0.5.0` sections of `CHANGELOG.md` and `handlers/CHANGELOG.md` list every issue in the release with the note to upgrade through each minor release, `agent-loop-claude`'s `Release` is `0.5.0`, and GETTING-STARTED gets a contents list and the sections "Upgrading", "Changing the profile" and "Removing a project". handlers/README.md describes the agent-flag allow list and when `check-args` runs. The release gate, the `v0.5.0` tag and the 0.5.0 history corpus are the owner's, after this merges, so this PR is part of #533 and doesn't close it.

## Context

- `docs/RELEASING.md` step 1 (changelogs, `Release`), steps 2 to 5 (gate, tag, corpus) are the owner's after merge.
- Merged since `v0.4.0` (`git log v0.4.0..origin/main`): #527 and #528 (with #523, #534 and the spec follow-ups, PR #537), #529, #530 (#510), #531 (#511), #524, #525, #532 (#480), #477, #479, #498, #509, #470, #564.
- What each change does, from the specs and the work plans in `docs/work/` (Decisions and Outcome): TECHNICAL-SPEC §6.3 "Upgrades", §6.4 "Build wait", §6.5 "Raised daily limit", §7.2 "Agent flags", §14 "Upgrade compatibility"; INTEGRATION-SPEC §3.5 "Argument check"; PRODUCT-SPEC FR-12 AC5, FR-15 AC3, D49, D50.
- Tests that read these files: `handlers/cmd/agent-loop-claude/docs_test.go` (newest handlers CHANGELOG section is `Release`, with its contract versions; README names `Release`), `cmd/agent-loop/release_test.go` (the guide's base image is the newest CHANGELOG release; release notes), `internal/profile/profile_test.go` (the guide's connector example loads), `scripts/release-notes.sh` (needs the 0.4.0 corpus, which #531 committed).
- Owner ruling on #479 D9: `check-args` runs only for a stage whose command is `<program> <stage> <args...>`.

## Approach

- `CHANGELOG.md`: rename `## 0.5.0 (unreleased)` to `## 0.5.0`, add an intro with the upgrade note, and an entry for every merged issue (Added, Changed, Fixed, plus specs and test/release tooling).
- `handlers/CHANGELOG.md`: `## 0.5.0` with contract versions 1.1, agent flags and `check-args` (#479), the review prompt line (#564), the upgrade note.
- `handlers/cmd/agent-loop-claude/main.go` `Release = "0.5.0"`; handlers/README.md release line; its "Agent flags" section states the `check-args` rule precisely.
- `docs/GETTING-STARTED.md`: a contents list; a new "Upgrading" section (stop, upgrade, sign, `server start` moves or refuses, the `build <id>` wait and `host check`, N-1, each minor release); "Changing the profile" moved under it as its own section; "Remove a project" renamed "Removing a project" and linked; base image example to `0.5.0`; the intro's version note.

## Steps

- [x] 1. Changelogs and `Release` 0.5.0 (with the handlers README release line and the guide's base image, which tests tie to them).
- [x] 2. GETTING-STARTED: contents, "Upgrading", "Changing the profile", "Removing a project".
- [x] 3. handlers/README.md: agent flags and `check-args`.
- [x] 4. Outcome, verify, ship.

## Acceptance criteria

- Both changelogs have a `## 0.5.0` section listing every issue in this release, with the upgrade note "upgrade through each minor release".
- The guide's new sections are linked from its contents, and any example commands pass the doc tests.
- Out of this PR (owner, after merge): `internal/workflows/testdata/histories/0.5.0/` exists; the release gate run for `v0.5.0` passes tiers 0, 1, 2 and 4, and its report lists `TestLiveTemporal_Upgrade`.

## Decisions

- **D1** [gap] RELEASING.md, #533: this PR does release step 1 and the docs only. The release gate, the `v0.5.0` tag and the 0.5.0 history corpus (steps 2 to 5) are the owner's after it merges, so the PR says "Part of #533" and #533 stays open for them. Why: the owner asked for that split; the gate runs on the merged commit that gets tagged, and the corpus is recorded from the tag.
- **D2** [ambiguity] PRODUCT-SPEC FR-16 AC4, 0.5.0 plan D7 and T6: the plan says a raised daily limit wakes waiting items when it comes "from the project's profile (restart or reload) or the deployment's `[limits]`", and T6 names `SignalLimits`. FR-16 AC4 says "the project's daily limit", and what merged (#532) wakes items only on a `config` signal that raises the profile's `limits.daily_agent_runs` or `limits.daily_spend`; the deployment config's `[limits]` holds only `agent_runs` (no daily limit), and `project reload` doesn't read it (#525 D1). Reading chosen: FR-16 AC4's, so the changelog says only the profile's daily limits wake items. The plan's D7 and T6 should drop the deployment `[limits]` wording.
- **D3** [gap] RELEASING.md step 1: bumping `Release` also bumps the pinned release in `TestI12_4_VersionIsTheRelease` and the version lines in handlers/README.md, and the guide's base image example moves to `agent-loop-base:0.5.0` (`TestIssue451_GuideNamesTheCurrentReleaseBaseImage` ties it to the newest CHANGELOG section). Why: the tests pin them to the release by design; RELEASING.md step 1 names only the changelogs and `Release`.
- **D4** [gap] GETTING-STARTED "Upgrading", TECHNICAL-SPEC §6.3 "Upgrades": the guide's upgrade steps are: stop the server and every worker, `brew upgrade` both programs, `agent-loop sign` on macOS, then start the server and the workers. The specs say what `server start` does on a new build but not the order of the owner's steps. Why: only one server can hold the API socket, the move runs in the new server's start, and a worker must be restarted to run the new build anyway.
- **D5** [gap] GETTING-STARTED: "Upgrading" is a new top-level §8 before Troubleshooting (now §9), and the guide gets a contents list that links every top-level section plus "Removing a project" (§6, renamed from "Remove a project") and "Changing the profile" (§7). Why: the issue asks for the three sections to be linked from the contents, and the guide had none. The one citation of the guide's §8 outside it, INTEGRATION-SPEC §9.8's "getting-started guide §8" (the Troubleshooting row for `ruleset_bypass_unverified`), now names the section by heading, "Troubleshooting", so a renumbering can't make it stale (review R1). The other citations (TECHNICAL-SPEC's §1, §2, §3–§4 and §7, CHANGELOG's §7) keep their numbers.
- **D6** [gap] handlers/README.md "Agent flags": the README states #479 D9's owner ruling (check only extra args) as the rule `check-args` follows: a stage is checked only when its command is `<program> <stage> <args...>` with `<stage>` its own name, and never a docker stage. INTEGRATION-SPEC §3.5 still says "for each stage whose program is on the owner's `PATH`"; amending it is already in spec follow-up #548. Why: the README must describe what the handler and validate do.
- **D7** [gap] TECHNICAL-SPEC §14 "History corpus", RELEASING.md step 5: v0.5.0's recorder fails its `merging` scene on 0.5.0's code, because from #564 a score-2 finding goes back to the coder and the scene had no address handler. So `scripts/record-histories.sh v0.5.0`, which uses the tag's own recorder, fails and isn't changed. The 0.5.0 corpus was recorded with the script's steps by hand, with the fixed recorder (PR #575) copied into a worktree of v0.5.0. The workflow code is v0.5.0's, since the recorder is a test file under build tag `recordhistories`. The fixed recorder builds on v0.4.0 and v0.5.0, and tags from v0.6.0 carry it. RELEASING.md now has a step that runs the recorder on the release commit before tagging (PR #575 review R3). Why: a tag can't be changed after it is pushed, and the corpus must come from the release's workflow code.

## Verification

Standard checks; the doc tests above cover the changelog sections, `Release`, the README release line and the guide's base image. `scripts/release-notes.sh v0.5.0` prints both sections.

## Risks and open questions

None.

## Outcome

- `CHANGELOG.md` `## 0.5.0` (renamed from `0.5.0 (unreleased)`): an intro with the upgrade note, and entries for #530 (#510), #529, #525, #532 (#480), #477, #479, #524, #564, #527, #528 and #523 (PR #537, with its folded spec follow-ups), #498, #531 (#511), #509 and #470. The raised-limit entry says only the profile's daily limits wake items (D2).
- `handlers/CHANGELOG.md` `## 0.5.0`: agent flags and `check-args` (#479), the review prompt line (#564), contract 1.1, the upgrade note. `Release = "0.5.0"`, with the test that pins it and the README's version lines (D3).
- GETTING-STARTED: a contents list; new §8 "Upgrading" (steps, the move on `server start`, the refusal and its options, the `build <id>` wait, `host check`, N-1 and each minor release); "Removing a project" (renamed) and "Changing the profile" linked; Troubleshooting is §9 with a row for the build wait; the base image example is `0.5.0` (D4, D5).
- handlers/README.md "Agent flags": when `check-args` runs, per #479 D9's owner ruling (D6), and `stage_args_unchecked`.
- Deviation: the issue's last two acceptance criteria (the 0.5.0 corpus and the `v0.5.0` release gate run) aren't in this PR (D1); the owner does them after it merges, so #533 stays open. No follow-up issues filed.
- Review round 1 (PR #570): all three findings led to changes, none pushed back. R1: INTEGRATION-SPEC §9.8 cites the guide's "Troubleshooting" by name instead of §8, and D5 names that citation. R2: the changelog's Specs entry lists the spec follow-ups PR #537 closed (#534, #536, #349, #384, #396, #405, #490, #492, #494, #496, #499, #501, #503, #505, #507). R3: the build-wait Troubleshooting row covers mints and plans, which cannot be aborted.
