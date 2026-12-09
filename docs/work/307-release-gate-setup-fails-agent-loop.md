# Work plan: Release-gate setup fails: agent-loop-claude isn't on PATH for agent-loop init

**Issue:** [#307](https://github.com/mayusuk/agent-loop/issues/307) (bug)
**Branch:** `issue/307-release-gate-setup-fails-agent-loop`
**Base:** `origin/main @ de81695` (checked before branching)
**Status:** Draft


## Summary

`scripts/release-gate-setup.sh` failed on a machine without `agent-loop-claude` installed, because `agent-loop init` validates a profile that runs it from PATH. The setup script now builds the handler from this checkout and puts it first on PATH.

## Context

- Found by the owner running `scripts/release-gate-bootstrap.sh` (#297): `handler_not_found: stages.implement.command: "agent-loop-claude" isn't on PATH`.
- `release-gate setup` runs `agent-loop init --yes`; init's default profile names `agent-loop-claude` (`internal/releasegate/gate.go`). `run` builds its own handler (`tools/release-gate/runcmd.go`), so the tiers never hit this.

## Approach

`scripts/release-gate-setup.sh` builds `./handlers/cmd/agent-loop-claude` into its temporary directory beside `release-gate` and `agent-loop`, and prepends that directory to PATH. A handler already installed elsewhere no longer decides what setup validates.

## Steps

- [x] Failing test: a fake `go` builds stubs; the `release-gate` stub prints where `agent-loop-claude` resolves.
- [x] The fix.

## Acceptance criteria

- The setup script builds `agent-loop-claude` and puts it first on PATH for `release-gate setup`.
- A test checks it (TestI307_SetupPutsTheHandlerOnPath), and fails without the fix.

## Decisions

None.

## Verification

- TestI307_SetupPutsTheHandlerOnPath failed before the fix and passes after it.

## Risks and open questions

None.

## Outcome

Done as planned.
