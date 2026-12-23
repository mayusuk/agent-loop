# Work plan: Issue status workflow: a failed gh call still ends green, and the tests don't check the GraphQL query

**Issue:** [#594](https://github.com/mayusuk/agent-loop/issues/594) (bug)
**Branch:** `pr-#594`
**Base:** `origin/main @ 7398624`
**Status:** Done

## Summary

A merge whose issue could not be read, labelled or closed now fails the "Issue status" run and names the issue, after the other issues are handled. The tests fail when the workflow's GraphQL query loses a field the script reads.

## Context

- R8 and R9 of the third review of #584. Both faults were reproduced: the new tests for R8 fail on the old workflow.
- `gh issue view` hid every error as "is not an issue", and `|| true` hid a failed label edit. A failed `gh issue close` did fail the run, but skipped the remaining issues.
- For a number that doesn't exist, gh prints `GraphQL: Could not resolve to an issue or pull request with the number of <n>. (repository.issue)` and exits 1 (checked against the live API).
- The fake `gh` in the tests gave the prepared answer whatever the query asked for.

## Approach

- The script remembers each issue whose view, edit or close failed, goes on, and exits 1 at the end with the list. Only gh's message for a number that doesn't exist is still skipped quietly, as is a pull request. If that message ever changes, the run fails rather than hiding the issue.
- The fake `gh` refuses a query that lacks any field the script reads, `first: 100`, or the PR's id. A null list of closing issues must fail the run too.

## Steps

- [x] Failure handling in the workflow, with a test for each failing call
- [x] The query check in the fake `gh`, and the null-list test

## Acceptance criteria

- A failed view, edit or close fails the run and names the issue; the remaining issues are still tried.
- An unknown number or a pull request is still skipped without failing.
- Removing any field the script relies on fails a test.

## Decisions

- **D1** [gap] #594 (R8), `wf-issue-status.yml`: a failed `gh issue view` fails the run, except when the number doesn't exist: that one is skipped with a message. It is recognised by gh's text "Could not resolve to an issue or pull request with the number of N". Why: an unknown number in a branch name is not a missed issue, and if gh changes the text the run fails instead of hiding an error.

## Verification

- `TestIssue576_*` and `TestIssue594_*` in `cmd/agent-loop`.
- Mutations of a copy of the workflow, each of which must fail a test: `body`, `lastEditedAt`, `mergedAt`, `number`, `repository { nameWithOwner }` and `closingIssuesReferences` removed, `first: 1`, `.nodes[]?`, a failed edit ignored, and the final exit removed.

## Outcome

Done as in Approach. All ten mutations fail a test. The `work-issue` skill's own template lives outside this repository and is not changed here.
