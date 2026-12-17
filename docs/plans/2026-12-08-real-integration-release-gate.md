# Plan: Real-integration release gate

**Status:** Issues created
**Base:** `origin/main @ df776a7`
**Tracking issue:** #269

## Goal

Before a release is published, agent-loop is proven against the real services it integrates with: real GitHub (three apps, rulesets, branch protection), a real Temporal server, Docker, and the real starter handler `agent-loop-claude` calling real Claude. One command, `scripts/release-gate.sh`, resets two dummy repositories, runs every live tier in order, writes a report, and posts a `release-gate` commit status on the agent-loop commit it tested. `release.yml` refuses to publish a `v*` tag without that status, unless the owner records a waiver in the version's CHANGELOG section. The same gate runs on the owner's Mac (Keychain secrets) and in GitHub Actions (repository secrets).

Today the fake-adapter suites are thorough, but no live tier has been run end to end and no run has ever merged a pull request written by real Claude. This plan makes that a repeatable, enforced step instead of a manual one nobody runs.

## Context

- PRODUCT-SPEC §11: every scenario step runs on the fakes and "on a real test repository (GitHub first)". §12: a release is done when its §11 sections pass.
- TECHNICAL-SPEC §14: the GitHub conformance run is "nightly and before a release". No tooling enforces either. §15 maps releases to scope but says nothing about a release gate.
- Live tests that exist, all skipped unless `AGENT_LOOP_LIVE=1` and documented in `docs/LIVE-SCENARIO.md`:
  - `TestLiveTemporal_DevServer`, `_ComposeStack` and `_CapableHostWait` (`internal/workflows`);
  - `TestLiveConformance` C1–C23 (`internal/adapters/github/live_test.go`);
  - `TestScenario11_1_Live`, `_Step9` and `TestScenario11_2_Live` (`cmd/agent-loop/scenario_live_test.go`, with scripted handlers via `internal/scripthandler`);
  - the Docker runner live tests (`internal/runners/docker_live_test.go`), `TestT10_LiveBaseImageBuilds` (`images/`) and the handler smoke test `TestPlanT9_LiveSmoke` (`handlers/e2e`, which never calls GitHub).
- Work plan #25 records that the live conformance and live scenario were never run ("for the owner to run"). #206 records that no real Claude call was made.
- Each live scenario test needs a different profile (scripted handlers, step 9's daily limit and timezone, §11.2's capabilities) and a restarted server. All of this is manual today (`docs/LIVE-SCENARIO.md` §3–§4).
- The step-8 credential check is `(*live).noCredentials` and `postedTexts` in `cmd/agent-loop/scenario_live_test.go`.
- Handlers get extra environment, such as an API key, only through a stage's `PassEnv` (`internal/runners/local.go`, `docker.go`). The local runner inherits `HOME`, so a logged-in `claude` works there.
- `release.yml` runs on macOS on a `v*` tag: tests, then `scripts/release-notes.sh`, then GoReleaser.
- Sources read: the specs, `docs/GETTING-STARTED.md`, `docs/LIVE-SCENARIO.md`, `.github/workflows/release.yml`, `cmd/agent-loop/scenario_live_test.go`, `internal/runners`, `internal/secrets`.

## Approach

**A gate program with thin shell wrappers.** The logic lives in Go, in `internal/releasegate`, run by a `release-gate` program under `tools/release-gate/`, so it is unit-tested with fakes like the rest of the repository. `scripts/release-gate.sh` and `scripts/release-gate-setup.sh` only build and call it. Subcommands:
- `setup`: create the sandbox repositories and check them;
- `reset`: put both repositories back to their seed state;
- `run`: run the tiers;
- `status`: post or verify the commit status.

**Two dummy repositories.**
- `agent-loop-sandbox` serves tiers 2–3, where the scripted handlers drive every step.
- `agent-loop-e2e-project` serves tier 4. It is a tiny Go CLI kept in this repository under `testdata/e2e-project/` (its own `go.mod`, so `./...` skips it), with its own `ci` workflow, a seed tag, and an `issues.yaml` of three issues of rising difficulty. `reset` puts `main` back to the seed tag, closes leftover issues and pull requests, and deletes `agent/*` branches.

**Tiers, in order.** Each later tier needs what the earlier one proved:

| Tier | What runs |
|---|---|
| 0. Preflight | Credentials present, apps installed, `agent-loop init --check` and `project validate` on both repositories, Docker and Temporal answer |
| 1. Temporal | `TestLiveTemporal_*` |
| 2. GitHub adapter | `TestLiveConformance` |
| 3. Scenario | `TestScenario11_1_Live`, `_Step9` and `TestScenario11_2_Live`, with scripted handlers |
| 4. Real delivery | The new `TestRealDelivery_Live` |

For each tier the gate writes that tier's profile and deployment config, starts the server, runs the tests with `go test -json` and stops the server. A skipped or failed test fails the tier. The run stops at the first failed tier.

**Tier 4.** `TestRealDelivery_Live` (`cmd/agent-loop`) files the seed issues as ready and runs the real loop with `agent-loop-claude` on every stage. It runs once with the local runner and once with the Docker runner and the base image. It checks outcomes, not text:
- every issue merges within a deadline, with the e2e project's `ci` green on the merged head;
- each was reviewed at least once, and every review finding at or above the blocking threshold was answered;
- the board showed a state and a next action or wait throughout;
- the step-8 credential check passes.

An issue that fails is reset and retried once before the tier fails. `limits.daily_agent_runs` caps the Claude spend.

**Report and status.**
- `run` writes `release-gate-report.md`: each tier's tests, durations and the first failure.
- With `--post`, it posts the `release-gate` commit status on the tested agent-loop commit, as the owner.
- `release.yml` gets a step before GoReleaser that needs `release-gate` = success on the tag's commit, created by the owner account, or a `release-gate-waived: <reason>` line in the version's CHANGELOG section. The waiver is printed in the release notes.

**Two places to run.**
- Locally: secrets from the Keychain and the owner's logged-in `claude`.
- In Actions: `.github/workflows/release-gate.yml` (`workflow_dispatch`, input: the commit) runs the same program with the env-file backend filled from repository secrets and `ANTHROPIC_API_KEY` passed to the handler by `PassEnv`. A job runs for at most 6 hours, so each tier is its own job and a final job posts the status.

## Decisions

- **D1** [open] TECHNICAL-SPEC §14/§15: Owner decision (2026-12-08): the gate runs both on the owner's Mac (Keychain) and in GitHub Actions (repository secrets), as one program with two secret sources. Why: running it locally proves the macOS Keychain path, and Actions makes it hands-off.
- **D2** [open] TECHNICAL-SPEC §15: Owner decision (2026-12-08): hard block. `release.yml` refuses a release tag whose commit lacks a successful `release-gate` status, unless the version's CHANGELOG section has a `release-gate-waived: <reason>` line, which the release notes then show. Why: an enforced gate that can be overridden on purpose and on the record.
- **D3** [open] TECHNICAL-SPEC §14: Owner decision (2026-12-08): every tier 0–4 is required, including real Claude. A skipped test fails its tier. Tier 4 retries a failed issue once. Why: tier 4 is the only proof that real agents work with the loop, and the retry absorbs Claude's variance without hiding a consistent failure.
- **D4** [open] docs/LIVE-SCENARIO.md: Owner decision (2026-12-08): a setup script creates and checks the repositories, and a guide covers what GitHub won't automate (registering the GitHub Apps from manifests, the HUMAN and BOT accounts). Why: apps and user accounts can't be created by API.
- **D5** [ambiguity] TECHNICAL-SPEC §15: "every major release". The gate is required for tags `vX.Y.0`, the minor and major releases while the version is 0.x. Patch tags `vX.Y.Z` with Z > 0 are not checked, but the gate can still run on them. Why: patches are small fixes, and a 1–2 hour paid run for each would discourage them. Change this to "every tag" if the owner prefers.
- **D6** [gap] TECHNICAL-SPEC §14: the conformance run's "nightly" schedule stays unbuilt. The gate covers "before a release". Why: out of the owner's request, and a nightly run would spend Claude and API budget daily.
- **D7** [gap] INTEGRATION-SPEC §12.4: how tier 4's handler gets Claude credentials. Locally, with the local runner, it can use the owner's logged-in `claude` (via `HOME`). For the Docker runner, and always in Actions, it uses `ANTHROPIC_API_KEY` from the secrets backend through the stage's `agent_secrets` (D13). Why: secrets reach a handler only through the worker (NFR-4).
- **D8** [gap] docs/LIVE-SCENARIO.md §3: the gate picks step 9's `timezone` so that 00:00 falls 25–40 minutes after the step starts (an `Etc/GMT±n` zone), instead of the owner choosing one. Why: tier 3 must run unattended. Replaced (#392): step 9 uses `Etc/UTC` and the live test clock `AGENT_LOOP_LIVE_CLOCK_OFFSET`, so the gate no longer waits for 00:00 (TECHNICAL-SPEC §14).
- **D9** [gap] TECHNICAL-SPEC §14: `reset` puts `agent-loop-e2e-project`'s `main` back to its seed's files with no force push: when `main`'s files differ from the `seed` tag's, the owner account commits the seed's files on top of `main`, moves `main` forward to it and moves the `seed` tag to it; when the files already match, only the `seed` tag moves to `main` (#405 D5); rulesets are untouched (owner ruling on #405, 2026-12-16, replacing a force push that GitHub refuses on the protected `main`, #404 D5). Setup configures its base-branch protection so that only admins may bypass, and that one repository is used only by the gate. Why: tier 4's issues change `main`, so later runs must start from the same code.
- **D10** [gap] TECHNICAL-SPEC §14: in Actions each tier is its own job (6-hour job limit; tier 3 alone can take 4+ hours), and a final job reads every tier's result and posts the status. Tier 4 is two jobs, one per runner (`--tiers 4local`, `--tiers 4docker`): its worst case per runner is 3 issues x 2 attempts x (40m + 10m) = 5h (work plan #274 D12). Locally, one process runs them in order. Why: Actions limits.
- **D11** [gap] TECHNICAL-SPEC §15: the `release-gate` status counts only if the owner account created it (`release.yml` checks the creator against `AGENT_LOOP_GATE_OWNER`), and its description gives the tiers passed and the report's SHA-256. Why: a collaborator with `statuses: write` must not be able to fake the gate.
- **D12** [gap] TECHNICAL-SPEC §14: the seed project lives in this repository at `testdata/e2e-project/` with its own `go.mod`, and setup and reset push it. Why: the seed changes with agent-loop's own versions and is reviewed in the same pull requests.
- **D13** [open] TECHNICAL-SPEC (secrets, runners, profile): Owner decision (2026-12-08), from review R2 on #280: an agent's own provider credential (for example `ANTHROPIC_API_KEY` for `agent-loop-claude`) is stored in the deployment's secrets backend (Keychain or env file). A stage names the variables it needs with a new profile key, `agent_secrets = ["ANTHROPIC_API_KEY"]`. The worker reads their values from the backend and hands them to the handler the way it hands over the read token: never in a container's environment, never logged, always redacted. This applies under both the local and the Docker runner. Why: no setting filled the runners' `PassEnv`, so a Docker stage or an Actions run had no way to authenticate Claude. The other options were forwarding the worker's own environment (it keeps the key outside the secrets store) and mounting `~/.claude` (it exposes the OAuth token and can't work in Actions).

## Out of scope

- A nightly scheduled run (D6).
- §11.2 step 10 live (mint and materialise): it stays skipped until the starter handlers have a mint handler. This plan doesn't add one, so tier 3 allows that one named skip, and only that one.
- §11.3 (v0.3) live steps.
- Trackers other than GitHub.
- Signing and notarizing macOS builds (#138).

## Risks and open questions

- Tier 4 is nondeterministic. Seed issues that are too hard make the gate flaky, and ones that are too easy prove little. T2 keeps them small, and T5 records the pass rate over the first runs.
- Costs: about $2–10 of Claude per tier-4 run, and GitHub Actions minutes on macOS. `daily_agent_runs` caps the Claude spend.
- GitHub App manifests still need a few clicks per app per account. That one-time setup can't be removed.
- The live tiers have never run, so the first gate runs will probably find real bugs. Fix them as ordinary `bug` issues, not in this plan's tasks.

## Tasks

### T1: Specify the release gate in TECHNICAL-SPEC (#270)
Docs only. In `specs/TECHNICAL-SPEC.md`:
- §14: add table rows for the live tiers 0–4 and the real-delivery tier, run "before every `vX.Y.0` release (the release gate)", and keep the conformance row's "nightly" wording, marked not yet scheduled.
- §15: add a "Release gate" paragraph covering the gate, the `release-gate` status and its creator rule, the waiver line, and both places it runs.

Cite decisions D1–D12 as "release-gate plan Dn". In `docs/LIVE-SCENARIO.md`, add a pointer to the gate at the top.

**Depends on:** —

**Acceptance criteria:**
- TECHNICAL-SPEC §14 lists tiers 0–4 with what runs and when, and says a skipped test fails its tier, except §11.2 step 10 until a mint handler exists.
- TECHNICAL-SPEC §15 states the hard block, which tags it applies to (D5), the creator check (D11) and the `release-gate-waived: <reason>` waiver shown in the release notes.
- No product behaviour changes, and `$WF verify` passes.

### T2: Add the seed e2e project (#271)
Add `testdata/e2e-project/`: a tiny Go CLI module (`go.mod` named `example.com/e2e-project`, a `wordcount` command with a known off-by-one that no seed test covers, so the seed's own CI passes; #404 D6), a `.github/workflows/ci.yml` that reports a status named `ci`, an `.agent-loop.toml` profile template, and an `issues.yaml` with three issues of rising difficulty:
1. add a `--version` flag;
2. fix the `wordcount` off-by-one and add its regression test `TestWordCount`;
3. add a `stats` subcommand with tests.

Each issue has a title, a body with acceptance criteria, and a short `check` describing what the gate verifies on the merged head. Add `internal/releasegate/seed.go` with an embedded loader for `issues.yaml`, and tests.

**Depends on:** —

**Acceptance criteria:**
- `go build ./...` and `go test ./...` at the repository root don't include the seed module. A test checks that the seed builds with `go build` in its own directory.
- A test proves the seeded `wordcount` bug is there (`wordcount` counts one word too few), so issue 2 is a real fix, and another that the seed's own CI (gofmt, vet, tests) passes, so its `main` is green like a real project's (#404 D6).
- `issues.yaml` loads and validates: three issues, each with a title, body and check. A test covers a malformed file.
- The seed's `.agent-loop.toml` passes `agent-loop project validate`'s schema check (`internal/profile`).

### T3: Add setup and reset for the sandbox repositories (#272)
Add `internal/releasegate` setup and reset logic and `tools/release-gate` (`setup`, `reset`), plus `scripts/release-gate-setup.sh`.

`setup`:
- creates `agent-loop-sandbox` and `agent-loop-e2e-project` under the owner's account with `gh` (or uses them if they exist);
- pushes the seed (T2) and tags it `seed`;
- sets branch protection that requires `ci` and lets admins bypass (D9);
- runs `agent-loop init` on both;
- checks the three apps are installed on both and that the HUMAN and BOT accounts have the access `docs/LIVE-SCENARIO.md` §2 needs.

`reset`:
- closes open issues and pull requests;
- deletes `agent/*` branches;
- on the e2e project, restores the seed's files on `main` with a forward commit by the owner and moves the `seed` tag to it (no force push, D9);
- removes loop labels left on closed items.

Extend `docs/LIVE-SCENARIO.md` with the manual parts: GitHub App manifests (with ready-made manifest JSON files under `tools/release-gate/manifests/`), the HUMAN and BOT accounts, and where each secret goes in the Keychain and in Actions repository secrets.

**Depends on:** T2

**Acceptance criteria:**
- Unit tests against the in-memory GitHub stand-in (`githubtest`) cover:
  - setup on empty and existing repositories, which is idempotent;
  - a missing app, which fails naming the app;
  - reset leaving no open items, no `agent/*` branches, and `main` at `seed`;
  - reset refusing any repository not named in the gate config, so it can't wipe a real project.
- No test calls GitHub. The live run is behind `AGENT_LOOP_LIVE=1`.
- The guide lists every secret the gate reads, with its Keychain name and its Actions secret name.

### T4: Run tiers 0–3 and write the report (#273)
Add `release-gate run` and `scripts/release-gate.sh`. For each tier it:
- writes the tier's profile and deployment config (scripted handler paths, step 9's daily limit and the timezone chosen by D8, §11.2's capabilities);
- starts `agent-loop server` and stops it afterwards;
- runs the tier's tests with `AGENT_LOOP_LIVE=1 go test -json -run ...`, with that tier's timeout;
- records each test's result.

Any failure, or any skip other than the allowed §11.2 step 10 skip, fails the tier, and the run stops. `--secrets keychain|env-file` picks the secret source (D1). The run writes `release-gate-report.md` and `release-gate-result.json`, which record the tiers, tests, durations, first failure, agent-loop commit and tool versions. `--tiers 0,1` runs a subset; a subset never counts as a pass for the status (T6).

**Depends on:** T3

**Acceptance criteria:**
- Unit tests use fake `go test -json` output and a fake server command to cover:
  - all passing;
  - a failure, which stops later tiers;
  - an unexpected skip, which fails;
  - the allowed step 10 skip, which passes;
  - a server that won't start, which fails tier 0.
- The step 9 timezone test: for a set of start times, the chosen zone puts 00:00 25–40 minutes after the start.
- The report and result JSON hold no secret values, checked with the same token patterns as `noCredentials`.

### T5: Add the real-delivery tier, `TestRealDelivery_Live` (#274)
Add `cmd/agent-loop/real_delivery_live_test.go` with `TestRealDelivery_Live`. Move the step-8 credential check (`noCredentials`, `postedTexts`) into a helper both live tests share.

The test:
- files `issues.yaml`'s issues on the e2e project as ready;
- runs a worker with `agent-loop-claude` on implement, review and address;
- checks the D3 outcomes for each issue: merged before the deadline, `ci` success on the merged head, at least one review, findings at or above the threshold answered, the board always showing a state and a next action or wait, and no credentials.

Subtests `LocalRunner` and `DockerRunner` run the seeds under each runner (Docker with `ghcr.io/mayusuk/agent-loop-base` or a local `agent-loop-base:dev`). An issue that fails is closed, its branch deleted, and it is filed once more before the test fails (D3). Claude credentials follow D7 and D13, so the T8 issue must be merged first (#283; its `Blocked by` is on #274). Add tier 4 to `release-gate run`, and record each issue's attempts, rounds and duration in the report.

**Depends on:** T4

**Acceptance criteria:**
- Skipped without `AGENT_LOOP_LIVE=1`.
- A harness test with the fake `claude` (`handlers/internal/testing/fakeclaude`) and `githubtest` covers the outcome checks and the one-retry rule: a first failure followed by success passes, and two failures fail.
- The shared credential helper keeps `TestScenario11_1_Live`'s behaviour; its existing harness test still passes.
- Tier 4 in the report lists each issue's attempts, review rounds and duration.

### T6: Post the status and require it in `release.yml` (#275)
Add:
- `release-gate status --post` (only after a full 0–4 run whose result JSON is for the same commit) and `release-gate status --check <tag>`;
- `scripts/check-release-gate.sh`, which `release.yml` calls before GoReleaser.

The check passes if either:
- the tag is a patch tag (D5);
- the tag's commit has a `release-gate` status of `success` created by the owner account named by the repository variable `AGENT_LOOP_GATE_OWNER` (D11);
- the version's CHANGELOG section has a `release-gate-waived: <reason>` line.

`scripts/release-notes.sh` prints the waiver under a "Release gate" heading. Document the release steps in `docs/RELEASING.md`.

**Depends on:** T4

**Acceptance criteria:**
- Tests with a fake `gh` and fake API answers cover:
  - a success by the owner, which passes;
  - a success by another account, which fails;
  - a failure or missing status, which fails with a message naming the gate command;
  - a patch tag, which passes;
  - a waiver, which passes and appears in the release notes;
  - an empty waiver reason, which fails.
- `status --post` refuses a partial run and a result for another commit.
- `release.yml` runs the check before anything is published.

### T7: Run the gate in GitHub Actions (#276)
Add `.github/workflows/release-gate.yml`:
- `workflow_dispatch` with a `ref` input;
- one job per tier on `ubuntu-latest` with Docker, each with a Temporal dev server and the env-file secrets written from repository secrets (`AGENT_LOOP_GATE_*`, and `ANTHROPIC_API_KEY` as the backend secret `anthropic_api_key`, D13);
- each tier job uploads its `release-gate-result.json` as an artifact;
- a final job merges them and runs `release-gate status --post`.

Third-party actions are pinned to commit SHAs, as in `release.yml`. Tiers run in order (`needs:`), and the run stops at the first failed tier.

**Depends on:** T5, T6

**Acceptance criteria:**
- A Go test (as `images/images_test.go` does for the base-image workflow) checks the workflow:
  - each tier is a job in order;
  - every action is pinned to a SHA;
  - secrets reach only the env file, never `run:` command lines;
  - the final job posts only when every tier job succeeded.
- `release-gate` can merge per-tier result files into one result, with a unit test, and a missing tier fails the merge.
- The guide (T3) lists the repository secrets and the one variable the workflow needs.

### T8: Pass an agent's provider credential from the secrets backend (`agent_secrets`) (#283)
Build D13, as #270 (T1) writes it into the specs:
- Add a stage key `agent_secrets` to the profile schema and `internal/profile`: a list of environment variable names matching `^[A-Z][A-Z0-9_]*$`, with no duplicates and none of the names agent-loop already sets for a handler.
- Map each name to a secret in the backend, for example `ANTHROPIC_API_KEY` to `anthropic_api_key`.
- Add `agent-loop secrets set <name>`. It reads the value from stdin, never echoes it, and writes it to the configured backend (`WritableBackend`).
- Have `project validate` and `init --check` report a stage whose secret is missing from the backend, naming the secret but never its value.
- In `internal/runners`, the local and Docker runners fill `PassEnv` from the backend's values the way they pass the read token: never in a container's environment or the worker's own environment, and added to the run's `Redactor`.
- Add the new command and key to the TECHNICAL-SPEC CLI table and profile section if T1 didn't, and to `docs/GETTING-STARTED.md` §7 ("Run stages in a container").

**Depends on:** T1

**Acceptance criteria:**
- Schema tests: a valid list, a bad name, a duplicate, and a reserved name each give the expected result.
- `secrets set` tests against the env-file backend and a fake Keychain: the value is stored, it never appears in stdout, stderr or logs, and an empty value is refused.
- Runner tests (fake `docker`, the local runner's test handler): the handler sees the variable's value, while `docker inspect` (the container's environment) and the worker's own environment don't. The value is redacted from the run log.
- `project validate` fails naming a missing secret, without its value.
- No test calls Claude or GitHub.
