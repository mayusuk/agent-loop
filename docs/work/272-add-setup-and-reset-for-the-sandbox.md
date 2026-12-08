# Work plan: Add setup and reset for the sandbox repositories

**Issue:** [#272](https://github.com/mayusuk/agent-loop/issues/272) (feature)
**Branch:** `issue/272-add-setup-and-reset-for-the-sandbox`
**Base:** `origin/main @ 091e6df` (checked before branching)
**Status:** Done

## Summary

Adds `internal/releasegate` setup and reset, the `tools/release-gate` program (`setup`, `reset`, `manifests`), `scripts/release-gate-setup.sh`, the three GitHub App manifest files and the manual-setup guide in `docs/LIVE-SCENARIO.md`. Setup creates and checks the two sandbox repositories; reset puts them back to their starting state and refuses any repository the gate config doesn't name.

## Context

Release-gate plan T3, D4, D9, D12, D13; `docs/LIVE-SCENARIO.md` §2; INTEGRATION-SPEC §9.1 (app permissions). Builds on T2 (`testdata/e2e-project/`, `internal/releasegate/seed.go`). Reuses `github.WantPermissions`/`AppManifest`, `secrets.GitHubApps.InstalledPermissions`, and `agent-loop init` (run as a subprocess).

## Approach

- `internal/releasegate/repo.go`: a small REST client (`Repo`) for the owner's calls: files, refs, protection, issues and pulls, collaborators.
- `gate.go`: `Gate{Setup, Reset}` with every dependency injected (repo opener, app checker, `gh` create, `agent-loop init`, seed `fs.FS`). Setup checks apps and accounts for both repositories before it changes anything.
- `tools/release-gate/main.go` wires the real dependencies (`gh`, secrets backend, `agent-loop init`).
- `githubtest` gains the routes setup and reset use: list, read, move and delete refs, and PUT branch protection.
- Manifests are generated from `github.AppManifest`; a test keeps the committed files in sync.

## Steps

- [x] Stub routes for refs and protection.
- [x] `Repo` client and `Gate` setup/reset with tests against `githubtest`.
- [x] `tools/release-gate`, the wrapper script, the manifests and a test that they match §9.1.
- [x] Guide in `docs/LIVE-SCENARIO.md`.

## Acceptance criteria

- Setup on empty and existing repositories, idempotent: `TestT3_SetupEmptyThenIdempotent`, `TestT3_SetupExistingRepositoryRepairsDriftAndMovesTag`.
- A missing app fails naming the app: `TestT3_SetupMissingAppNamesTheAppAndChangesNothing`.
- Reset leaves no open items, no `agent/*` branches, `main` at `seed`: `TestT3_ResetLeavesNoOpenItemsNoLoopBranchesAndMainAtSeed`.
- Reset refuses repositories not in the config: `TestT3_ResetRefusesARepositoryNotInTheConfig`, `TestT3_CLIResetRefusesARepositoryNotInTheConfig`.
- No test calls GitHub; `TestLiveSetup` needs `AGENT_LOOP_LIVE=1`.
- The guide lists every secret with Keychain and Actions names.

## Decisions

- **D1** [gap] release-gate plan T3: setup pushes the seed through the contents API, one commit per changed file, and re-pushes files that differ from the seed, then moves the `seed` tag to `main` when anything was pushed or the tag is missing. Why: it is testable against the stand-in and idempotent; a push with `git` isn't. A repository that already holds agent-merged work therefore has the seed files overwritten, and files agents added are kept.
- **D2** [gap] release-gate plan T3: the sandbox's seed is a single `README.md` and it is tagged `seed` too, but `reset` leaves its `main` alone; only the e2e project is moved back to the tag (D9). Why: the scenario tests bring their own commits, and no workflow may report the gate status in the sandbox.
- **D3** [gap] release-gate plan T3: both repositories get classic protection requiring `ci` with `enforce_admins` false and no required reviews, by `PUT /branches/main/protection`. Why: D9 and `docs/LIVE-SCENARIO.md` §2 say "classic protection" and "admins may bypass".
- **D4** [gap] release-gate plan T3: setup creates a missing repository, then checks every app and account on both repositories before changing anything else, then lists every problem. App check: installed, and every §9.1 permission present at the needed level or higher. Accounts: HUMAN has push access and BOT is a collaborator. Why: the issue asks for the check without saying when or how much; failing early avoids a half-set-up repository.
- **D5** [gap] release-gate plan T3: setup runs `agent-loop init --yes --repo-dir <clone>` on a persistent clone under the user cache directory (`agent-loop-release-gate/<owner>_<name>`), and does not commit what init writes. The e2e seed's `.agent-loop.toml` is rendered with the real repository and owner account when pushed (the plan says setup "replaces the owner id"). Why: init works from a git checkout and registers the profile's path, so the clone must stay.
- **D6** [gap] release-gate plan T3: `reset` deletes branches that start with `agent/`, closes every open issue and pull request (issues as `not_planned`), and removes only the loop's default labels (`profile.LoopMarkers`) from closed items. A reset with no argument covers both repositories; arguments name repositories explicitly. Why: the issue says "loop labels"; custom label names aren't known to the gate.
- **D7** [gap] release-gate plan T3 / D13: the guide fixes the secret names. Backend names: `github-app/<identity>/app_id` and `/private_key`, `gate/owner_token`, `gate/human_token`, `gate/bot_token`, `anthropic_api_key`. Actions secrets: `AGENT_LOOP_GATE_` plus the backend name upper-cased with non-alphanumerics as `_`, except `ANTHROPIC_API_KEY`. Logins are variables `AGENT_LOOP_GATE_OWNER`, `_HUMAN`, `_BOT`, not secrets. Why: T4 and T7 read them; the plan names `AGENT_LOOP_GATE_*` and `anthropic_api_key` but not each one.
- **D8** [gap] release-gate plan T3: the manifests are named `agent-loop-gate-<identity>`, are private, have no webhook, and carry exactly the §9.1 permissions from `github.AppManifest`. Apps made from them get their private key from the app's settings page, because only the automatic manifest flow returns it. Why: the manual flow can't convert the manifest code.
- **D9** [gap] release-gate plan T3: `setup` and `reset` take the owner's token from `AGENT_LOOP_GITHUB_OWNER_TOKEN`, else `gh auth token`; the apps' keys come from `--secrets keychain|env-file`. Why: lets setup run before the Keychain holds the gate's own secrets.
- **D10** [gap] review R1, release-gate plan T3: the gate config is validated. The owner and both repository names must match `^[A-Za-z0-9._-]+$` with no `..`, and each repository name must start with `agent-loop-`, so `agent-loop` itself and real projects are refused. `--sandbox` and `--e2e` stay overridable within that. Reset also refuses, before any write, a repository without the topic `agent-loop-release-gate`, which setup adds to both repositories; and `reset a b` checks every argument before resetting any (R6). Why: the issue says reset can't wipe a real project; the config was free-form flags.
- **D11** [gap] review R3, release-gate plan D12: reset re-pushes the seed. After moving main to the seed tag it compares the seed files with `testdata/e2e-project` as read now, pushes what differs and moves the tag. Reset needs the owner's id to render the profile, so the CLI reads it with `gh` for reset too.
- **D12** [gap] review R4, release-gate plan T3 (amends D1): setup on the e2e project moves main back to an existing `seed` tag before comparing files, so the tag never moves over merged work and files agents added are dropped. Why: D9 says later runs must start from the same code.
- **D13** [gap] review R7, release-gate plan T3: reset on the e2e project reads the seed tag before it closes or deletes anything and fails with "run setup first" if it is missing.
- **D14** [gap] review R2, release-gate plan D9: setup's classic protection sends `enforce_admins: false` and `allow_force_pushes: false`; the owner's force move of main relies on the admin bypass. The stand-in models that rule and a test shows an admin passes, a non-admin and an admin under `enforce_admins` don't. `TestLiveSetup` now runs a reset after a commit on main to prove it on GitHub.
- **D15** [gap] review R9, release-gate plan T3: setup adds the topic only to a repository it creates, or one that already carries it. An existing repository without the topic is refused, before any write, unless the owner passes `--adopt <owner/name>` naming exactly that repository (which must be one of the two gate repositories). Why: otherwise a flag naming any `agent-loop-*` repository would make setup tag it and let reset wipe it.
- **D16** [gap] review R10, release-gate plan T3: before any write, setup and reset check that the owner token's account (`GET /user` on the API), gh's account and `--owner` are the same login (case-insensitive) and refuse otherwise. Why: the apps, reset and the seed profile assume one owner account.
- **D17** [gap] review R11, release-gate plan T3: `--api` must be https, or http on a loopback address (`localhost`, `127.0.0.0/8`, `::1`), so the owner's token never goes out in the clear; tests use loopback.

## Verification

`$WF verify --plan`, `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`. The live run (`TestLiveSetup`) was not run: it needs real apps and accounts.

## Risks and open questions

None beyond the decisions.

## Outcome

Built as planned. The stand-in is single-repository, so tests use two `githubtest` servers, one per repository. Not run live.

Review round 1: R1 (D10), R3 (D11), R4 (D12), R7 (D13), R2 (D14), R5 (app permission and error tests), R6 (arguments checked first) and R8 (D4 and the guide reworded) led to changes. No pushbacks.
Review round 2: R9 (D15, `--adopt`), R10 (D16) and R11 (D17) led to changes. No pushbacks.
Review round 3: R12 led to a change (setup tags a repository right after creating it, so the app-check rerun works). No pushbacks.
