# Work plan: Document project validate's Docker checks; check the daemon once (follow-up from #240 R7, R8)

**Issue:** [#241](https://github.com/mayusuk/agent-loop/issues/241) (bug)
**Branch:** `issue/241-document-project-validate-s-docker`
**Base:** `origin/main @ 79a7bb6` (checked before branching)
**Status:** Done

## Summary

Document the Docker checks of `project validate` in GETTING-STARTED (R7), and probe the daemon once per run (R8).

## Context

`checkStages` in `cmd/agent-loop/validate.go` called `DockerReachable` per docker stage.

## Approach

Memoise the probe lazily inside `checkStages`; add a docs paragraph; test counts `docker version` calls with a logging fake.

## Steps

- [x] Memoise the daemon probe and test it.
- [x] Document both codes in GETTING-STARTED.

## Acceptance criteria

- GETTING-STARTED describes `docker_unreachable` and `image_not_local`.
- One daemon probe per validate run.

## Decisions

None.

## Verification

`wf.py verify`, plus linux and darwin no-cgo builds.

## Risks and open questions

None.

## Outcome

Done as planned; no follow-ups.
Review round 1: R1 fixed (probe-once test now asserts exit code and both stages' docker_unreachable); R2 fixed (trailing newline). No pushbacks.
