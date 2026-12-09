# Work plan: Release-gate setup fails: agent-loop-claude isn't on PATH for agent-loop init

**Issue:** [#307](https://github.com/mayusuk/agent-loop/issues/307) (bug)
**Branch:** `issue/307-release-gate-setup-fails-agent-loop`
**Base:** `origin/main @ de81695` (checked before branching)
**Status:** Draft


## Summary

`scripts/release-gate-setup.sh` failed on a machine without `agent-loop-claude` installed, because `agent-loop init` validates a profile that runs it from PATH. The setup script now builds the handler from this checkout and puts it first on PATH, and so does `release-gate run` for its preflight. A failed preflight command now carries the end of its output into the report, which showed only `exit status 1` before.

## Context

- Found by the owner running `scripts/release-gate-bootstrap.sh` (#297): `handler_not_found: stages.implement.command: "agent-loop-claude" isn't on PATH`.
- `release-gate setup` runs `agent-loop init --yes`; init's default profile names `agent-loop-claude` (`internal/releasegate/gate.go`). `run` builds its own handler (`tools/release-gate/runcmd.go`), so the tiers never hit this.

## Approach

`scripts/release-gate-setup.sh` builds `./handlers/cmd/agent-loop-claude` into its temporary directory beside `release-gate` and `agent-loop`, and prepends that directory to PATH. A handler already installed elsewhere no longer decides what setup validates.
- `release-gate run` puts the directory of the `agent-loop-claude` it builds first on PATH, so tier 0's `init --check` and `project validate` see this commit's handler.
- Tier 0's `init --check` and `project validate` run through `checkCmd`, which keeps the last 40 lines of a failing command's output in its error, so the report shows why.

## Steps

- [x] Failing test: a fake `go` builds stubs; the `release-gate` stub prints where `agent-loop-claude` resolves.
- [x] The fix.
- [x] `run` puts its handler on PATH; preflight keeps failing commands' output (TestI307_CheckCmdKeepsTheOutputTail).

## Acceptance criteria

- The setup script builds `agent-loop-claude` and puts it first on PATH for `release-gate setup`.
- A test checks it (TestI307_SetupPutsTheHandlerOnPath), and fails without the fix.
- `release-gate run` uses its own build of the handler for tier 0, and the report shows a failed check command's output.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §14 (release gate, tier 0): `release-gate run` puts the directory of the `agent-loop-claude` it builds first on the process's PATH, for the whole run, not only tier 0. Why: the profiles name the handler by name, tier 0's `init --check` and `project validate` look it up on PATH, and the run must test this commit's handler, never an installed one. The local runner already gets the binary's path, and the docker runner uses the image's copy, so neither changes.
- **D2** [gap] TECHNICAL-SPEC §14 (release gate report): a failed tier 0 check's detail is the command's exit status followed by the last 40 lines of its output, scrubbed of every secret value like all other details. Why: the report showed only `exit status 1`, which hid every cause (found on the owner's first live run); 40 lines holds init's and validate's full error lists.

## Verification

- TestI307_SetupPutsTheHandlerOnPath failed before the fix and passes after it.
- Ran tier 0 against the owner's real setup from this branch: the report now shows each check's output, which exposed two more bugs (filed separately).

## Risks and open questions

None.

## Outcome

Done as planned.
