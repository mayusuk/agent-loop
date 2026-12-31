# Work plan: Docs, changelogs and the 0.7.0 release

**Issue:** [#672](https://github.com/mayusuk/agent-loop/issues/672) (feature)
**Branch:** `issue/672-docs-changelogs-and-the-0-7-0-release`
**Base:** `origin/main @ daa75f7` (checked before branching)
**Status:** Done

## Summary

Prepares the 0.7.0 release: both changelogs, the starter handlers' version, and the owner's guide for several projects on one deployment, with the upgrade from 0.6.0 and the way back. The release gate, the tag and the 0.7.0 history corpus come later, so this PR is part of #672 and doesn't close it.

## Context

- T9 of `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md`. `docs/RELEASING.md` step 1 lists what changes for a version. The 0.6.0 release PR (#659) is the model.
- The PRs since 0.6.0 changed the guide as they went, so §5 already has "Several projects". What is left is the version, §3, §8, and what the owner's comments on #672 name.
- Tests that tie the version together: `TestIssue451_GuideNamesTheCurrentReleaseBaseImage`, `TestI12_4_*` in `handlers/cmd/agent-loop-claude`, `TestFR12AC5_ThisReleaseCarriesThePreviousCorpus`, and `scripts/release-notes.sh`.

## Approach

Check each upgrade statement by running it before writing it: the real 0.6.0 and 0.7.0 code with a Temporal dev server, a stand-in GitHub on this machine and a fake handler, under a temporary home directory. Write only what was seen or what the code or specs say. Where the product doesn't do what the guide said, file a bug and describe what works.

## Steps

- [x] Changelogs, `Release` and its tests, `handlers/README.md`
- [x] Guide: version, §3, §5, §6, §7
- [x] Guide §8 and §9: upgrading from 0.6.0, an item that can't be moved, going back to 0.6.0
- [x] README.md and the diagrams: check, and change what is out of date
- [x] Run the changed commands and TOML examples as written

## Acceptance criteria

- The guide shows how to add a second project, start to finish. Every command and TOML example in it was run as written, except the commands in D6.
- No user doc says that a deployment runs one project, or asks for a restart to add or remove one.
- The changelog lists 0.6.0's known issue #650 as fixed, and the upgrade notes cover work queued by 0.6.0.
- The release tests pass. The release gate on the tag commit is the owner's, later.
- Open: `internal/workflows/testdata/histories/0.7.0/` is recorded in a follow-up PR after the tag.

## Decisions

- **D1** [open] PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.3 (work a new version can't take over): both say to run a worker of the old version until the item ends, or to abort it. Neither works, because a worker never runs workflow code and nothing polls the old build's workflow tasks (#704). The guide and the changelog say so and give what works: remove the project, set it up again, and label its issues `ready` again. The specs and the server's message stay as they are until #704 is decided. Why: #672 asks for the 0.6.0 worker as the way out, and an owner who follows that waits for good.
- **D2** [open] PRODUCT-SPEC FR-12 AC1, TECHNICAL-SPEC §6.2 step 3 (missing runs): the supervisor doesn't start a run for an issue that has `in-progress` and no workflow, so setting up a removed project again doesn't adopt its items (#705). The guide's §6 now says to replace `in-progress` with `ready`. Why: the guide promised something that doesn't happen.
- **D3** [gap] TECHNICAL-SPEC §6.3 (going back a release): the guide goes back to 0.6.0 by removing every project with 0.7.0 first, then setting up one with 0.6.0. Why: 0.6.0 refuses a config with two projects, and its server refuses to start while work waits in 0.7.0's queues. Both were seen, and the steps were run.
- **D4** [gap] #672 (known issues): the changelog lists #688, #704 and #705, and not #703. Why: #703 is about the release gate in GitHub Actions, which only someone who releases agent-loop runs.
- **D5** [gap] docs/RELEASING.md step 4, #672: the PR references #672 and doesn't close it. Why: the 0.7.0 history corpus can only be recorded after the tag.
- **D6** [gap] #672 (first criterion), 0.7.0 plan T9: these commands of the guide weren't run for this PR. `agent-loop sign`, `brew install`, `brew upgrade` and `agent-loop server init` would change the agent-loop or the Temporal that is installed and running on this machine. `gh api` for a dependency needs an issue on real GitHub. `plan abandon` was run only on a plan that it refuses. The CI step was run with 0.6.0, because it downloads a published release. Why: none of them can be run before the release without touching a running installation or a real repository. This PR doesn't change them, except the version that `brew upgrade` installs.

## Verification

Beyond the repository's checks, on the setup described under Approach:

- 0.6.0 with two items running, upgraded to 0.7.0: both items moved, and the runs that 0.6.0 had queued were taken and run again.
- A second project added to the running server and worker with `agent-loop init`, and with `project reload` after a profile with errors was fixed.
- Two projects: `board`, `item pause|resume` and `log` with and without `--project`, `project pause|resume|validate|reload|remove`, a shared repository, `mint` without a minter, `host check`.
- Back to 0.6.0: refused with two projects, refused while work waits, and working after both projects were removed with 0.7.0.
- The guide's new §3 steps, answered by hand, and the steps for an item that can't be moved, on a fresh setup.
- Every TOML example in the guide, README.md and `handlers/README.md`, loaded with `project validate`: the only errors were the test machine's missing Docker, Dockerfile and secrets.
- The guide's Docker steps (§7) with Docker 29.5.2 and a base image built from this commit, tagged locally as `ghcr.io/mayusuk/agent-loop-base:0.7.0`: `check-environment`, `project validate`, both `docker build` commands, the label (`0.7.0`), the reload and the worker restart, the `PACKAGES_FROM` and here-document examples, and the CI step. No agent run was started in the container. The images were removed afterwards.
- `secrets set` with a made-up value, `mint` with a fake handler, and installing both programs from source.
- An item that 0.7.0 can't take over, with a 0.7.0 build changed so that 0.6.0's items don't replay.

## Risks and open questions

- The changelog describes what a local run can read and use in the words of the guide and TECHNICAL-SPEC §7.2.
- `ghcr.io/mayusuk/agent-loop-base:0.7.0` exists only after the release, so the guide's `docker build` step can't be run before it.

## Outcome

- The changelogs, the starter handlers' version, `handlers/README.md`, the guide and README.md are ready for 0.7.0. README.md's "Where it stands today" was already right and now links to the guide. Both `docs/assets/loop-*.svg` show only the stages, which didn't change, so they stay as they are.
- Not done as #672 says: the way out for an item that can't be moved is not a 0.6.0 worker, because that doesn't work (D1).
- Filed: #704 and #705.
- Not run: the commands in D6. The runs used a stand-in GitHub and a fake handler, not real ones. That an issue with `needs-owner` or `paused` needs those labels removed too was read in `internal/core/pick.go`, not run.
- Still open in #672: the release gate, the tag, and the 0.7.0 history corpus in a follow-up PR after the tag. The corpus recorder was tried on this code in a scratch directory and works.
- Review round 1 (PR #707): R2 to R5 led to changes. R2: the guide says what a handler of your own can read under each runner. R3: the Docker steps were run, and D6 records the commands that weren't. R4: the changelog names both ways the count of #688 can be wrong. R5: two general paragraphs moved above the steps for an item that can't be moved.
