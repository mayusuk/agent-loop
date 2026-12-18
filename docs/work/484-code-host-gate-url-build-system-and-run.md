# Work plan: Code host: gate URL, build system and run reference

**Issue:** [#484](https://github.com/mayusuk/agent-loop/issues/484) (feature)
**Branch:** `issue/484-code-host-gate-url-build-system-and-run`
**Base:** `origin/main @ 684990c` (checked before branching)
**Status:** Done

## Summary

`CodeHost.Gates` now reports, for each required gate, the code host's own conclusion, a link to the result, the build system that ran it and that system's run reference (INTEGRATION-SPEC §8.3, §9.7, I17). A gate fix's input is built from these in T5. The GitHub and fake adapters fill them, and conformance case C25 checks them, including `Gates` on the base tip commit.

## Context

- Plan `docs/plans/2026-12-17-gates-before-review-and-coder-gate-fixes.md` T3, D7; spec #482 (merged): INTEGRATION-SPEC §8.3 (`GateResult` fields; `Gates` with any commit, the base tip included), §9.7 (GitHub mapping), §11 C25.
- `internal/ports/codehost.go` `GateResult{Name, State, Commit}`.
- GitHub: `internal/adapters/github/gates.go` (`Gates`, `checkRun`, `commitStatus`, `commitChecks`); stub `internal/adapters/github/githubtest/git.go` (`AddCheckRun`, `createStatus`, `listCheckRuns`, `combinedStatus`), driver `githubtest/driver.go` (`SetGate` posts a commit status); unit test `host_test.go` `TestGates`.
- Fake: `internal/adapters/fake/codehost.go` (`Gates`, `gateResults`, `mergeable`), `script.go` (`SetGate`), `fake.go` (`gates` map).
- Conformance: `conformance/conformance.go` (`Driver`, `cases`), `conformance/codehost.go` (C9). Run by the fake, the GitHub stub and the live GitHub tier.
- `Gates` already reads any commit (GitHub: `/commits/{sha}/check-runs` and `/status`; fake: the commit's map), so base-tip reads need tests, not code.

## Approach

- `ports.GateResult` gains `Conclusion`, `URL`, `BuildSystem`, `RunRef` (strings, empty when unknown or `Missing`).
- GitHub: decode `details_url`, `html_url` and `app.slug` on check runs and `target_url` on statuses. A check run gives `Conclusion` = its conclusion when completed, else its status (lower case); `URL` = `details_url`, else `html_url`; `BuildSystem` = app slug; `RunRef` = its ID. A status gives `Conclusion` = state, `URL` = `target_url`, `BuildSystem` = `status:<context>`, `RunRef` empty. The stub stores and returns these fields (`AddCheckRunFrom` with app slug and URLs; `createStatus` keeps `target_url`).
- Conformance `Driver` gains `SetGateStatus(c, name, state, targetURL)`: a gate result as a commit status with a link. The GitHub driver posts a status with `target_url`; the fake records a status-shaped result. C25 sets a failing gate that way and checks the four fields, then checks `Gates` with the base tip commit reports the base tip's own results.
- Fake: the gate map holds `ports.GateResult`; `SetGate` keeps its meaning (state only, no details); new `SetGateResult(cm, r)` sets a full result for workflow tests (for example a `github-actions` gate in T5).

## Steps

- [x] Port fields and the GitHub mapping, with stub support and unit tests.
- [x] Fake: store full results, `SetGateResult`, `SetGateStatus`.
- [x] Conformance: `Driver.SetGateStatus` and case C25, run by fake and GitHub stub.

## Acceptance criteria

- A failing check run maps to `BuildSystem = "github-actions"` (its app slug), its `details_url` and its ID, in a recorded-response test of `gates.go`.
- A failing commit status maps to `status:<context>` and its `target_url`, with an empty `RunRef`.
- The new conformance case passes on the fake adapter.
- `Gates` called with the base tip commit returns that commit's results (fake and recorded GitHub tests).

## Decisions

- **D1** [gap] INTEGRATION-SPEC §8.3: for a check run that isn't completed, `Conclusion` is its status (`queued`, `in_progress`), lower-cased; for `Missing`, every detail field is empty. Why: the spec defines `Conclusion` for results; a pending gate has none, and the status is the useful word.
- **D2** [gap] INTEGRATION-SPEC §11: the conformance driver gets a new method, `SetGateStatus(c, name, state, targetURL)`, rather than changing `SetGate`. C25 checks status-shaped results (`status:<context>`, `target_url`, no run ref), because a test driver can create commit statuses on GitHub but not check runs (that needs a GitHub App with `checks: write`). The check-run mapping is covered by the stub's unit test.
- **D3** [gap] Fake adapter: `SetGate` keeps reporting no details; `SetGateResult` sets a full result for workflow tests. Why: 18 files use `SetGate`, and most tests don't care about details.

## Verification

- `go test ./internal/adapters/... ./conformance/...`, then the full `wf verify`.

## Risks and open questions

- The live tier (`AGENT_LOOP_LIVE=1`) runs C25 against real GitHub; not run here (no live run without the owner's go-ahead). Real GitHub returns `target_url` on statuses, so the case should hold.

## Outcome

Done as planned. `ports.GateResult` carries `Conclusion`, `URL`, `BuildSystem` and `RunRef`; the GitHub adapter fills them from check runs and statuses, the stub serves them, the fake stores full results (`SetGateResult`, `SetGateStatus`), and conformance C25 passes on the fake and the GitHub stub. Also updated the case range (C1–C25) in `CLAUDE.md` and `docs/LIVE-SCENARIO.md`. The live tier wasn't run. The CHANGELOG entry is left for T8 (#489).
