# Work plan: Hook tests fail when agent-loop-claude is installed on PATH

**Issue:** [#470](https://github.com/mayusuk/agent-loop/issues/470) (bug)
**Branch:** `issue/470-hook-tests-fail-when-agent-loop-claude`
**Base:** `origin/main @ 99c0c44` (checked before branching)
**Status:** Done

## Summary

`init`'s tests put their fake `agent-loop-claude` first on the inherited `PATH`. A developer who has installed the real handler (`brew install mayusuk/tap/agent-loop-claude` puts it in `/opt/homebrew/bin`) still has it later on `PATH`. So when a test removes the fake to model a missing program, `init` finds the installed one, and two hook tests fail. The tests now run `init` with a `PATH` that holds only the test's own `bin` and the system directories.

## Context

- Reproduced on macOS with `/opt/homebrew/bin/agent-loop-claude` (0.4.0) installed: `go test -run TestFR1AC5_Hook ./cmd/agent-loop/` fails `TestFR1AC5_HookMissingProgramIsReported` ("code 0") and `TestFR1AC5_HookSetupTimeLimitAndStartFailure` ("can't start: code 1"). With `/opt/homebrew/bin` taken off `PATH`, both pass.
- Root cause: `newInitEnv` (`cmd/agent-loop/init_test.go`) sets `PATH` to `<test dir>/bin:` followed by the inherited `PATH`. Removing `<test dir>/bin/agent-loop-claude` doesn't make the program missing when the inherited `PATH` has one. The hook runner resolves `command[0]` through `PATH` (INTEGRATION-SPEC §3.5).
- The hook scripts the tests write need only `sh`, `env`, `pwd`, `echo`, `rm` and `sleep`. These are in `/bin` and `/usr/bin` on macOS and on the Ubuntu CI runners. Everything else that `init` calls in these tests is stubbed (the git remote, `claude`, the browser, GitHub).
- The other tests that prepend to `PATH` (`local_test.go`, `tools/release-gate`, `handlers/e2e`) don't remove a program they rely on being missing, and they pass with the handler installed, so they stay as they are.

## Approach

In `newInitEnv`, set `PATH` to the test's `bin`, then `/usr/bin`, `/bin`, `/usr/sbin` and `/sbin`, and nothing inherited. A test first proves the bug: it puts a decoy `agent-loop-claude` in a directory on the inherited `PATH`, builds the env, removes the fake, and checks that `exec.LookPath("agent-loop-claude")` fails.

## Steps

- [x] Test that fails because the inherited `PATH` reaches an installed handler
- [x] Give `newInitEnv` a `PATH` of the test's `bin` and the system directories only
- [x] Run the `cmd/agent-loop` suite with the real handler installed on `PATH`, and the repository checks

## Acceptance criteria

- `TestFR1AC5_HookMissingProgramIsReported` and `TestFR1AC5_HookSetupTimeLimitAndStartFailure` pass when `agent-loop-claude` is installed on the developer's `PATH`.
- `init`'s tests run with a `PATH` that holds only the test's own `bin` and the system directories.

## Decisions

None.

## Verification

`go test -count=1 ./cmd/agent-loop/` with `/opt/homebrew/bin/agent-loop-claude` installed and on `PATH`, then `wf.py verify --plan`.

## Risks and open questions

On a system where `sh` or `sleep` is only outside `/bin` and `/usr/bin` (for example NixOS), the hook tests would fail. That isn't a CI or supported development platform today (NFR-3: macOS and Ubuntu).

## Outcome

Done as planned. `newInitEnv` sets `PATH` to the test's `bin` and `/usr/bin:/bin:/usr/sbin:/sbin`. `TestFR1AC5_HookMissingProgramIgnoresInstalledHandler` failed before the fix and passes after it. With `/opt/homebrew/bin/agent-loop-claude` 0.4.0 installed and on `PATH`, the whole `cmd/agent-loop` suite and `wf.py verify` pass, so the local baseline no longer needs that directory taken off `PATH`. No follow-ups.
