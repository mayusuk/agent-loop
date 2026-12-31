# Live checks

The release gate (TECHNICAL-SPEC §14, §15) runs these checks before every `vX.Y.0` release. The tiers below are its tiers 1 (Temporal), 2 (GitHub adapter) and 3 (Scenario). The gate adds tier 0 (preflight) before them and tier 4 (real delivery with `agent-loop-claude`) after them, and `release.yml` enforces the result. Tier 3 is needed only for a major release (`vX.0.0` with X ≥ 1); a minor release, which is every `v0.Y.0`, needs tiers 0, 1, 2 and 4 (#392).

PRODUCT-SPEC §11.1 runs twice: against the fakes in CI (`TestScenario11_1_Step1_...` to `Step9_...` in `internal/workflows`), and on a real GitHub test repository. This page is the setup for the real runs. Every live test is skipped unless `AGENT_LOOP_LIVE=1`, so CI never needs credentials. None of them may point at a repository anyone uses.

There are three live tiers. Run them in this order, since each needs what the one before proves.

| Tier | Test | Needs |
| --- | --- | --- |
| Temporal | `TestLiveTemporal_DevServer`, `TestLiveTemporal_ComposeStack`, `TestLiveTemporal_CapableHostWait`, `TestLiveTemporal_Upgrade`, `TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild` (`internal/workflows`) | Network for the dev server download, or Docker for Compose; the previous release's tag (`git fetch --tags`) for `_Upgrade` |
| GitHub adapter | `TestLiveConformance` (`internal/adapters/github`), C1–C28 (C28 can't be scripted on GitHub and checks nothing there) | A sandbox repository, three apps, three accounts |
| Scenario | `TestScenario11_1_Live`, `TestScenario11_1_Live_Step9`, `TestScenario11_2_Live`, `TestScenario_GateFix_Live` (`cmd/agent-loop`) | A sandbox set up with `agent-loop init`, a running server, the scripted handler |

## 0. One-time setup for the release gate

**The short way:** `scripts/release-gate-bootstrap.sh` walks through everything in this section on the owner's Mac, step by step, and can be run again at any point: it registers and installs the three apps from their manifests, invites HUMAN and BOT and accepts the invitations with their tokens, stores the Claude credential (a subscription token from `claude setup-token`, or an API key), runs setup until it checks out, and optionally sets up the Actions environment. `scripts/release-gate-bootstrap.sh run` then runs the gate. It keeps the gate's secrets in an env file, `~/.config/agent-loop/release-gate.secrets.env` (mode 600), and reads the owner token from `gh` when needed, never storing it. `scripts/release-gate-bootstrap.sh help` lists the steps. The rest of this section is what it does, by hand. What it keeps between steps, since each step runs on its own:

- `~/.config/agent-loop/release-gate.conf`: the three logins (not secret), sourced by every step.
- `~/.config/agent-loop/release-gate.state`: the app installs you confirmed. The owner's token can't list an app's installations, so `apps` records each install you confirm and skips it later (`apps --reinstall` opens the install pages again); setup's own check (`verify`) is what proves the installs. A manifest code GitHub won't convert, or an app registered by hand, is entered by its App ID, slug and a downloaded private key file (work plan #297 D7).
- `~/.config/agent-loop/runs/<time>-<commit>/`: each `run`'s report and result, outside the work tree, since a report inside it would make the next run's tree dirty, which never passes (#297 D6).
- `AGENT_LOOP_GATE_CONF_DIR` moves the whole `~/.config/agent-loop` directory the script uses; its tests set it to a temporary directory so they never touch your real files (#297 D5).

The owner token is never written to disk: each step reads it from `gh auth token` and exports it as `AGENT_LOOP_SECRET_GATE_OWNER_TOKEN` and `AGENT_LOOP_GITHUB_OWNER_TOKEN` for that run. The `actions` step uploads that same token as the environment secret, and says that a dedicated token is safer, since the owner token reaches beyond the two dummy repositories (#297 D2). The `claude` step asks `subscription` or `api` (default `subscription`, `anthropic` is an alias for `api`, and any other answer is asked again), offers `claude setup-token` only when `claude` is on `PATH` and you say yes, and storing one credential removes the other, so the one stored is the one used (#300 D3).

The gate uses two dummy repositories under the owner's account: `agent-loop-sandbox` (tiers 2 and 3, and the second project of tier 4's several-projects run) and `agent-loop-e2e-project` (tier 4, seeded from `testdata/e2e-project/`). `scripts/release-gate-setup.sh` creates them with `gh`, or reuses them if they exist. It also:

- marks both repositories with the topic `agent-loop-release-gate`, pushes the seed and tags it `seed` (on the e2e project it first puts `main`'s files back to an existing tag's, so the tag never covers merged work; `release-gate reset` later does the same: when `main`'s files differ from the tag's, the owner commits the tag's tree on top of `main` (a fast-forward, never a force push, which GitHub refuses on the protected `main` even to an admin) and moves the tag to that commit, #404);
- makes `main` require the status check `ci`, with classic protection that lets admins bypass it (release-gate plan D9);
- runs `agent-loop init` on both, in clones under the user cache directory, always with `--config` pointing at the gate's own deployment config (`<work-dir>/deployment.toml`: the gate's `--secrets` backend and file, and its own projection database and socket under the work directory, written only when init is about to run, so a refused `reset` writes nothing; `release-gate run` writes its own copy in its run directory instead, so no other process, such as a `go test ./...` or a `setup` on the same machine, can change it during a run, #421). The gate never touches your own deployment config (`~/.config/agent-loop/deployment.toml`), and never lets `init` create apps: setup stops if the gate's shared apps (`github-app/coder`, `reviewer`, `loop`) are missing from the secrets the config names. Which secrets those are is your choice: with an env file (`--secrets env-file --secrets-file <path>`, the bootstrap's `release-gate.secrets.env`) the gate reads and writes only that file; with the default `--secrets keychain` it uses the same Keychain service (`agent-loop`) and the same names as a default macOS deployment of your own, so on a Mac where you also run agent-loop, use an env file to keep them apart. Re-running setup repairs rulesets that let another app bypass them (init's "repair ruleset" step);
- checks that the three apps are installed on both repositories with the permissions INTEGRATION-SPEC §9.1 gives them, and that HUMAN can write and BOT has access. It lists every missing app and account, then stops before it changes anything else (it creates a missing repository first, so the apps can be installed on it).

How setup and reset do it (work plan #272, #309):

- **The seed.** Setup pushes the seed through the contents API, one commit per file that is missing or differs from the seed, and then moves the `seed` tag to `main` when it pushed anything or the tag is missing (D1, D12). The sandbox's seed is one `README.md`, also tagged `seed`, but `reset` leaves the sandbox's `main` alone: the scenario tests bring their own commits (D2). The e2e seed's `.agent-loop.toml` is rendered with the real repository and the owner's account ID when it is pushed (D5); in `testdata/e2e-project` its owner is `mayusuk` (id 18241114) and its repository `mayusuk/agent-loop-e2e-project` (#271 D3). Reset on the e2e project reads the `seed` tag before it closes or deletes anything, and fails with "run setup first" if it is missing (D13).
- **The seed's issues.** `testdata/e2e-project/issues.yaml` is `issues:`, a list of exactly three `{title, body, check}`; an unknown key or any other count is an error. `internal/releasegate/issues.yaml` is an embedded copy (`go:embed` can't reach a nested module), and a test fails if the two differ (#271 D1, D2). The seed's `ci` workflow is one job named `ci` on Ubuntu, running gofmt, vet, build and test, since tier 4 needs one status named `ci` (#271 D4).
- **Protection.** Both repositories get classic protection on `main` (`PUT /branches/main/protection`) that requires `ci` with strict on (a branch must be up to date with `main`, as `agent-loop init` sets it and INTEGRATION-SPEC §9.7 wants for the base branch), with no required reviews, `enforce_admins: false` and `allow_force_pushes: false`; reset restores the same (D3, D14, #371 D1).
- **The clones.** `agent-loop init --yes --repo-dir <clone>` runs on a persistent clone at `<work-dir>/<owner>_<name>`; what init writes is not committed (D5). The gate stores one set of apps for all its repositories, so before `init` (setup) and `init --check` (tier 0) the clone's `.agent-loop.toml` is made to carry the shared refs `secret://github-app/<role>`, and every run profile the gate generates uses them too, whatever the clone's profile names. A clone with no profile first gets a starter profile (the tracker and code host repository, the shared `[identities]` with the owner, the starter handlers), which init keeps, because init reads an existing profile's refs before it looks for apps. An existing profile has only its `[identities]` coder, reviewer and loop lines rewritten, on every setup and run, so old clones heal. The change stays local and untracked; a tracked profile (the e2e seed's) is restored with `git checkout` before `git pull --ff-only`. `agent-loop init` itself is unchanged (#309 D1, D2; owner: no product change, 2026-12-09). Tier 0's `init --check` gets a deployment config with the same secrets backend and the project registered under the clone's own `.agent-loop.toml`, not the generated profile, so it exits 0 on a good clone and 1 on real drift (#309 D3).
- **What reset clears.** It deletes branches that start with `agent/`, closes every open issue (as `not_planned`) and pull request, and removes only the loop's default labels (`profile.LoopMarkers`) from closed items; custom label names aren't known to the gate. With no argument it resets both repositories; arguments name repositories explicitly, and every argument is checked before any is reset (D6, D10).
- **Refusals, before any write.** The owner and both repository names must match `^[A-Za-z0-9._-]+$` with no `..`, and each repository name must start with `agent-loop-`; `--sandbox` and `--e2e` can change the names within that (D10). Setup adds the topic `agent-loop-release-gate` only to a repository it creates or one that already carries it; an existing repository without the topic is refused unless `--adopt <owner/name>` names exactly that repository, which must be one of the two gate repositories (D15). The owner token's account (`GET /user`), `gh`'s account and `--owner` must be the same login, ignoring case (D16). `--api` must be https, or http on a loopback address (`localhost`, `127.0.0.0/8`, `::1`), so the owner's token never travels in the clear (D17).

GitHub can't create apps or accounts by API, so do these by hand first. They are one-time.

### Cleaning up after a setup run before issue #317

Earlier versions ran `agent-loop init` against your own deployment. If yours has the two dummy projects, remove `agent-loop-sandbox` and `agent-loop-e2e-project` from `~/.config/agent-loop/deployment.toml`, delete the `github-app/agent-loop-sandbox/*` and `github-app/agent-loop-e2e-project/*` secrets from your secrets store, and delete the extra GitHub Apps that init created (Settings, Developer settings, GitHub Apps). Then run `scripts/release-gate-setup.sh` again: it repairs the rulesets that let those apps bypass them.

### The apps

Register one app per identity, from the manifests in `tools/release-gate/manifests/`. Each manifest is named `agent-loop-gate-<identity>`, private, with no webhook, and carries exactly the §9.1 permissions from `github.AppManifest` (work plan #272 D8). The bootstrap names the apps `agent-loop-gate-<role>-<owner>`, cut to GitHub's 34 characters, since app names are global on GitHub, and stores each app's slug as `github-app/<role>/slug` to open its install page later (#297 D3). An app made by hand from a manifest gets its private key from its settings page, because only the automatic manifest flow returns one. The manifests are `coder.json`, `reviewer.json` and `loop.json` (regenerate them with `go run ./tools/release-gate manifests tools/release-gate/manifests`, and a test fails if they drift from §9.1):

1. Open `https://github.com/settings/apps/new` (or your organisation's page) and use the manifest form: paste the file's JSON, or post it as the `manifest` parameter. Names are unique across GitHub, so if `agent-loop-gate-coder` is taken, add a suffix in the form.
2. On the new app's page, note its **App ID** and choose **Generate a private key**. The `.pem` downloads once.
3. Choose **Install App** and install it on `agent-loop-sandbox` and `agent-loop-e2e-project` only. Create the repositories first with `scripts/release-gate-setup.sh`, which stops at the app check, or with `gh repo create`.
4. Store the App ID and the key as in the secrets table below.

The loop manifest also asks for `actions: write`, which is optional (INTEGRATION-SPEC §9.1): a gate app registered earlier works without it, and the setup doesn't ask for it.

**Existing REVIEWER app (#343).** The reviewer manifest now asks for `contents: write`, because GitHub counts an approval toward required approving reviews only from an account with write access, and C14 needs it. An app registered earlier has `contents: read`: open the app's settings (Settings, Developer settings, GitHub Apps, the reviewer app, Permissions & events), raise **Contents** to **Read and write**, save, then open the installation on `agent-loop-sandbox` and `agent-loop-e2e-project` and accept the permission update (GitHub emails the owner and shows a banner). Until you accept it, `project validate` reports `app_permission_missing` for the reviewer. Don't add the reviewer app to any ruleset bypass list. Open item, not settled by live C14 (it approves with a `contents: write` token): whether a review token narrowed to `contents: read` still counts once the installation has `contents: write`. To probe it once by hand, mint a reviewer installation token narrowed to `contents: read`, approve a pull request on a branch that requires one approval, and check whether the merge is allowed.

### The HUMAN and BOT accounts

Two more GitHub accounts, which can be free personal accounts:

- **HUMAN** is invited as a collaborator with write access to both repositories (it also forks them in tier 2).
- **BOT** is invited as a collaborator with read access when the owner is an organization. A personal account's repositories have no read-only collaborators, so there BOT can write; the gate only needs it to have access. It is the account in the profile's `manual_comment_bots`, for the tier 2 cases that comment as a bot.

Create a personal access token for each. HUMAN's token needs `repo`. BOT's needs `repo` too, to comment on a private repository. The OWNER token is the one `gh auth login` holds, or `AGENT_LOOP_GITHUB_OWNER_TOKEN`.

### Secrets

Every secret the gate reads. On the owner's Mac they are Keychain items (service `agent-loop`, account = the name below). Write the two Claude rows with `agent-loop secrets set CLAUDE_CODE_OAUTH_TOKEN` or `agent-loop secrets set ANTHROPIC_API_KEY`, which store them under the lower-case name. `secrets set` takes only names that match `^[A-Z][A-Z0-9_]*$` (TECHNICAL-SPEC §11), so write every other row with `security add-generic-password -s agent-loop -a <name> -w`. In GitHub Actions they are environment secrets of the `release-gate` environment (work plan #276 D9), which the gate workflow writes to the env file as `AGENT_LOOP_SECRET_<NAME>` (every character that isn't a letter or digit becomes `_`, in upper case).

| What | Keychain name | Actions environment secret |
| --- | --- | --- |
| Coder app's ID | `github-app/coder/app_id` | `AGENT_LOOP_GATE_GITHUB_APP_CODER_APP_ID` |
| Coder app's private key (PEM) | `github-app/coder/private_key` | `AGENT_LOOP_GATE_GITHUB_APP_CODER_PRIVATE_KEY` |
| Reviewer app's ID | `github-app/reviewer/app_id` | `AGENT_LOOP_GATE_GITHUB_APP_REVIEWER_APP_ID` |
| Reviewer app's private key | `github-app/reviewer/private_key` | `AGENT_LOOP_GATE_GITHUB_APP_REVIEWER_PRIVATE_KEY` |
| Loop app's ID | `github-app/loop/app_id` | `AGENT_LOOP_GATE_GITHUB_APP_LOOP_APP_ID` |
| Loop app's private key | `github-app/loop/private_key` | `AGENT_LOOP_GATE_GITHUB_APP_LOOP_PRIVATE_KEY` |
| OWNER's token (`repo`, `administration`, `workflow`) | `gate/owner_token` | `AGENT_LOOP_GATE_OWNER_TOKEN` |
| HUMAN's token | `gate/human_token` | `AGENT_LOOP_GATE_HUMAN_TOKEN` |
| BOT's token | `gate/bot_token` | `AGENT_LOOP_GATE_BOT_TOKEN` |
| Claude subscription token for `agent-loop-claude`, from `claude setup-token` (work plan #300). One of the two Claude rows is required; the gate uses this one when both are stored | `claude_code_oauth_token` | `CLAUDE_CODE_OAUTH_TOKEN` |
| Anthropic API key for `agent-loop-claude`, the alternative (release-gate plan D13) | `anthropic_api_key` | `ANTHROPIC_API_KEY` |

The installation ID is found from the repository, so it isn't stored. Tier 2's coder (push scope), reviewer (worker scope) and loop installation tokens are minted fresh at the start of each run, and the apps' bot logins are `<slug>[bot]` (#273 D8). Locally, `setup` and `reset` use `AGENT_LOOP_GITHUB_OWNER_TOKEN` when it is set, and the `gh` login otherwise, so `setup` works before the Keychain is filled. `reset` also needs the GitHub App secrets in the secrets backend, because it runs `agent-loop init` to repair the rulesets (as `setup` does), and fails naming what is missing. Tier 4 (`TestRealDelivery_Live`, run by `release-gate run`) needs a Claude credential in the secrets backend for both runners: the subscription token `claude_code_oauth_token` (`claude setup-token`, then `agent-loop secrets set CLAUDE_CODE_OAUTH_TOKEN`), or else the API key `anthropic_api_key` (`agent-loop secrets set ANTHROPIC_API_KEY`). The gate uses the token when it is stored, and the preflight fails naming both when neither is. The gate's profile gives each stage `agent_secrets` listing the one chosen, for example `["CLAUDE_CODE_OAUTH_TOKEN"]` (work plan #274 D6, #300 D1). It runs twice, once per runner, each on its own server (`^TestRealDelivery_Live$/^LocalRunner$` and `/^DockerRunner$`; `release-gate run --tiers 4local` or `4docker` runs one, each within the 6-hour Actions job limit), and tier 4's third run is §11.2 step 10's real mint (`--tiers 4mint`, section 4); the Docker run uses `--docker-image` as the base image (default `ghcr.io/mayusuk/agent-loop-base:latest`, or a local `agent-loop-base:dev`, and the image must hold `agent-loop-claude`): before the run the gate builds the e2e project's own image from the seed's `Dockerfile.agent-loop` (the base plus Go, TECHNICAL-SPEC T10) as `agent-loop-e2e-project:gate`, and the Docker stages run in it. The gate resets the repositories before each tier-4 run that follows another, so each starts from the seed, and it keeps the `result.json` and `run.log` of every handler run that did not end `done` under `release-gate-logs/<run>/runs/` (#404). `AGENT_LOOP_LIVE_DELIVERY_DEADLINE` sets each issue's deadline (default 40m). The report lists each issue's attempts, review rounds and duration. The test watches its worker: once the worker has died, no further seed issue is filed, and each remaining attempt fails at once with "the worker is not running: ..." and the worker's output. A failed attempt's reset still closes the issue and its change then, but does not wait for the item to leave the board, which needs a worker to see the close (#358 D1, D2). TECHNICAL-SPEC §14 ("Real delivery") has the rest of the test's rules.

Not secret, so a variable, not a secret (environment locally, repository variables in Actions):

| Variable | Value |
| --- | --- |
| `AGENT_LOOP_GATE_OWNER` | The owner account's login. `release.yml` also checks the `release-gate` status's creator against it |
| `AGENT_LOOP_GATE_HUMAN`, `AGENT_LOOP_GATE_BOT` | The two accounts' logins |

### Run it in GitHub Actions

`.github/workflows/release-gate.yml` runs the gate on `ubuntu-latest` (release-gate plan D1, D10; work plan #276). Set these up in the repository that holds the workflow before the first dispatch:

- **The `release-gate` environment** (Settings, Environments): every tier job and the final post job run in it (work plan #276 D9). Limit its deployment branches to `main`, and add the owner as a required reviewer, so a collaborator with write access can't dispatch the gate or read the owner token: each job waits for the owner's approval.
- **Environment secrets**, added to that environment and not to the repository: every name in the "Actions environment secret" column above, which is the nine `AGENT_LOOP_GATE_*` secrets and `CLAUDE_CODE_OAUTH_TOKEN` and/or `ANTHROPIC_API_KEY` (set the one you use, and delete the other: the gate prefers the token when both are set). The bootstrap's `actions` step mirrors the local choice: it uploads the Claude credential stored locally and deletes the other one from the environment. A delete that fails with HTTP 404 ("Not Found") counts as already deleted; any other failure stops the step, after the uploads, with an error naming the secret. When both are stored locally (only possible by hand), both are uploaded and neither is deleted (#303 D1, D2). Nothing else holds a secret.
- **Repository variables** (Settings, Secrets and variables, Actions): `AGENT_LOOP_GATE_OWNER`, `AGENT_LOOP_GATE_HUMAN` and `AGENT_LOOP_GATE_BOT` (the table above). The workflow's own `GITHUB_TOKEN` is read-only (`contents: read`); the status is posted with the owner's token, so the `release-gate` status is the owner's, as `release.yml` requires (D11).

The one variable `release.yml` also reads is `AGENT_LOOP_GATE_OWNER`. The workflow writes the secrets to an env file in the runner's temp directory (mode 600) with `scripts/release-gate-actions-secrets.sh`, in a step whose environment is the only place a secret appears, and logs `gh` in as the owner. Each tier job runs `scripts/release-gate-setup.sh` first, to clone and `init` the two repositories on its fresh runner. Every job checks out the one commit the `resolve` job made of the `ref` input. `4docker` builds `images/base/Dockerfile` from that commit as `agent-loop-base:dev` and passes it as `--docker-image`, since release builds push no `latest` tag and the image must hold this commit's `agent-loop-claude`; `4local` installs `@anthropic-ai/claude-code@2.1.326` (the image's version) and `bubblewrap` and `socat` for its sandbox. The `temporal` CLI v1.10.1 comes from its release tarball, checked against a pinned SHA-256 (work plan #276 D2, D6). The workflow takes a `release` input (`minor` by default, or `major`). The jobs run one after another (tier 0, 1, 2, 3, then tier 4's `4local`, `4docker` and `4mint`); for a minor release tier 3's job skips all its steps, so it still succeeds and the jobs after it run. The `4mint` job's time limit is 200 minutes, enough for two 90-minute attempts (#430 D7). The run stops at the first failed tier, and the last job merges the per-tier `release-gate-result.json` files with `release-gate merge` and posts the status only when every tier job succeeded. The gate can't pass in Actions yet: the workflow has no job for `4projects`, so the merge fails (#703; see "Running the gate in GitHub Actions" in docs/RELEASING.md). Until it has one, run the gate on your Mac. See docs/RELEASING.md to dispatch it.

### Run it

`scripts/release-gate.sh [--release major|minor|<tag>] [--tiers 0,1,2,3] [--secrets keychain|env-file --secrets-file <path>]` runs the tiers for you: `--release` (default `minor`) picks them, tiers 0 to 4 for `major` (or a tag `vX.0.0`, X ≥ 1) and 0, 1, 2 and 4 for `minor`, and `--tiers` runs any subset by hand. It writes each run's configs, starts and stops the server, runs the tests below with `go test -json` and writes `release-gate-report.md` and `release-gate-result.json`. A subset is never a pass. A tier 3 run (one of its four `go test` runs) that fails is reset and run once more in a fresh run directory; it passes if the retry passes, and the report's "Retried" subsection keeps the first attempt and its failure. Tier 4's step-10 run (`--tiers 4mint`) and step-12 run (`--tiers 4projects`) are retried the same way (#430 D7, #671). A run with a skipped test is not retried. `--tiers 3gatefix` runs only tier 3's gate fix run (#489 D5), as `4local`, `4docker`, `4mint` and `4projects` run one of tier 4's. `--run <regexp>` narrows tier 2 to the conformance cases whose subtest name matches (for example `--tiers 0,1,2 --run '^TestC(7|14)_'`, also through `scripts/release-gate-bootstrap.sh run`); a filtered run is never a pass either, and the reset before it still runs. It needs the `temporal` CLI on PATH (`brew install temporal`): every server run (tier 0's server check and each of tier 3's four runs) gets its own fresh in-memory dev server, started with `temporal server start-dev --headless --port <free port>` and the worker-versioning `--dynamic-config-value` flags (see `versioningArgs` in `internal/workflows/live_temporal_test.go`), and a fresh state directory, then stops both. Restarting only `agent-loop server` does not reload a profile, because the ProjectWorkflow that Temporal still holds keeps the config it started with; so by hand, start a new Temporal as well (or terminate the workflow). The steps below are the same checks by hand.

```sh
export AGENT_LOOP_GATE_OWNER=<you> AGENT_LOOP_GATE_HUMAN=<human> AGENT_LOOP_GATE_BOT=<bot>
scripts/release-gate-setup.sh                        # keys from the Keychain
scripts/release-gate-setup.sh --secrets env-file --secrets-file ~/.config/agent-loop/release-gate.secrets.env
go run ./tools/release-gate reset                    # close items, delete agent/* and conformance branches, main back to seed, protection and rulesets repaired
AGENT_LOOP_LIVE=1 go test -count=1 -run TestLiveSetup -v ./tools/release-gate/
```

`reset` writes only to the two repositories above, and only when they carry the topic `agent-loop-release-gate` that setup adds. Repository names must be `agent-loop-<something>` in GitHub's name syntax, so it can never be pointed at `agent-loop` itself or a real project. Given any other repository, even one under the same owner, or when one of several arguments is refused, it stops before calling GitHub. Before it closes anything it puts `main`'s classic protection back as setup made it (required checks with strict on, no required approvals, `enforce_admins` off) and runs `agent-loop init` to repair the rulesets, so a failed conformance case that left approvals required or a ruleset missing does not carry into the next run. It also deletes the `conformance-feature` and `conformance-fork` branches that case C10 pushes (the HUMAN account's own fork is not touched). On the e2e project it also re-pushes the seed and moves the tag when `testdata/e2e-project` has changed since setup. `release-gate run` does this reset on both repositories by itself, before tier 0, whenever the run includes any live tier (1 to 4); a `--tiers 0` run changes nothing. It is done before tier 0 because tier 0's `init --check` counts a missing ruleset as drift. It resets both again before every later live tier and before each tier-4 run after the first (TECHNICAL-SPEC §14, "Resets"). The report has a "Reset before the live tiers" section with one line per repository, and a failed reset fails the run. Restoring `main` never force-pushes: the owner commits the seed's files on top of `main` and moves `main` forward, which works because the base-branch ruleset lets the admin role bypass and classic protection (set with `enforce_admins` off) exempts admins from its required checks; the `seed` tag then moves to that commit (owner ruling on #405). `TestLiveSetup` runs a real reset to prove it.

## 1. Temporal

```sh
AGENT_LOOP_LIVE=1 go test -count=1 -run TestLiveTemporal_DevServer -v ./internal/workflows/
```

This starts a Temporal dev server (the SDK downloads the `temporal` CLI on first use) with worker versioning turned on, as the Compose stack's `dynamicconfig.yaml` does. It runs one item from claim to merge on the fake adapter, with versioned workers, the deployment's current version set, and the worker stopped and restarted after the implement. It checks that the item merges, that no handler runs twice, and that the item workflow is pinned to the build. Set `AGENT_LOOP_TEMPORAL_ADDRESS` (and `AGENT_LOOP_TEMPORAL_NAMESPACE`, default `default`) to run it against a server you started instead.

```sh
AGENT_LOOP_LIVE=1 AGENT_LOOP_COMPOSE=1 go test -count=1 -run TestLiveTemporal_ComposeStack -v ./internal/workflows/
```

This brings up the Compose file that `agent-loop server init` writes (Temporal on Postgres), under its own Compose project `agent-loop-livetest`, and runs the same check against it. It then takes the stack down and deletes its volume. It needs Docker running. It publishes Temporal on a free loopback port, not 7233, so your own stack can keep running (#321).

## 2. GitHub adapter conformance

The sandbox repository:

- Has a `main` branch that requires a status check named `ci`, with classic branch protection.
- Has the three rulesets `agent-loop init` creates (`agent-loop: loop branches`, `agent-loop: base branch`, `agent-loop: tags`). Run `agent-loop init` on it once.
- Has three GitHub Apps installed (coder, reviewer, loop) with the INTEGRATION-SPEC §9.1 permissions.
- Has three accounts: OWNER (an owner account, a repository admin), HUMAN (another account with write access, which can fork the repository), and BOT (a bot listed in `manual_comment_bots`).

| Variable | Value |
| --- | --- |
| `AGENT_LOOP_GITHUB_REPO` | `owner/name` of the sandbox |
| `AGENT_LOOP_GITHUB_API` | The API base, default `https://api.github.com` |
| `AGENT_LOOP_GITHUB_<ROLE>_TOKEN`, `_LOGIN` | For OWNER, HUMAN, BOT, CODER, REVIEWER and LOOP. For the apps, an installation token and `name[bot]` |
| `AGENT_LOOP_GITHUB_<APP>_APP_ID` | The app IDs of CODER, REVIEWER and LOOP, as the rulesets' bypass lists name them |

```sh
AGENT_LOOP_LIVE=1 go test -count=1 -run TestLiveConformance -v ./internal/adapters/github/
```

The trust cases C10, C13 and C15 (deferred from #16) run here too. C10 disables, removes and restores rulesets and, on an organization-owned repository, briefly makes HUMAN an admin. On a personal account only the owner can be an admin, so C10 records that case as impossible there (work plan #331 D1). C17 briefly adds the reviewer app to each ruleset's bypass list and removes it again. The OWNER token must be able to manage rulesets and collaborators. If a case fails because GitHub behaves differently from INTEGRATION-SPEC, file it as a `spec` issue rather than changing the adapter to match (plan D4).

## 3. The scenario

The live run takes every §11.1 step, with the same scripts as the fake run (work plan #25 D9). The test builds `agent-loop` and runs `agent-loop worker` itself, so that step 4 can kill it. It acts as the owner and as HUMAN, and reads the repository with the loop's own adapters and the board through the server's API socket. Three things make each step's events happen when the step says, rather than when an agent or CI happens to produce them:

- **Scripted handlers.** Every stage runs `scripthandler` (`internal/scripthandler`), which hands each run to the test over a Unix socket. The test answers with what the step needs: a commit pushed with the run's own credentials, the review's findings and rulings, the address run's replies. So B's round 1 has its score-4 finding and C reaches the round limit every time.
- **The gate.** The test reports the profile's one gate (a commit status) on every scenario head: `pending` while a step holds the item, `success` otherwise. That is how "before it merges" happens: the owner acts while the gate is pending, then the test passes it. No GitHub Actions workflow may report that status.
- **The owner's and HUMAN's actions.** The test makes them with their tokens: review comments, thread resolutions, pushes, label changes, closes, and on step 6 the loop-branch ruleset change. In step 1 the address run's own attempt to resolve a thread is made with a coder-app token the test issues.

Setup:

1. Use the sandbox from tier 2. Its `main` requires the status check named by the profile's gate (for example `ci`). Remove any workflow that reports it.
2. Run `agent-loop init` on it and keep the default labels, `wip`, `max_rounds`, `resume_rounds`, `blocking_threshold` and `address_threshold` (2, 3, 1, 4, 1). Make sure no other ready issue is open.
3. Point every stage at the scripted handler, with paths short enough for a Unix socket (under about 100 characters). The test builds `scripthandler` at the first path and listens on the second:

   ```toml
   [stages.implement]
   command = ["/tmp/al/scripthandler", "/tmp/al/h.sock"]
   runner = "local-unsandboxed"
   # the same for [stages.review] and [stages.address]
   ```

   `local-unsandboxed` is needed because the sandbox wraps only `agent-loop-claude`; the scripted handler runs no agent.
4. For `TestScenario11_1_Live` (steps 1–8), set `limits.daily_agent_runs` to at least 100. Leaving it unset doesn't do: the default is 20 (FR-16 AC3). The gate sets 1000, the largest allowed (#351 D1).
5. Run `agent-loop server init` and `agent-loop server start`. Don't start a worker: the test runs its own.
6. Optional, for NFR-4 AC2: turn on "Block all incoming connections" in the macOS firewall (System Settings → Network → Firewall → Options). agent-loop polls GitHub, its API is a Unix socket, and Temporal listens on 127.0.0.1, so the scenario must pass this way.

| Variable | Value |
| --- | --- |
| `AGENT_LOOP_LIVE_CONFIG` | The deployment config's path |
| `AGENT_LOOP_LIVE_HANDLER`, `AGENT_LOOP_LIVE_HANDLER_SOCKET` | The two paths in the stage commands |
| `AGENT_LOOP_GITHUB_OWNER_TOKEN` | A token of the profile's first owner account |
| `AGENT_LOOP_GITHUB_HUMAN_TOKEN`, `_LOGIN`, `_ID` | The other human's token, login and numeric account ID |
| `AGENT_LOOP_GITHUB_API` | As in tier 2 |
| `AGENT_LOOP_LIVE_STEP_TIMEOUT` | How long one wait in a step may take, default `1h` |
| `AGENT_LOOP_LIVE_SERVER_LOG` | The server's log file, if you redirect it, so the credential check reads it too |
| `AGENT_LOOP_LIVE_LOG_DIR` | Where the test's worker logs (`worker-*.log`) go. The gate sets it to the run's directory, which it keeps the logs of. Unset, they go to a temporary directory the test removes |

The test checks the loaded profile before it starts, with `releasegate.CheckScenarioProfile`, the function the gate also runs on the profile it writes, so the two can't drift: every stage runs the scripted handler with `local-unsandboxed`; the one gate is `ci`; `wip`, `max_rounds`, `resume_rounds`, `blocking_threshold` and `address_threshold` are 2, 3, 1, 4 and 1; the daily limit is as above (4 for step 9); and `[stages.review] capabilities` equal the run's as a set, order and duplicates ignored, where a run with none needs the default `["agent"]` (TECHNICAL-SPEC §6.4) (#351 D2, #357 D1).

```sh
AGENT_LOOP_LIVE=1 go test -count=1 -timeout 12h -run 'TestScenario11_1_Live$' -v ./cmd/agent-loop/
```

The steps run in order, 1 to 8, each with its own items, as each fake step is its own run. A step closes whatever it leaves open, so the next one starts with both WIP slots. A step that can't complete fails; none is skipped. After a failed step, the later steps fail at once with "not run", so a failure does not cost hours of waits. Each time it polls (every 10 s) the test checks that its worker is still running, and fails if it died (#354 D2). At the start the test records the owner's ruleset read in the deployment's projection (as `init` or `project validate --owner-login` does), so the coder's commits are trusted. Under the gate, the server, Temporal and worker logs and the `go test` output of each run are kept in `release-gate-logs/<run>/` beside the report (and uploaded by the GitHub Actions gate), scrubbed of secrets. What differs from the fake run:

- **Step 4.** The worker is killed while B's review is in its handler (on the fake, after the review was posted), and restarted 30 seconds later. The test checks for one round-1 review, the rerun, and a `worker_lost` run.
- **The owner pushes only while the item is stopped (D47).** The owner never pushes while an item runs. In steps 3, 5 and 6 the owner pushes while the item is escalated and resumes after. A push made while the item is stopped is the owner's, and the review after it is an `owner_push` review.
- **Step 5.** The test escalates B5 while it is merging on its held gate, pushes as the owner, and resumes B5, as §11.1 step 5 says (D47). It checks for an `owner_push` review of the owner's head, and that B5 merges with round 1 used.
- **Step 6.** The loop-branch ruleset refuses HUMAN's push, and the test checks that it does. It then disables and re-enables the ruleset, which makes D's commits untrusted (D40), and reads the rulesets again as the owner (INTEGRATION-SPEC §9.8 step 8). The owner pushes a commit while D is escalated, then resumes: the resume approves D's earlier commits, and the owner's push gets an `owner_push` review. The ruleset is changed and read again once more, which makes that push untrusted and escalates D the second time. This is the one difference §11.1 itself names.
- **Notifications.** Step 3's desktop notification is checked as the escalation decision's `notify` action in the decision log; the deployment's notifiers deliver it.
- **Step 8.** Every board read of the whole run must show a state and a next action or a wait for each item. Every log of the test's worker, the server's log if given, every run log under the workspace root's `results/` (but not the handlers' own `out/` files), and every text the worker posted on the scenario's issues and pull requests must hold no token of the test accounts, no run's `GH_TOKEN` (which the handler echoes into its output), and nothing shaped like a GitHub token or a private key.

Step 9 needs a small daily limit, which would stop steps 1–8, so it is its own test with its own profile settings:

1. Set `limits.daily_agent_runs = 4` and `timezone = "Etc/UTC"`. Rather than wait for a real 00:00, use the live test clock: `AGENT_LOOP_LIVE_CLOCK_OFFSET` (a Go duration under 24 hours) counts the project's day that much ahead, so 00:00 comes that much sooner. Pick it so 00:00 falls about 10 minutes from now, and at least 7 minutes after the test starts (for example, at 14:00 UTC, `AGENT_LOOP_LIVE_CLOCK_OFFSET=9h50m`); the gate does this for you. Set the same value, with `AGENT_LOOP_LIVE=1`, for the server and the test: the server refuses the variable without `AGENT_LOOP_LIVE=1`. Start a fresh Temporal dev server and a fresh state directory, then start the server, so it loads the profile and the clock (restarting the server alone keeps the running ProjectWorkflow's old config).
2. Run:

   ```sh
   AGENT_LOOP_LIVE=1 AGENT_LOOP_LIVE_CLOCK_OFFSET=<offset> go test -count=1 -timeout 4h -run 'TestScenario11_1_Live_Step9' -v ./cmd/agent-loop/
   ```

The test checks, as the fake run does, that the limit is reached after four agent runs with one of X and Y waiting for it, that Z isn't picked, and that after 00:00 (of the shifted day) all three continue on their own and merge, Z's implement starting after 00:00. It then runs the credential check.

Afterwards, close any items and pull requests a failed run left, delete the `agent/` branches, and put the profile's stages back.

## 4. The v0.2 additions (§11.2)

`TestScenario_GateFix_Live` (`cmd/agent-loop`) checks gates before review and a gate fix with the 11.1 setup and its scripted handler, whose profile declares the core's own contract version, `1.2` (plan #481 T8, work plan #489 D4). One item: its first head's gate reads pending until the board shows it `checking`, then fails; the address run must be `gate_failed` naming the gate, with nothing to answer, and pushes a fix whose gate passes; one clean round-1 review runs on the fix, never on the failed head, and the item merges with one `gate_fix` record and no escalation. A second item's change conflicts with its base from the moment it opens (the test pushes another version of the item's file to the base branch) while its gate reads pending: the loop must resolve the conflict in a `base_update` address run from `checking`, run the round-1 review on the merge commit, and merge with no escalation (#539). The test also checks that the conflicting head got no check run. To prove that GitHub withholds CI there, the sandbox repository needs a workflow on `pull_request`; `release-gate setup` adds none, so without one that check always passes. It isn't a PRODUCT-SPEC §11 step (#492). The gate runs it as tier 3's `gate fix` run, alone with `--tiers 3gatefix`:

```sh
scripts/release-gate.sh --tiers 3gatefix --secrets env-file --secrets-file ~/.config/agent-loop/release-gate.secrets.env
```

The scenario's held gates read pending only on a reviewed head (the test sets the gate as the review's result goes back), so a held item passes `checking`, gets its review and waits at the merge check (#485 D10, #489 D3).

`TestScenario11_2_Live` (`cmd/agent-loop`) is step 11. It takes the 11.1 setup, plus `capabilities = ["x", "agent"]` on `[stages.review]`: the test's own worker has only `agent`, so A11's review waits and the board shows `capable_host agent,x`; the test then starts a second worker, `scenario-h2`, with `agent,x`, and checks that only the review ran there.

```sh
AGENT_LOOP_LIVE=1 go test -count=1 -timeout 4h -run '^TestScenario11_2_Live$' -v ./cmd/agent-loop/
```

`TestScenario11_2_Live_Step10` is step 10 with the real `agent-loop-claude mint` on `agent-loop-e2e-project` (real-mint plan D8). The release gate runs it as tier 4's third run, `--tiers 4mint`, after the two delivery runs and a reset (#430). Its profile is the e2e project's plus, as `releasegate.CheckMintProfile` checks: `[stages.mint]` runs `agent-loop-claude mint` with the local runner and the Claude credential in `agent_secrets`; `source_of_truth = ["MINT-SPEC.md"]`, a two-feature spec in the e2e seed; `gates = ["ci"]`; and implement, review and address need `capabilities = ["mint-hold", "agent"]`. The test's worker has only `agent`, so it runs the mint while the items materialise makes wait and never start a Claude run. The test runs `agent-loop mint`, waits for `plan_proposed` (fails at once on `mint_escalated`), checks the proposal changes only `plans/<key>/` with `plan.md`, `tasks.yaml` and task bodies and that no item exists yet, merges it as the owner once `ci` allows, and then checks that every task in the merged `tasks.yaml` has exactly one item, ready or waiting on `capable_host agent,mint-hold`, blocked by its dependencies, under one tracking item, with no handler run. It ends with the step-8 credential check and closes the items it made. One run costs one Opus mint (two with the fix pass), about ten minutes. E's escalation, the worker kill during materialise, the items running and the invalid second proposal stay in the fake run, `TestScenario11_2_Step10_MintMaterialiseAndFix`. The gate accepts no skipped test, this one included.

```sh
release-gate run --tiers 4mint --secrets env-file --secrets-file <file> --out <dir>
```

`TestScenario11_3_Live_Step12` is §11.3 step 12, several projects, with the real `agent-loop-claude` and the local runner (TECHNICAL-SPEC §14 "Several projects"). The release gate runs it as tier 4's fourth and last run, `--tiers 4projects`, after a reset (#671). One server and one worker start with `agent-loop-e2e-project` alone. The test:

1. files the first seed issue and waits until its implement run is in progress, then notes the process ID and start time of the server and the worker;
2. adds `agent-loop-sandbox` with `agent-loop init --yes`, and waits until the worker serves it;
3. pauses it with `agent-loop project pause`, waits until the board shows it paused and 30 seconds more, and files a ready issue in it. The first project's run must still be in progress. The test then lets it end;
4. waits for the seed issue to merge, and checks it as the delivery runs do;
5. checks that the same run ended `done`, that the sandbox is still paused, with its issue open, ready, without a comment or a run, and that the server and the worker are the same processes. It ends with the step-8 credential check of the two projects' run logs and texts.

The gate writes the sandbox's profile for it, and passes that profile's directory in `AGENT_LOOP_LIVE_SECOND_DIR` and the server's process ID in `AGENT_LOOP_LIVE_SERVER_PID`. A real implement run takes about as long as adding a project does, so the gate holds the first project's: its implement command is a script that runs `agent-loop-claude` as it is, and then doesn't exit until the test has written the file `AGENT_LOOP_LIVE_RELEASE` (15 minutes at most). The test writes what it saw to `AGENT_LOOP_LIVE_PROJECTS_REPORT`. The gate's report shows it under "Several projects, 11.3 step 12". The gate resets both repositories after the run, also when it failed. If you stop the gate during the run, the next run's reset cleans them. One run costs one seed issue's Claude runs, about 6 minutes with the resets.

Like every live run on your Mac, its worker keeps its clones and run logs in the default work area, beside those of a worker of your own.

```sh
release-gate run --tiers 4projects --secrets env-file --secrets-file <file> --out <dir>
```

### Polling budget (TECHNICAL-SPEC Q4)

`TestQ4_PollingBudget` (`internal/adapters/github`) measures the calls against the GitHub stub. With two claimed items, both merging on a pending gate at the 60-second poll, an hour costs about 120 counted REST calls and 180 GraphQL queries. On the live run, read each installation's `GET /rate_limit` (`core` and `graphql`) before and after an idle hour with two items claimed, and record the GraphQL points used. The test fails if the measured cost passes half of GitHub's 5,000 an hour.
