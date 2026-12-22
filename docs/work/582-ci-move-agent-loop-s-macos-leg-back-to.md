# Work plan: CI: move agent-loop's macOS leg back to GitHub-hosted runners; the owner's Mac serves only Focus

**Issue:** [#582](https://github.com/mayusuk/agent-loop/issues/582) (feature)
**Branch:** `issue/582-ci-move-agent-loop-s-macos-leg-back-to`
**Base:** `origin/main @ 96d98a2` (checked before branching)
**Status:** Done

## Summary

agent-loop's macOS CI leg runs on GitHub's hosted `macos-latest` again, and the owner's Mac serves only `mayusuk/Focus`, with two runner loops so that Focus runs two macOS jobs at once. `scripts/tart-runner.sh` learns to run two loops for one repo, to add a loop without stopping the others, and to remove a single loop.

## Context

- The specs don't cover this repository's CI machines; the script's interface is described in `docs/SELF-HOSTED-RUNNER.md`.
- `ci.yml` reads the repo variable `MACOS_RUNS_ON` and falls back to `macos-latest`. The variable is already deleted on agent-loop and stays set on Focus, so `ci.yml` doesn't change.
- `scripts/tart-runner.sh` and `docs/SELF-HOSTED-RUNNER.md` came with #580. The VM, LaunchAgent and log are named by repo, `remove_stale_runners` matches runners by the prefix `<vm>-`, and `install` boots out every loop it is given.
- Second scope: the owner's comment on #582 of 2026-12-21.
- macOS runs at most two macOS VMs at once. Tart accepts any non-empty VM name without a `/` (`validateLocalName` in its source).

## Approach

- A loop is named `owner/repo`, or `owner/repo:2` for the second one. Slot 1 keeps its names, and its plist stays byte-identical, so the live Focus loop needs no restart. Slot 2's names start with `slot2-`, so neither loop's prefix matches the other's runners.
- `install` never stops a loop: it leaves loaded ones alone, refuses if a loaded one has other settings, counts installed and requested loops against the limit of 2, and renames the new script into place.
- `remove <loop>` stops one loop, waits until its agent is gone, and deletes its VM.
- Tests in `tools/release-gate`, beside the other script tests, run the script with stub `tart`, `launchctl` and `gh` and a temporary `HOME`. For that, `TART_RUNNER_PATH` replaces the script's whole `PATH`, so a missing stub fails instead of reaching the real program.
- The doc describes Focus's two loops, the memory cost, removing a loop, and opting agent-loop back in.

## Steps

- [x] Script: two loops per repo, safe `install`, `remove`, Focus-only default, with tests
- [x] Doc: Focus only, two loops, `remove`, opting agent-loop back in

## Acceptance criteria

- `test (macos-latest)` passes on a GitHub-hosted runner in the PR's own CI run.
- `install` with no arguments covers only Focus, with two loops.
- Neither loop touches the other's VM or runner.
- `install` doesn't interrupt a running loop, and one loop can be removed alone.
- `ci.yml` keeps the `MACOS_RUNS_ON` switch.

## Decisions

None.

## Verification

`TestI582_*` cover the script with stubs. Nothing was installed, removed or started on the owner's Mac.

## Risks and open questions

- GitHub's macOS arm64 pool is sometimes out of machines; the job then fails after 15 minutes and must be re-run (accepted in the issue).
- Two 6 GB VMs on an 18 GB Mac leave 6 GB for everything else.
- The live switch (remove agent-loop's loop, add Focus's second) happens after the merge.

## Outcome

Done as in Approach. `ci.yml` is unchanged. The doc also says that `setup` needs a free VM slot, since it starts a VM of its own: with two loops running, remove one first. No follow-up issues.

Review round 1: R2 changed `setup` to build the template under another name and swap it in when finished. R3 and R4 added tests for the wait in `unload` and for a full pass of the run loop, and made the test `PATH` hold only stubs and named tools. R5 made `status` cover the repos of installed loops. R1 (the macOS job had not run) needs a green run, not a change. No pushbacks.
