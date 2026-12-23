# Work plan: Docs and changelog for project environments

**Issue:** [#520](https://github.com/mayusuk/agent-loop/issues/520) (feature)
**Branch:** `issue/520-environment-docs`
**Base:** `origin/main @ 8c4adb3`
**Status:** Ready for review: #518 (PR #634) and #519 (PR #631) are merged

## Summary

The guide's "Run stages in a container" starts with a path that works from start to finish for `[environment]`, then gives the details. Owners with docker stages get upgrade steps.

## Context

- Spec: PRODUCT-SPEC FR-3 AC4 to AC7, FR-5 AC9, D53; TECHNICAL-SPEC §7.2 "Project environments", §8.5, §11, §13; INTEGRATION-SPEC §3.6. Plan: `docs/plans/2026-12-20-per-project-container-environments.md`, T8.
- The first draft was written while #518 and #519 were in review. It was then checked against their merged code.
- The issue's comment lists two leftovers: examples on contract 1.1, and the characters allowed beside a here-document.

## Steps

- [x] `docs/GETTING-STARTED.md`: §1 Docker version, §7 container section, contract versions in the examples, §8 upgrade and downgrade, §9
- [x] `README.md`: the environment and `environment.max_fixes`
- [x] A test that runs the guide's Dockerfile and profile through `project check-environment` and `project validate`
- [x] Merge `origin/main` with #518 and #519, and check the text and both changelogs again
- [x] The here-document rule in its own section, with the characters and forms that are refused

## Acceptance criteria

- The guide's example profile and Dockerfile pass `project validate` and `project check-environment` (`TestD53_GuideEnvironmentExample`).
- The guide says plainly that build steps are not limited by the egress allowlist.
- Both changelogs list the feature and contract 1.2.

## Decisions

- **D1** [gap] TECHNICAL-SPEC T10: the example's `FROM` names 0.5.0, whose image has no label and is refused in a run, with a comment that says to use the installed version, later than 0.5.0. Why: `TestIssue451_GuideNamesTheCurrentReleaseBaseImage` ties the guide to the current release, a release changes it (`docs/RELEASING.md`), and the next number isn't decided.
- **D2** [gap] TECHNICAL-SPEC §6.4, §13 "Takes effect": the guide says to move stages to Docker while no item is in progress. Why: a running item keeps sending its runs to the queue of its old capabilities (`cap:agent`), and a restarted worker polls only the queues of the new profile, so when no stage needs just `agent` any more, nothing takes them. Found by reading `WorkerQueues` and `item.go`, not by a run. Filed as #639, which is being fixed separately. The workaround is only in the note at the start of "Set up an environment", so that fix can remove it alone.
- **D3** [gap] Issue #520, changelogs: the entries for the feature and contract 1.2 come with #516 to #519. This change adds only the pointer to the upgrade steps, so nothing is listed twice. Checked after the merge: `CHANGELOG.md` and `handlers/CHANGELOG.md` both list the feature and contract 1.2.
- **D4** [ambiguity] TECHNICAL-SPEC §7.2 "The base rule": `project check-environment` and, for `[environment]`, `project validate` accept a base image of 0.5.0 or older, because they read only the Dockerfile and the label is checked at the run. The guide says so beside the example and in the upgrade steps, and gives a `docker image inspect` command that shows the label.
- **D5** [conflict] TECHNICAL-SPEC §7.2 "When it is built": it said that removing an image forces what its steps download to be fetched again. That is wrong: the build uses Docker's layer cache, so an unchanged step isn't run again. Owner: 2026-12-23, correct the statement in §7.2 and tell owners to change a date line in the Dockerfile instead; the product doesn't change. The guide tells the owner to change the value of an `ARG` above the install step. Tried on Docker 29.5.2 with a throwaway image: after `docker image rm`, and after a changed comment, the step was `CACHED` with the old content; a new `ARG` value ran it again.

## Verification

The standard checks. The example Dockerfile was built on a base image built from `images/base` with a label, and each row of the rules table was tried with `project check-environment`.

## Outcome

Every statement in the guide's container and upgrade sections was checked against the code and specs with #518 and #519 in. Changed from the draft:

- What happens when a check gives no answer (`worker_lost`) or reaches the time limit, neither of which starts a fix.
- What the comments say for a failed build and a failed check command.
- A fix of a failed build runs in the default branch's environment, and the check never falls back to it.
- `init` writes contract 1.2, and an existing profile keeps its version.
- An item that was already running finishes without the check, and its next docker stages use the container.
- The Dockerfile rules: which characters are refused beside `<<`, `# escape=`, and non-ASCII text in a `FROM`. The guide's here-document examples and each kind of refused character were tried with the built `agent-loop project check-environment`.

Review round 1 (PR #649): R2 led to D5, R4 extended D4, and R3, R5 and R6 were fixed as proposed. R1 was only CI that had not finished. None was pushed back on.
