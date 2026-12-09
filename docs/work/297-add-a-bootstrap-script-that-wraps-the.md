# Work plan: Add a bootstrap script that wraps the release gate's one-time setup and run

**Issue:** [#297](https://github.com/mayusuk/agent-loop/issues/297) (feature)
**Branch:** `issue/297-add-a-bootstrap-script-that-wraps-the`
**Base:** `origin/main @ 9b75021` (checked before branching)
**Status:** Draft


## Summary

Adds `scripts/release-gate-bootstrap.sh`, one resumable script that takes the owner through the release gate's one-time setup (apps, HUMAN and BOT accounts, the two dummy repositories, the Anthropic key, optionally the Actions environment) and then runs the gate. It replaces five pages of manual steps in docs/LIVE-SCENARIO.md §0 with one command.

## Context

- Plan #269 (docs/plans/2026-12-08-real-integration-release-gate.md) built the gate; docs/LIVE-SCENARIO.md §0 and docs/RELEASING.md describe the manual setup.
- `release-gate setup` checks the apps before it runs `agent-loop init`, so `init`'s own manifest flow can't create the gate's apps; the script drives GitHub's manifest flow itself.
- The env-file backend (internal/secrets/envfile.go) reads `AGENT_LOOP_SECRET_<NAME>` from the environment first, then the file; `releasegate.SecretNames` lists what the gate reads.

## Approach

- A bash 3.2-compatible script (macOS's bash) with one function per step and a `main` that only runs when executed, so a Go test can source it.
- Secrets go to `~/.config/agent-loop/release-gate.secrets.env` (mode 600) in the env-file backend's format; the owner token comes from `gh auth token` at run time.
- Apps: an auto-submitting local HTML form posts the manifest to `https://github.com/settings/apps/new`; the owner pastes the redirect address; `POST /app-manifests/{code}/conversions` returns the ID, slug and key in one call.
- HUMAN and BOT: invited with the owner's `gh`, invitations accepted with their own tokens.
- `run` builds `agent-loop-base:dev` from the commit under test, runs `scripts/release-gate.sh` with the env-file secrets under `caffeinate -i`, and on a full pass offers `release-gate status --post`.
- Test: tools/release-gate/bootstrap_script_test.go.

## Steps

- [x] The script, sourceable, with every step.
- [x] Tests: parse, help, secret coverage, env-key mapping and a round trip through the env-file backend.
- [x] Docs: LIVE-SCENARIO §0 and RELEASING point to the script.

## Acceptance criteria

- Each step is idempotent and runs alone; `all` skips what is done.
- Secrets are never on a command line or printed; the owner token is never stored.
- A Go test checks the script parses, `help` lists the steps, and every name in `releasegate.SecretNames` is covered.
- docs/LIVE-SCENARIO.md and docs/RELEASING.md point to the script.

## Decisions

- **D1** [gap] docs/LIVE-SCENARIO.md §0: the bootstrap script keeps the gate's secrets in the env-file backend (`~/.config/agent-loop/release-gate.secrets.env`, mode 600) rather than the Keychain. Why: the gate's readers include `go test` binaries rebuilt on every run, which a Keychain item trusting one binary would prompt for each time; the env file is also what the Actions gate uses, and it holds only sandbox-scoped app keys, throwaway-account tokens and the Anthropic key.
- **D2** [gap] docs/LIVE-SCENARIO.md §0: the owner token is never written to disk by the script; it is read from `gh auth token` and exported as `AGENT_LOOP_SECRET_GATE_OWNER_TOKEN` and `AGENT_LOOP_GITHUB_OWNER_TOKEN` for the run. The `actions` step uploads that same token as the environment secret and says a dedicated token is safer. Why: the owner token reaches beyond the two dummy repositories.
- **D3** [gap] docs/LIVE-SCENARIO.md "The apps": app names are `agent-loop-gate-<role>-<owner>`, cut to GitHub's 34 characters, so they don't collide across owners; the script also stores each app's slug as `github-app/<role>/slug` to open its install page later. Why: app names are global on GitHub.
- **D4** [gap] docs/RELEASING.md: `run` builds `agent-loop-base:dev` from the commit under test and passes it as `--docker-image`. Why: the default `ghcr.io/mayusuk/agent-loop-base:latest` is never published (TECHNICAL-SPEC T10 tags images by version only), and tier 4 must test this commit's `agent-loop-claude`.
- **D5** [gap] docs/LIVE-SCENARIO.md §0: the three logins are kept in `~/.config/agent-loop/release-gate.conf` (not secret, sourced by every step), and `AGENT_LOOP_GATE_CONF_DIR` moves the whole `~/.config/agent-loop` directory the script uses; the tests set it to a temporary directory. Why: each step runs on its own, so the logins must outlive one run, and the tests must never touch the owner's real files.
- **D6** [gap] docs/RELEASING.md: `run` writes each run's report and result to `~/.config/agent-loop/runs/<time>-<commit>/`, outside the work tree. Why: a report inside the tree made the next run's work tree dirty, which never passes (review R2 of #299).
- **D7** [gap] docs/LIVE-SCENARIO.md "The apps": the script can't check an app's installations with the owner's token, so `apps` records each install the owner confirms in `~/.config/agent-loop/release-gate.state` and skips it later (`apps --reinstall` opens the pages again); `verify` (setup's own check) is what proves the installs. A code GitHub won't convert, or an app registered by hand, is entered by its App ID, slug and a downloaded private key file. Why: review R3 and R5 of #299.

## Verification

- `bash scripts/release-gate-bootstrap.sh prereqs` run on the owner's Mac: it found the `temporal` CLI missing and offered `brew install temporal`, as intended.
- The other steps touch real GitHub accounts and need the owner's browser and tokens, so they weren't run here; the tests cover the storage format against the real env-file reader.

## Risks and open questions

- GitHub's manifest form or conversion API could change; the script fails with a message naming the step to run again.

## Outcome

Done as planned.
