# Work plan: Issue status workflow fails at startup on every merge since 2026-12-03; linked issues aren't closed

**Issue:** [#576](https://github.com/mayusuk/agent-loop/issues/576) (bug)
**Branch:** `issue/576-issue-status-workflow-fails-at-startup`
**Base:** `origin/main @ 9213da7` (checked before branching)
**Status:** Done

## Summary

Since 2026-12-02 GitHub blocks `pull_request_target` on public repositories by default, so `wf-issue-status.yml` ended in `startup_failure` on every merge. The workflow now runs on the push to `main` that a merge makes, looks up the PR behind that commit, and then marks its issues done. An issue that the PR only mentions, such as "Part of #n", now stays open. No repository setting changes.

## Context

- **Root cause (proven).** The API and `gh` only say "workflow file issue", but the run's web page has the error: "GitHub restricts `pull_request_target` on public repositories by default. To allow the event trigger, configure an Actions policy." It is on the first failed run (47164095474, 2026-12-03) and the latest (50954812979). The last successful run (46778075500, 2026-12-02 00:20Z) carries the advance warning: "On December 2, 2026, GitHub will restrict `pull_request_target` on public repositories by default."
- Announced in [GitHub's changelog of 2026-11-02](https://github.blog/changelog/2026-11-02-pull_request_target-blocked-by-default-december-2); the rule is in [GitHub's docs](https://docs.github.com/en/actions/reference/security/securely-using-pull_request_target).
- The file itself is valid: `actionlint` 1.7.7 reports nothing on the old version. No other workflow here uses `pull_request_target`.
- The specs don't cover this workflow; `.wf.toml` and the `work-issue` skill do.

## Approach

Trigger on `push` to `main`. The alternatives:

- **Allow the event in an Actions policy**: a settings change that gives up GitHub's protection, for a job that doesn't need the event.
- **`pull_request` `closed`**: a fork PR gets a read-only token, so its issues would never be marked done, which the workflow promises today.
- **`push`** (chosen): only a merge or a direct push by someone with write access starts it, and it runs `main`'s own copy of the file. Fork PRs are covered once merged, and no fork code or unmerged PR ever reaches it.

The event no longer carries the PR, so the script asks `commits/<sha>/pulls` and takes only a PR that is merged, into `main`, by this exact commit. It asks up to four times over 30 seconds, because the link can appear after the push. A push without such a PR ends cleanly; a failed lookup fails the run. The permissions are unchanged. It then reads the PR's body and picks the issues by D1 and D2.

## Steps

- [x] Tests that run the workflow's script with a fake `gh`, and a guard against `pull_request_target`; then the new trigger and lookup

## Acceptance criteria

- The cause is found, with evidence.
- The workflow starts on the next merge, closes the linked issues and labels them `status:done`.
- Nothing from a fork runs or is exposed.
- The open issues missed since December 3 are listed in the PR for the owner.

## Decisions

- **D1** [gap] #576 (the specs don't cover this workflow): closing keywords in the PR body decide which issues are closed. Only when there are none is it the issue in the branch name `issue/<n>-...`, and not if the body mentions that issue (`#n` or its URL). Why: a wrongly closed issue is worse than one left open; #570 said "Part of #533" on an `issue/533-` branch. Any mention counts, so there is no list of phrases to keep.
- **D2** [gap] #576: if the PR body was edited after the merge, the run fails and changes no issue. Why: the old event carried the body as merged, while a lookup sees later edits, which the PR's author can still make.

## Verification

- `TestIssue576_*` in `cmd/agent-loop`; `actionlint` on the new file.
- The script run by hand against real merges (#583, #570) with the two write commands replaced by `echo`.
- After the merge: the merge of this PR is itself a push to `main` with the new file, so it must produce a successful "Issue status" run with event `push`, and #576 must carry `status:done`.

## Risks and open questions

- A squash commit message containing `[skip ci]` skips a `push` workflow. `wf.py sync` still catches such a merge.
- `wf.py sync` and the skill's template, outside this repository, still close the branch's issue whatever the body says.

## Outcome

Done as in Approach. The tests failed against the old file and pass with the new one. The `work-issue` skill's template (`templates/issue-status.yml`) has the same fault and lives outside this repository, so it is reported to the owner, not changed here. The missed issues are listed in the PR. No follow-up issues filed.

Review round 1: R1 changed how the issues are picked (D1), R2 made the tests check the job's condition, permissions and environment, and R3 made an edited body stop the run (D2). R4 (the macOS job had not run) needs a green run, not a change. No pushbacks.
