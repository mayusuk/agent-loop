# Work plan: tart-runner.sh can report its template VM missing when it exists

**Issue:** [#585](https://github.com/mayusuk/agent-loop/issues/585) (bug)
**Branch:** `issue/585-tart-runner-sh-can-report-its-template`
**Base:** `origin/main @ ad4cbbf` (its baseline run failed only on this bug)
**Status:** Done

## Summary

`tart-runner.sh run` no longer says its template VM is missing when it exists.

## Context

- Root cause: `tart list | grep -qx "$TEMPLATE"` under `set -o pipefail`. `grep -q` exits at the first match; if `tart` then writes again, it dies of SIGPIPE (status 141), the pipeline fails and the script calls `die`.
- Proof: the test stub's `printf` of three lines, piped into the same `grep -qx` 1,500 times on an idle Mac, gave `PIPESTATUS` `141 0` 6 times: grep matched and the writer was killed. With a grep that reads the whole list it never failed.
- CI run 50963455558 (macOS) failed with exactly this message on this line, with the same stub. Its log doesn't hold the pipe's statuses, so for that run the cause is inferred.
- The same pattern, in every tracked shell script and workflow:
  - `release-gate-bootstrap.sh`, `step_actions`: `gh api ... | grep -qx main ||` create the `main` policy. If the environment has another policy after `main`, the check can fail and the step tries to create `main` again. Fixed too.
  - `release-gate-bootstrap.sh`, `register_app`: `printf '%s' "$url" | grep -q`: one short write, finished before grep can read it. Safe.
  - `release-gate-bootstrap.sh`, `manual_app`: `ls | head -n 1 || true` ignores the status. Safe.
  - `tart-runner.sh`, `cmd_install`: `plist_for | cmp -s`: cmp stops early only when the files differ, and then the pipeline fails anyway. Safe.
  - The other scripts and the workflows have no early reader in a pipeline under pipefail.

## Approach

Read the whole list into a variable, then grep the variable. `grep -x ... >/dev/null` isn't enough: GNU grep also stops at the first match when its output is `/dev/null`.

## Steps

- [x] Tests that fail on the current scripts: the list's writer has more to write than a pipe holds, so it always outlives `grep -q`
- [x] Fix both checks

## Acceptance criteria

- The template check reads the whole list; a test fails on the old code every time.
- A missing template still stops `run`. A `tart list` that fails stops it too, but says so and shows tart's error; launchd starts the loop again after 30 seconds.

## Decisions

None.

## Verification

`TestI585_*` in `tools/release-gate`, then the full check suite. The script runs only through its tests, with stubs.

## Risks and open questions

None.

## Outcome

Done as in Approach. Before the fix the two long-list tests failed 5 out of 5 times; the installed copy on the owner's Mac still has the old line until `install` is run again. No follow-up issues.

Review round 1: R1 made a failed `tart list` say so, with tart's error in the log, instead of "no template VM". R2 made a failed read of the branch policies stop the bootstrap step instead of counting as "no main policy". R3 matches the template name literally. R4 (CI still running) needs no change. No pushbacks.
