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
- [x] Guide §8 and §9: upgrading from 0.6.0, work that can't be moved, going back to 0.6.0
- [x] README.md and the diagrams: check, and change what is out of date
- [x] Run the changed commands and TOML examples as written

## Acceptance criteria

- The guide shows how to add a second project, start to finish. Every command and TOML example in it was run as written, except the commands in D6.
- No user doc says that a deployment runs one project, or asks for a restart to add or remove one.
- The changelog lists 0.6.0's known issue #650 as fixed, and the upgrade notes cover work queued by 0.6.0.
- The release tests pass. The release gate on the tag commit is the owner's, later.
- Open: `internal/workflows/testdata/histories/0.7.0/` is recorded in a follow-up PR after the tag.

## Decisions

- **D1** [conflict] PRODUCT-SPEC FR-12 AC5, TECHNICAL-SPEC §6.3 (work a new version can't take over): both specs, the 0.7.0 plan (T9, Risks) and #672 said to run a worker of the old version or to abort the item, and neither worked, because no worker runs workflows. Owner: fix #704 in 0.7.0 before the release (2026-12-31). #704 (PR #715) added `agent-loop restart <workflow>`, made `item abort` work on a stuck item, and corrected both specs (PRODUCT-SPEC D55; its decisions are in #714). The guide has that text, and this PR corrects T9 and the Risks line of the plan. Why: an owner who followed the old advice waited for good.
- **D2** [conflict] PRODUCT-SPEC FR-12 AC1, TECHNICAL-SPEC §6.2 step 3 (missing runs): both said that the supervisor starts missing runs, and it didn't, so a removed project that was set up again left its items stopped. Owner: fix #705 in 0.7.0 before the release (2026-12-31). #705 (PR #710) built it, and the specs say how (its decisions are in #709). The guide's §6 has that text, with no label change. Why: the specs were right and the code wasn't.
- **D3** [gap] TECHNICAL-SPEC §6.3 (going back a release): the guide goes back to 0.6.0 by removing every project with 0.7.0 first, then setting up one with 0.6.0, and putting `ready` back on its items. Plans are finished on 0.7.0 first. A plan that is left does nothing on 0.6.0, and after the next upgrade the project is removed and set up once more, so that its items and plans continue. Why: 0.6.0 refuses a config with two projects, its server refuses to start while work waits in 0.7.0's queues, and it doesn't take up a removed project's items as 0.7.0 does (#705). It knows plans only from its own project workflow, so it ignores a merge of an open proposal and doesn't refuse `mint`. 0.7.0 reads the unfinished plans only when a project starts with no state (#705 D10), which an upgrade alone doesn't give. What 0.6.0 and 0.7.0 do was seen, the reasons were read in the code, and the steps were run.
- **D4** [gap] #672 (known issues): the changelog lists #688, #719 and #720, and not #703 or #717. Why: an owner can meet the first three: #719 is a second way to get the extra try that #688 describes, and it also affects environment fixes, and #720 prints a stack trace right above the message that the upgrade steps tell the owner to read. #703 is about the release gate in GitHub Actions, which only someone who releases agent-loop runs. #717 is about `agent-loop restart` on a run that was ended from outside agent-loop: it answers as if the run had been stuck, and no work is harmed, so an owner won't notice it.
- **D5** [gap] docs/RELEASING.md step 4, #672: the PR references #672 and doesn't close it. Why: the 0.7.0 history corpus can only be recorded after the tag.
- **D6** [gap] #672 (first criterion), 0.7.0 plan T9: these commands of the guide weren't run for this PR. `agent-loop sign`, `brew install`, `brew upgrade` and `agent-loop server init` would change the agent-loop or the Temporal that is installed and running on this machine. `gh api` for a dependency needs an issue on real GitHub. The CI step was run with 0.6.0, because it downloads a published release. Why: none of them can be run before the release without touching a running installation or a real repository. This PR doesn't change them, except the version that `brew upgrade` installs.

## Verification

Beyond the repository's checks, on the setup described under Approach:

- 0.6.0 with two items running, upgraded to 0.7.0: both items moved, and the runs that 0.6.0 had queued were taken and run again.
- A second project added to the running server and worker with `agent-loop init`, and with `project reload` after a profile with errors was fixed.
- Two projects: `board`, `item pause|resume` and `log` with and without `--project`, `project pause|resume|validate|reload|remove`, a shared repository, `mint` without a minter, `host check`.
- Back to 0.6.0: refused with two projects, refused while work waits, and working after both projects were removed with 0.7.0.
- The guide's new §3 steps, answered by hand, on a fresh setup.
- Every TOML example in the guide, README.md and `handlers/README.md`, loaded with `project validate`: the only errors were the test machine's missing Docker, Dockerfile and secrets.
- The guide's Docker steps (§7) with Docker 29.5.2 and a base image built from this commit, tagged locally as `ghcr.io/mayusuk/agent-loop-base:0.7.0`: `check-environment`, `project validate`, both `docker build` commands, the label (`0.7.0`), the reload and the worker restart, the `PACKAGES_FROM` and here-document examples, and the CI step. No agent run was started in the container. The images were removed afterwards.
- `secrets set` with a made-up value, `mint` with a fake handler, and installing both programs from source.
- After #704 and #705 were merged, on the merged code: the upgrade with queued runs, the second project, the refusals and the steps for going back, and the upgrade after it, again.
- Items and a mint that 0.7.0 can't take over, with the real 0.6.0 and a 0.7.0 build changed so that they don't replay: the server's message, the board, `host check`, the refused `item pause` and `mint`, then `agent-loop restart` for an item and the mint and `item abort` for the other item. The restarted item ran again after about 2 minutes, the other got `aborted`, and the mint could be run again.
- `project remove` and `init` for that project: with no label change the item went on, and the aborted one stayed aborted.
- `TestLiveFR12AC5_RestartOfWorkThatCantMove` with `AGENT_LOOP_LIVE=1`, on a Temporal dev server of its own: `agent-loop restart` for a stuck plan, which created only the issue that was missing, and for an item in review. Its older build is this code with a changed workflow, not 0.6.0.
- Plans when going back to the real 0.6.0 (review round 2), with a fake minter and the stand-in's pull requests:
  - An open proposal: merged on 0.6.0, it created no issues in 130 seconds and nothing said so. `mint` wasn't refused and opened a second proposal. With both closed, a new mint and its merge created the issues on 0.6.0.
  - A materialise stopped after the first of two issues: 0.6.0 created no more in 130 seconds.
  - Back on 0.7.0, the upgrade alone continued none of them within 2 to 3 minutes. After `project remove` and `init` the merged plan and the half-finished one got their missing issues, each once, the open proposal was watched again and worked when merged, and an item left `in-progress` ran again.
  - Finished on 0.7.0 before going back: a merged, a closed and an abandoned plan (`plan abandon` after an invalid task list) each left the board.
  - When 0.7.0 had queued work in the last seconds, the first `server start` of 0.6.0 stopped with `missing active task queues` after 30 seconds even with every project removed. The second one started.

## Risks and open questions

- The changelog describes what a local run can read and use in the words of the guide and TECHNICAL-SPEC §7.2.
- `ghcr.io/mayusuk/agent-loop-base:0.7.0` exists only after the release, so the guide's `docker build` step can't be run before it.

## Outcome

- The changelogs, the starter handlers' version, `handlers/README.md`, the guide and README.md are ready for 0.7.0. README.md's "Where it stands today" was already right and now links to the guide. Both `docs/assets/loop-*.svg` show only the stages, which didn't change, so they stay as they are.
- Not done as #672 says: the way out for work that can't be moved is `agent-loop restart`, not a 0.6.0 worker (D1).
- Filed: #704 and #705, both fixed before this PR.
- Not run: the commands in D6. The runs used a stand-in GitHub and a fake handler, not real ones. That an issue with `needs-owner` or `paused` needs those labels removed too when going back to 0.6.0 was read in `internal/core/pick.go`, not run.
- Still open in #672: the release gate, the tag, and the 0.7.0 history corpus in a follow-up PR after the tag. The corpus recorder was tried in a scratch directory before #704 and #705 were merged, and worked.
- Review round 1 (PR #707): every finding led to a change, none pushed back. R1: the owner had #704 and #705 fixed first, D1 and D2 carry the ruling, and the plan's T9 and Risks are corrected. R2: the guide says what a handler of your own can read under each runner. R3: the Docker steps were run, and D6 records the commands that weren't. R4: the changelog names both ways the count of #688 can be wrong. R5: the two general paragraphs are out of the steps for stuck work, whose text now comes from #704.
- Review round 2 (PR #707): both findings led to a change. R6: the guide says what happens to plans when you go back to 0.6.0, and what to do before, during and after. The finding's suggested text said to leave a plan until 0.7.0 runs again, but the runs showed that the upgrade alone doesn't continue it, so the guide adds `project remove` and `init`. R7: the guide and the changelog say that the stack trace is harmless and that the message below it counts (#720), and #719 is a known issue beside #688.
