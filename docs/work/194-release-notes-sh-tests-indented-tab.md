# Work plan: release-notes.sh tests: indented/tab closers and tab-after-closer cases (follow-up from #63 R1, R2)

**Issue:** [#194](https://github.com/mayusuk/agent-loop/issues/194) (bug)
**Branch:** `issue/194-release-notes-sh-tests-indented-tab`
**Base:** `origin/main @ 066ca9b` (checked before branching)
**Status:** Done

## Summary

Adds the missing fence-closer cases to the release-notes.sh test table (#63 R1, R2). The script already behaves correctly, so only tests change.

## Context

`TestIssue150_ReleaseNotesFencesFollowCommonMark` in `cmd/agent-loop/release_test.go` is a table of fence cases. It already had a four-space-indented closer and a `~~~ a`b` opener. Missing: a tab-indented closer, a closer followed by a tab, and tilde variants. No script bug found.

## Approach

Add table rows only.

## Steps

- [x] Add tab-indented closer, tab-after-closer and tilde indent cases.

## Acceptance criteria

- Tests for indented (four spaces, tab) closers leaving the fence open.
- Tests for a closer followed by a tab, and a `~~~` opener with a backtick in its info string.

## Decisions

None.

## Verification

`wf verify --plan`.

## Risks and open questions

None.

## Outcome

Six rows added; all pass against the unchanged script. The `~~~ a`b` case already existed. No bug found, no follow-ups.