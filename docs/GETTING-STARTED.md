# Getting started with agent-loop

> This guide is for agent-loop 0.5.0, which runs one GitHub project on your Mac or Linux machine, with one or more workers. Labels such as "v0.2" and "v0.3" below are product milestones (`specs/PRODUCT-SPEC.md` §12), not release numbers. The guide follows the onboarding in `specs/INTEGRATION-SPEC.md` §12. `agent-loop help` lists every command, and `agent-loop <command> --help` shows the flags of each command that takes any.

agent-loop runs your project's development loop with coding agents. It picks issues labelled `ready`, has one agent implement them, waits for your checks to pass, has another agent review the change, answers the review, and merges once nothing blocks it. When it needs you, it stops and asks.

This guide takes a GitHub repository to its first merged pull request in about 30 minutes, without writing any code.

## Contents

- [1. What you need](#1-what-you-need)
- [2. Install](#2-install)
- [3. Set up your project](#3-set-up-your-project)
- [4. See what it would do](#4-see-what-it-would-do)
- [5. Start the loop](#5-start-the-loop)
  - [Several workers](#several-workers)
- [6. When it needs you](#6-when-it-needs-you)
  - [Removing a project](#removing-a-project)
- [6a. Plan the next milestone](#6a-plan-the-next-milestone-v02)
- [7. Make it yours](#7-make-it-yours)
  - [Use your own handler](#use-your-own-handler)
  - [Changing the profile](#changing-the-profile)
  - [Run stages in a container](#run-stages-in-a-container-v02)
- [8. Upgrading](#8-upgrading)
- [9. Troubleshooting](#9-troubleshooting)

## 1. What you need

- macOS or Linux.
- Admin rights on the GitHub repository, checked out with a GitHub `origin` remote. Private repositories need a GitHub plan that supports rulesets.
- The [GitHub CLI](https://cli.github.com), logged in (`gh auth login`). `agent-loop init` uses its token to set up the repository (or pass `--oauth-client-id` to log in with an OAuth App's device flow instead).
- Docker, to run Temporal, the workflow engine agent-loop uses.
- The [Claude Code](https://docs.anthropic.com/claude-code) CLI, logged in (`claude` works in your terminal). This is only needed for the starter handlers.
- On Linux, the `bubblewrap` and `socat` packages, which Claude Code's sandbox needs (`sudo apt-get install bubblewrap socat` on Debian or Ubuntu). agent-loop runs the starter handlers in that sandbox, and a run fails if it can't start. Some Ubuntu versions also need an [AppArmor profile for bubblewrap](https://code.claude.com/docs/en/sandbox-troubleshooting#add-an-apparmor-profile-for-bubblewrap). macOS needs nothing extra.
- At least one required check on your default branch, for example your CI tests, that runs whenever a pull request is pushed. agent-loop never merges past a failing check. Without a required check, merges wait only for the review.

## 2. Install

With [Homebrew](https://brew.sh), on macOS or Linux:

```bash
brew install mayusuk/tap/agent-loop
agent-loop sign                  # macOS: after installing and after every brew upgrade; see "Keychain trust" below
agent-loop version               # checks that your shell finds it
```

Install the starter handlers, [`agent-loop-claude`](../handlers/README.md), from the same tap. They run Claude Code, so install and log in to Claude Code first (Homebrew reminds you):

```bash
brew install mayusuk/tap/agent-loop-claude
agent-loop-claude version        # checks that your shell finds it
```

`brew upgrade` upgrades both; see [Upgrading](#8-upgrading) for what to do around it.

### From source

Instead of Homebrew, you can build both from a checkout, with Go 1.25 or later:

```bash
git clone https://github.com/mayusuk/agent-loop.git
cd agent-loop
go install ./cmd/agent-loop ./handlers/cmd/agent-loop-claude   # installs into $(go env GOPATH)/bin
export PATH="$(go env GOPATH)/bin:$PATH"                       # add this line to ~/.zshrc or ~/.bashrc too
agent-loop sign                                                # macOS: do this after every build
agent-loop version                                             # checks that your shell finds it
```

### Start Temporal

However you installed agent-loop, run this once, with Docker running:

```bash
agent-loop server init           # writes ~/.config/agent-loop/deployment.toml and starts Temporal in Docker
```

Temporal's containers start again with Docker, so you don't repeat this after a restart. `server init` doesn't start agent-loop itself; that comes in [step 5](#5-start-the-loop).

### Keychain trust (macOS)

agent-loop keeps the GitHub Apps' keys in your macOS Keychain. Each item lets only agent-loop read it, so another program that asks gets a password prompt, not the key. macOS recognises agent-loop by its code signature. `go build` signs each build with its own hash, so a rebuild or an upgrade would be a different program, and every read would ask for your password. An unattended loop can't click **Allow**.

`agent-loop sign` fixes this. It signs the agent-loop binary with a certificate called `agent-loop code signing` and the identifier `dev.agent-loop`. The Keychain trusts every build signed that way, so an upgrade keeps working without a prompt.

- **The first time**, `agent-loop sign` creates the certificate in your login keychain. It's self-signed and stays on your Mac. macOS may ask once whether `codesign` may use its key: click **Always Allow**.
- **After every build or upgrade**, run `agent-loop sign` again, including after `brew upgrade` (Homebrew reminds you; it can't sign for you, because its install steps can't reach your login keychain). An unsigned build still runs, but `agent-loop init`, `server start` and `worker` warn about it, and once your keys are stored, `server start` and `worker` stop on an unsigned upgrade and tell you to run `agent-loop sign`.
- **If items trust a different build** (for example, keys stored before you first signed, or a build you forgot to sign), `server start` and `worker` stop and name the items, rather than wait for a prompt. `agent-loop init --check` reports them too. Run `agent-loop sign`, then `agent-loop init` in your project. It asks once, then macOS asks once for each item: enter your login password and click **Allow**. After that, init rewrites the items for the new build, and you won't be asked again.
- **If your keychain is locked** (for example, after a restart with no one logged in), `server start` and `worker` stop with "the keychain is locked". Unlock it with `security unlock-keychain` or by logging in, then start them again. `agent-loop init` lets macOS ask you to unlock it.

If you'd rather not use the Keychain, set `backend = "envfile"` under `[secrets]` in the deployment config. The keys then go into `~/.config/agent-loop/secrets.env`, which is also the default on Linux.

## 3. Set up your project

In your repository, run:

```bash
cd ~/code/my-project
agent-loop init
```

`init` asks before each change. Here's what it does:

1. **Detect**: checks that you're an admin on the repository and that it supports rulesets.
2. **Identities**: creates three GitHub Apps, `my-project-coder` (writes code), `my-project-reviewer` (reviews and approves; it never pushes, though GitHub only counts an approval from an app with `contents: write`, so it has that permission) and `my-project-loop` (labels and merges), each installed on this repository only. For each app your browser opens twice: once to create it (click **Create**), then once to install it on the repository. Their keys go into your macOS Keychain (on Linux, into `~/.config/agent-loop/secrets.env`).
3. **Profile**: writes `.agent-loop.toml` with sensible defaults and you as the owner, and registers the project in `~/.config/agent-loop/deployment.toml`. It offers to add the repository's other admins as owners, and asks for each stage's handler: press Enter to accept the starter handler (`agent-loop-claude implement`, `review`, `address`). If your default branch has no required checks, it asks which checks merges should wait for.
4. **Labels**: creates `ready`, `in-progress`, `needs-owner`, `blocked`, `paused`, `aborted`, `follow-up`, `plan`, `plan-proposal`, `feature` and `bug`.
5. **Push rules**: creates rulesets so that only the coder app and repository admins (you) can push to `agent/*`, only the loop app and admins can update your default branch (so the agents can't push to it or merge into it), and only admins can create tags. It offers an optional ruleset that keeps the coder app off every other branch and, if your default branch has required checks, offers to turn on "require branches to be up to date before merging". If your default branch has no required checks and your profile lists `gates`, it offers a separate ruleset, `agent-loop: required checks`, that makes GitHub require those checks too, with "up to date" on. Only admins can bypass it, so the loop's merges can't skip a check. If `init` warns that it hasn't seen a check with one of those names, check the spelling first: a required check that never reports blocks every merge. `init` never changes the ruleset's list of checks afterwards, so if you change `gates`, update it on GitHub. `init` and `project validate` warn while the two differ, and while a gate has never reported.
6. **Handlers**: shows each stage's handler, and for the starter handlers checks that `claude` is installed and logged in. Then it runs each handler program's setup check (`<program> init --check`). A handler that has setup to do shows what's missing, and `init` asks before running `<program> init`, which may add files to your repository for you to review and commit. A handler without setup shows "no setup"; the starter handler has none in this release.
7. **Gates**: shows your required checks, and warns if there are none.
8. **Validate**: checks everything and lists anything left to fix.
9. **Next steps**: tells you what to run next.

**If your reviewer app has only `contents: read`** (apps created by early releases do), give it `contents: write` (GitHub counts an approval toward required approving reviews only from an app with write access). In GitHub, open the reviewer app's settings (Settings, Developer settings, GitHub Apps), set Contents to Read and write, save, then accept the installation's permission update on the repository. `project validate` reports the missing permission until you do. The reviewer still never pushes and is in no bypass list.

**Letting the loop rerun CI jobs (optional).** When GitHub finds no runner for a required job, the loop can run it again itself. That needs one more permission on the loop app. `init` gives it to the apps it creates. For an app created earlier, open its settings (Settings, Developer settings, GitHub Apps, `<project>-loop`, Permissions & events), set **Repository permissions > Actions** to **Read and write**, save, then accept the permission update on the repository's installation. No restart is needed. Without it everything works as before, `project validate` shows a warning, and such an item comes to you with `gate_not_started`.

`init` doesn't touch your issues or pull requests, and doesn't commit anything. Review the profile, then commit it:

```bash
git add .agent-loop.toml && git commit -m "Add agent-loop profile" && git push
```

### Issues created by other tools

Some tools, such as the wf `plan-work` skill, mark ready issues with the label `status:ready` and write dependencies as "Blocked by #n" lines in the issue text. agent-loop reads neither by default:

- **The ready label.** If your repository has a `status:ready` label and no `ready` label, `init` offers to map the ready marker to `status:ready` (`--yes` takes the offer). With an existing profile, set it yourself in `.agent-loop.toml`: `[markers]` `ready = { label = "status:ready" }`.
- **Dependencies.** agent-loop reads only GitHub's native "blocked by" relationship, never the text. `agent-loop project validate` warns about each ready issue whose text says "Blocked by #n" without one, and prints the command that adds it:

  ```bash
  gh api -X POST repos/OWNER/REPO/issues/5/dependencies/blocked_by \
    -F issue_id=$(gh api repos/OWNER/REPO/issues/3 --jq .id)   # #5 is blocked by #3
  ```

  Or open the issue on GitHub and add the blocker under **Relationships**, **Mark as blocked by**.

## 4. See what it would do

```bash
agent-loop run --dry-run my-project
```

This changes nothing, and doesn't need the server running. It lists the issues the loop would pick and in what order, why it would skip the others, the workflows it would start and what it would write to GitHub. With the server running it also shows the claimed items' next actions and the WIP and daily limits; without it, it assumes no limit applies.

## 5. Start the loop

Both commands keep running, so start each in its own terminal:

```bash
agent-loop server start                  # terminal 1
agent-loop worker --capabilities agent   # terminal 2
```

The loop runs only while the server and a worker do, so keep the machine awake.

Pick a small, well-described issue, and give it the labels `ready` and `feature` (or `bug`). Don't start with one that changes `.github/workflows/`: the coder app isn't allowed to push there, so the issue would come back to you. Within about a minute it gets `in-progress`. Then watch:

```bash
agent-loop board
```

You'll see the item move from `implementing` to `checking`, where it waits for your required checks, and then to `in_review`. (With an `[environment]`, §7, it goes through `verifying` before `checking`.) If the review has findings, it goes to `addressing` and back through `checking` to `in_review`. Then it's `merging`, and once it's merged it leaves the board and the issue closes. The pull request shows the reviewer's findings, the coder's replies, and a status table in every review.

### Several workers

You can start more workers, each with its own `--name` (default: the machine's host name) and `--capabilities`. A worker with a name that a healthy worker already uses, with other capabilities, is refused. The board's hosts section lists each worker, its capabilities and whether it's healthy (it has recorded itself within the last minute). In v0.2 every worker must run on the same machine as the server. Workers on other machines come with the remote server in v0.3.

A stage runs only on a worker whose capabilities include all the stage's. By default a stage needs `agent`. To make a stage need more, list the capabilities in the profile, for example a review that needs a tool only one machine has:

```toml
[stages.review]
command      = ["agent-loop-claude", "review"]
contract     = "1.1"
capabilities = ["x", "agent"]
```

Then start one worker with `--capabilities agent` and another with `--capabilities agent,x`. The review runs only on the second one, and the other stages run on either. While no healthy worker has `x`, the review waits, the item stays in `in_review`, and `agent-loop board` shows `capable_host agent,x` as the reason. It doesn't time out or use a retry. Start a worker with `x` and it runs at once. A worker adds `docker` to its capabilities itself when the Docker daemon answers; `--capabilities docker` fails if it doesn't.

Two limits keep many workers from running too much at once: `limits.agent_runs` in the profile (default 2) caps one project's agent runs at a time, and `[limits] agent_runs` in the deployment config (default 4) caps all projects together. A stage over either limit waits, and the board shows `waiting for an agent-run slot`.

## 6. When it needs you

The loop never waits silently. When it can't decide something, it adds `needs-owner` to the issue and comments with what it needs, mentioning you. On macOS you also get a desktop notification; on Linux, GitHub's own notification for the mention is the one you get. Common reasons:

| Reason | What to do |
|---|---|
| The round limit was reached with a blocking finding | Read the findings. Push a fix or explain, then remove `needs-owner` to allow one more round |
| A required check failed and the coder couldn't fix it (`gate_failed`), after `max_gate_fixes` tries (default 2), or the coder said the failure isn't in the change | Read the failing check and the coder's reason. Fix the check, CI or the code, then remove `needs-owner`: the item checks again, and the coder gets `max_gate_fixes` more tries |
| The project's environment check failed (`environment_check_failed`), and the coder used its `max_fixes` tries or its handler doesn't support environment fixes | Read the check's log with `agent-loop log <issue>`. Fix the branch or the environment, then remove `needs-owner`: the check runs again on the branch's latest commit, and the coder gets `max_fixes` more tries |
| The same check also fails on `main` (`base_gate_failed`) | Fix `main` first, then remove `needs-owner` |
| A required check never reported (`time_limit` in `checking`) | Make sure every required check runs when a pull request is pushed, not only after an approval or in a merge queue, then remove `needs-owner` |
| The code host didn't show a pushed commit within the stage's time limit (`time_limit`, and the comment says that no handler ran) | Wait until the pull request shows the commit the comment names, for example after a GitHub incident, then remove `needs-owner`. A longer time limit doesn't help |
| A required check's job never got a runner (`gate_not_started`), so nothing was tested. The loop runs such a job again by itself, up to `max_gate_reruns` times (default 2), if the loop app may (see "Letting the loop rerun CI jobs" above) | Run the job again on GitHub (**Re-run jobs** on the linked run), then remove `needs-owner` |
| The change conflicts with `main`, or is behind it, and the base updates are used up (`base_update_limit`) | Merge `main` into the pull request's branch first, then remove `needs-owner`. Without the merge, the item comes straight back to you |
| The agent asked a question | Answer it in the issue, then remove `needs-owner` |
| A commit came from outside the loop | Check the commit. Removing `needs-owner` approves it |

To push to an item's branch yourself, do it while the item is stopped: while it has `needs-owner`, or after `agent-loop item pause <issue>`. Then remove the label or run `agent-loop item resume <issue>`, and your commits get a review of their own that uses no round. A push while the item is running is treated as the coder's.

You can also leave review comments on the pull request yourself. Each one blocks the merge until it's answered and the reviewer accepts the answer, or until you resolve it.

### Waits that aren't problems

- **Waiting for checks.** Before every review the item waits in `checking` until the required checks on its latest commit pass, with no agent running. A failed check goes back to the coder, who reads the failure from the build system (GitHub Actions through `gh`; another build system needs a connector, §7), fixes it and pushes; the review follows once the checks are green. This costs no review round. It needs `stages.address` on `contract = "1.1"` or later, which `agent-loop init` writes from 0.4.0; with `"1.0"` a failed check escalates with `gate_failed` at once. If the pull request conflicts with its base branch, GitHub may run no checks on it, so from the release after 0.5.0 the loop merges the base into the branch first (the coder resolves the conflicts), within `max_base_updates`, and then waits for the checks again.
- **The daily limit.** When `limits.daily_agent_runs` (default 20) is reached, items that need an agent run go to `waiting_limit` until the day boundary in your `timezone`, then continue on their own. If you raise `limits.daily_agent_runs` or `limits.daily_spend` past what the day has used and restart the server or reload the profile (see [Changing the profile](#changing-the-profile)), they continue at once. Lowering a limit never stops a stage that is already running.
- **Your AI provider's usage limit.** If a stage fails because the provider says its usage or rate limit is reached and when it resets, the run uses no retry. The item goes to `waiting_limit` with the reason `provider_limit`, and the board shows the scope and when the wait ends. The project starts no other run that uses the same scope until then, and you're notified once. At the reset the item carries on. `agent-loop item resume <issue>` ends that one item's wait early. If an item's waits add up to more than `limits.provider_wait` (default 7 days), it escalates with `provider_limit`.

Other controls: `agent-loop item pause|resume|abort <issue>`, `agent-loop project pause|resume <project>`, `agent-loop pause|resume` for the whole deployment, or the `paused` and `aborted` labels.

### Removing a project

To stop running a project, remove it with agent-loop rather than by editing `deployment.toml`:

```bash
agent-loop project remove <project>
```

It lists the project's running workflows (the project, its items, its mint and its plans), asks, stops them and removes `[projects.<project>]` from the deployment config. It doesn't touch the project's issues, pull requests or branches: items keep their labels and comments, and running `agent-loop init` in the repository again adopts them. Then restart `agent-loop server start` and every worker. `--yes` skips the question.

If you already removed the project from `deployment.toml` by hand, `server start` refuses to start while its workflows run and names the command to run, `agent-loop project remove <project>`, which then only stops them. A worker never runs another project's work: it refuses it and logs `Refused another project's activity`.

## 6a. Plan the next milestone (v0.2)

Instead of writing issues yourself, you can have an agent propose the next milestone from your specs and create the issues once you approve. This needs two things in `.agent-loop.toml`: `source_of_truth`, an ordered list of the spec files, and a `[stages.mint]` handler. From 0.3.0 the starter handler mints:

```toml
source_of_truth = ["specs/PRODUCT-SPEC.md", "specs/TECHNICAL-SPEC.md"]

[stages.mint]
command  = ["agent-loop-claude", "mint"]
contract = "1.1"
```

Without both settings the minter is off. A handler of your own works too (`specs/INTEGRATION-SPEC.md` §5.2). `agent-loop-claude mint` runs Claude Code on the plan branch: it reads the spec files in their order, your existing plans and the open issues, writes the next plan and commits it. Before it pushes, it checks the plan with the same task-list rules as `agent-loop plan validate`; if they fail, Claude gets one more pass to fix the listed problems, and a plan that is still invalid fails the run with nothing pushed. You can replace its prompt with `.agent-loop/prompts/mint.md` or a skill, as for the other stages (`handlers/README.md`).

```bash
agent-loop mint my-project
```

This starts the mint and returns. You can run it while other items are escalated. The minter reads the source of truth and your existing plans, then opens a pull request that adds `plans/<plan-key>/plan.md` and `tasks.yaml` (the task list) with the label `plan-proposal`. Only one mint or open proposal at a time: running `mint` again is refused with the reason. The board shows the mint and each open plan on the project's line.

Nothing is created until you act on the pull request:

- **Merge it** to approve. You must be the one who merges it. Materialise then creates one `ready` issue for each task, with its dependencies, and a tracking issue labelled `plan` that closes when all task issues are closed. It makes each issue once, even if the worker is killed halfway.
- **Close it** to reject the plan.
- **Edit the task list** before merging, if you like. It's validated again at the merge (`agent-loop plan validate plans/<plan-key>` checks it by hand).

If materialise can't proceed, the plan goes to `materialise_escalated`: the task list is invalid, someone other than an owner merged the proposal, or creating the issues kept failing. Nothing is created from an invalid list. You're notified. Merge a fix to the plan on the base branch and materialise restarts by itself, creating the issues once. Or give the plan up:

```bash
agent-loop plan abandon <plan-key>
```

This creates nothing, clears `needs-owner` from the proposal, records the abandon on it, and lets you mint again.

## 7. Make it yours

You don't have to do any of this. Each step is optional:

| Level | Change | How |
|---|---|---|
| 1. Your prompts | How the agents implement and review | Add `.agent-loop/prompts/implement.md` (or `review.md`, `address.md`) to your repository's default branch, or point a stage at a skill: `command = ["agent-loop-claude", "review", "--skill", "review-pr"]` |
| 1. Your limits | Rounds, WIP, daily runs, merge method | Edit `.agent-loop.toml` (`specs/INTEGRATION-SPEC.md` §13) |
| 1. Your model | The model, effort, fallback model or an appended system prompt, per stage | Add them after `--` in the stage's command: `command = ["agent-loop-claude", "implement", "--", "--model", "opus", "--effort", "high"]`. Only `--model`, `--fallback-model`, `--effort` and `--append-system-prompt` are allowed; `agent-loop project validate` reports any other as `stage_args_refused` (handlers/README.md "Agent flags") |
| 2. Your own agent | Any program, any language, any model | A command that reads `input.json` and writes `result.json` (`specs/INTEGRATION-SPEC.md` §3–§5). Run it in a container; see [Use your own handler](#use-your-own-handler) |
| 3. Another tracker | Jira, Linear, GitLab | A Go adapter in agent-loop that passes the conformance suite (`specs/INTEGRATION-SPEC.md` §8, §11) |

### Use your own handler

The default runner, `local`, runs a handler only inside Claude Code's sandbox, and the only handler that sandbox covers is `agent-loop-claude`. `agent-loop project validate` reports any other program as `handler_not_sandboxed`, and the worker refuses to run it. So give your own handler its own isolation:

```toml
[stages.review]
command  = ["my-reviewer"]
contract = "1.1"
runner   = "docker"
image    = "my-agents:1"
```

The command is looked up in the image; [Run stages in a container](#run-stages-in-a-container-v02) has the details. `runner = "local-unsandboxed"` runs it straight on your machine instead, with your full user access: it can read your files, reach any network address and open agent-loop's local API socket. `project validate` warns about that every time.

### Changing the profile

The server and the workers read `.agent-loop.toml` when they start; nothing watches the file. After you edit it:

- **Server settings** (WIP, priority, rounds, limits, intervals, time zone, each stage's time limit, attempts and capabilities, whether there is a mint stage, and whether the address stage's `contract` allows gate fixes) apply with a server restart, or without one:

  ```sh
  agent-loop project reload <project>
  ```

  The server reads the profile again and checks it as `agent-loop project validate` does. A profile with errors is refused: the errors are printed, the command exits 1, and the project keeps running with the settings it had. Otherwise it prints `Reloaded project/<project>` and the server settings it applied, or `No server setting changed.`

  To see what a reload would change first, add `--dry-run`: it checks the profile the same way and prints the server and worker settings that differ, and sends nothing.

  `agent-loop board` shows the config each project runs with on its project line, as `config <hash> applied <time>`: the hash changes when a restart or reload applies different settings, and the time is when it did.

- **Worker settings** (a stage's `command`, runner or image, markers, gates, egress, caches, identities, merge method and the others in `specs/TECHNICAL-SPEC.md` §13, "Takes effect" `worker`) apply when you restart the workers. `project reload` lists the ones that changed since the server started, so you know a restart is due.

An item, mint or plan that is already running keeps the settings it started with until it ends; new ones get the new settings. For example, an item in its third review round keeps `max_rounds = 3` after you raise it to 5.

Which review findings go back to the coder is a server setting too. While an item has rounds left (`max_rounds`), every unresolved finding at or above `address_threshold` (default 1, so every finding) gets an address run. Findings only below it merge, and the loop files them as one `follow-up` issue. Once the rounds are used up, a finding at or above `blocking_threshold` (default 4) escalates and the others merge with a follow-up. Set `address_threshold` equal to `blocking_threshold` for the behaviour before v0.5.0, when only blocking findings went back to the coder.

### Run stages in a container (v0.2)

With `runner = "docker"`, a stage runs in a container instead of the local sandbox. The worker
that runs it needs Docker: it adds the `docker` capability when the daemon answers, and only such a
worker polls the stage's queue, so a docker stage waits like any other stage that needs a
capability if no worker has it. The stage's command is looked up in the image, not on your machine.

agent-loop publishes a base image for each release, `ghcr.io/mayusuk/agent-loop-base:<version>`
(for example `0.5.0`), for linux/amd64 and linux/arm64, after that release's workflow succeeds.
It has git, the GitHub CLI `gh`, Node 22, Claude Code and `agent-loop-claude`, and runs as the
non-root user `agent` in `/workspace`. It holds no credentials: agent-loop hands a run its
credentials when it starts the container. `agent-loop-claude` is there so the default stage
commands work; your stages can run your own command instead.

Your project extends it with its own toolchain. Add a Dockerfile, for example
`.agent-loop/Dockerfile`. This one copies a current Go toolchain from the official Go image
rather than installing Debian's older `golang-go`:

```dockerfile
FROM ghcr.io/mayusuk/agent-loop-base:0.5.0
COPY --from=golang:1.25-bookworm /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
USER agent
```

The base images up to 0.5.0 don't have the label that `project validate` has looked for since the
release after it, so an image built on one of them gives the error `environment_base` (below), and
its runs fail with `image <ref> doesn't extend the agent-loop base image`. From that release on, use
the base image of the version you run.

For other tools, switch to `USER root` for `apt-get install`, then back. End it with
`USER agent`, and don't put tokens or keys in it. Build it where the worker runs
(`docker build -t widgets-agent:1 -f .agent-loop/Dockerfile .`) or push it to a registry the
worker can pull from, then name it on each docker stage:

```toml
[stages.implement]
command  = ["agent-loop-claude", "implement"]
contract = "1.1"
runner   = "docker"
image    = "widgets-agent:1"
```

`agent-loop project validate` rejects a docker stage with neither an `image` nor the project's
`[environment]` (below) as `environment_missing`, and an `image` on a stage that doesn't use `runner = "docker"`. It also checks Docker on the host, asking the daemon once per
run however many stages use docker:

- `docker_unreachable` (error): the Docker daemon doesn't answer. Start Docker, or run the stage
  on a host where it is available.
- `image_not_local` (warning): the stage's image isn't in the local store, so the first run pulls
  it. Run `docker pull <image>` to fetch it ahead of time.
- `environment_base` (error): the stage's image is on this host and has no `dev.agent-loop.base`
  label, so it doesn't extend an agent-loop base image that carries one. The base images up to
  0.5.0 don't. Rebuild yours on the base image released with the agent-loop version you run. Until
  then `project reload` is refused as well, as it is for any error here, but the project's runs go
  on working.

**Let agent-loop build the image (not finished yet).** From the release after 0.5.0 a profile can name
the project's Dockerfile, and the command that checks the environment:

```toml
[environment]
dockerfile = ".agent-loop/Dockerfile"   # a path in the repository
context    = "."                        # default: the Dockerfile's directory
check      = ["go", "test", "./..."]    # run from the repository root, with no shell
max_fixes  = 2                          # 1 to 10, default 2
```

A docker stage without an `image` then runs in this environment. The worker builds it from the commit
the run works on, as `agent-loop-env/<project>:<hash>`, where the hash covers the Dockerfile and the
context's files after `.dockerignore`. So the same files are built once on a host, and a branch that
changes them gets an image of its own.

After every implement and address run that finishes, the item goes to `verifying`: the worker builds
the environment from the pushed commit and runs `check` in it, in a container with no credentials. The
pull request opens, or the replies are posted, only once it passes. When the build or the check fails,
the coder gets its log and exit code and fixes it, up to `max_fixes` times. That needs a stage with
`contract = "1.2"`; with a lower one the first failure comes to you. The check runs on a worker with
the stage's capabilities and `docker`, within the stage's time limit, and uses no agent run.

- A mint, and a commit that has no such Dockerfile, use the environment of the base branch.
- A build that fails fails the run with `the project environment didn't build: <reason>`, and the
  build's output is in the run log. The build counts against the stage's time limit.
- **Build steps can reach any host**, not only the egress allowlist's, and can use any image that is
  already on the worker's host. A build gets no secret, no token and no registry login, so it can't
  pull a private image. If you need one, build the image yourself and name it in `image`.
- Before a review in a project with `[environment]`, agent-loop checks who pushed the change's
  commits, as it does before an address run, because it builds from them. It does the same before an
  implement run whose branch already has commits, and before every environment check.
  An untrusted commit escalates the item, and nothing is built from it until you resume the item,
  which approves it.
- `.dockerignore` can have at most 1,000 patterns and 256 KiB.
- agent-loop never deletes these images. To build one again, for example to get newer packages,
  remove it with `docker image rm`.

The Dockerfile's final stage must be built on the agent-loop base image, pinned to a version
(`ghcr.io/mayusuk/agent-loop-base:<X.Y.Z>`), a digest, or both. Earlier stages may use any image.
The final `FROM` may name an earlier stage that ends at the base image, and may use an `ARG` that
is declared once, before the first `FROM`, with a plain default. A few forms that Docker versions
read differently are refused, such as `# syntax=` with anything but `docker/dockerfile` 1.4 or later.
When a line further down starts with `FROM`, an instruction with `<<` must be a plain here-document:
`<<EOF`, `<<'EOF'` or `<<"EOF"`, with no other quotes, `$` or backslashes in the instruction. The
here-document's own text can be anything, so a command such as `echo $((1 << 3))` can go there. Also
refused are control characters, and no-break or other Unicode spaces where they could change how a
line is read. `agent-loop project check-environment [<dir>]` checks the rule from
the repository's files alone. It needs no Docker, network or secrets, so you can run it in your CI.
It exits 1 and names the line when the rule is broken. `project validate` checks it too, with these errors:

- `environment_base`: the Dockerfile breaks the rule, on the line it names.
- `dockerfile_missing`: the Dockerfile or the context isn't in the repository, or is reached
  through a symbolic link.
- `docker_unreachable`, `docker_too_old`: an environment needs Docker Engine 23.0 or later on the
  host, whatever runner the stages use.

What a docker run needs and refuses:

- The image must have `sh` and `node` on its `PATH` (the base image does). agent-loop runs its
  own entry script and egress proxy in it, so the image's `ENTRYPOINT` and `CMD` are ignored.
- The worker must not run as root: a docker run as uid 0 is refused.
- An `env`, pass-on or cache value that contains a newline is refused; the local runner
  accepts it.
- The run fails if its egress proxy doesn't start within 15 seconds. The handler exits with
  code 125 ("the run's credential helper or egress tunnel didn't start") if git's credential
  helper or the egress tunnel isn't ready within 30 seconds.
- The handler's container has no network (`--network none`): no route anywhere, no DNS, and
  nothing on your machine or in Docker Desktop's VM is reachable from it. Its only way out
  is `HTTPS_PROXY` / `HTTP_PROXY` (`http://127.0.0.1:3128`), a tunnel to the run's egress
  proxy, which lets through only the allowlist's hosts. git, npm and Claude Code use these
  variables; a tool that ignores them has no network. Any Docker version works.
- A host whose name resolves to a loopback, private or link-local address is refused, so a
  server on your own network can't be used from a docker stage. Pulling a missing image
  counts against the stage's time limit.
- If the worker crashes mid-run, its containers stay behind. Each is labelled with the run
  (`dev.agent-loop.run`), the worker's name (`dev.agent-loop.worker`) and the ID of the worker
  process (`dev.agent-loop.instance`). A running worker process holds a lock on a file named
  after its ID in `~/.local/state/agent-loop/instances` (or under `$XDG_STATE_HOME`). When a
  worker starts, and every 5 minutes, it removes the containers of its own name whose process
  is gone, and those of its own process whose run isn't running. Two workers may share a name:
  each sweeps only what a dead process left, never the other's live containers. The temporary
  directories of a dead process (`al-build-<ID>-*` and `al-io-<ID>-*`) go in the same sweep.

For maintainers: GHCR creates a package private on its first publish. After the first release
that publishes the base image, the repository owner makes `agent-loop-base` public once (the
package's settings on GitHub, "Change visibility"); until then the `FROM` line above fails to pull
without registry credentials. The workflow doesn't change visibility. A fork that publishes its
own image does the same.

### Give a stage its agent's API key or subscription token

A handler needs its agent's own credential, for example `ANTHROPIC_API_KEY` for
`agent-loop-claude`. A docker container has no access to your logged-in `claude`, and a run in
GitHub Actions has none either. Store the key in agent-loop's secrets backend (the Keychain or the
env file), then list the variable on each stage that needs it:

```sh
pbpaste | agent-loop secrets set ANTHROPIC_API_KEY   # the value is read from stdin, never echoed
```

```toml
[stages.implement]
command       = ["agent-loop-claude", "implement"]
contract      = "1.1"
agent_secrets = ["ANTHROPIC_API_KEY"]
```

Typed at a terminal, `secrets set` hides what you type. It refuses an empty value. The value is
stored under the variable's lower-case name (`anthropic_api_key`).

With a Claude subscription (Pro or Max) and no API account, run `claude setup-token`, log in in
the browser, and store the token it prints as `CLAUDE_CODE_OAUTH_TOKEN` instead
(`agent-loop secrets set CLAUDE_CODE_OAUTH_TOKEN`, stored as `claude_code_oauth_token`). List
`agent_secrets = ["CLAUDE_CODE_OAUTH_TOKEN"]` on the stage. Claude Code reads that variable, so it
works under the local and Docker runners. A name must be upper case
(`^[A-Z][A-Z0-9_]*$`), listed once, and not one agent-loop sets itself (`GH_TOKEN`, `HOME`,
`PATH`, `TMPDIR`, `AGENT_LOOP_*`, the proxy and cache variables). `stages.merge` takes none.

The worker reads the value when the run starts and hands it to the handler the way it hands over
the GitHub token: in a docker run through a file copied in from stdin, never in the container's
environment (`docker inspect` doesn't show it) or the worker's own. It is masked in the run's log.
`agent-loop project validate` and `agent-loop init --check` report a missing or empty secret by
its name (`agent_secret_missing`), never its value. This works with both the local and the docker
runner.

### Let the coder read another build system

When a required gate fails before a review, agent-loop sends the change back to the coder to fix
(an address run in `gate_failed` mode, with `stages.address` on `contract = "1.1"` or later). The coder
gets each failed gate's name, result, link, build system and run reference (for a check run,
GitHub's ID for it), but never its log: it reads the log itself. GitHub Actions needs nothing more, since the run's read-only `GH_TOKEN`
and the GitHub domains already let it run `gh run view --job <run_ref> --log-failed`.

For another build system, add a connector to `.agent-loop.toml`: the build system names it
serves, as GitHub reports them for the gate (an app's name, such as `buildkite`, or
`status:<context>` for a commit status), a read-only credential, the domains to reach and a
one-line hint for the coder:

```toml
[connectors.buildkite]
build_systems = ["buildkite"]
agent_secrets = ["BUILDKITE_API_TOKEN"]   # store it with: agent-loop secrets set BUILDKITE_API_TOKEN
egress        = ["api.buildkite.com"]
hint          = "Read the failed job's log from the gate's link through api.buildkite.com, with $BUILDKITE_API_TOKEN"
```

Only a `gate_failed` run whose failed gates come from that build system gets the secret, the
domains and the hint; every other run gets none of them. Give it a token that can only read:
a connector never needs to re-run or cancel a build. `build_systems` can't name
`github-actions` (the built-in connector), and a build system belongs to one connector only.
Secret names follow the rules for `agent_secrets` above, and `egress` takes domains like
`egress.allow`, but no loopback or local host. A failed gate from a build system with no
connector still goes to the coder with its link; if it can't read the failure there, it hands
the item back to you (`needs_owner`).

## 8. Upgrading

You can upgrade with items in flight: each release takes over the work that the release before it
left running. **Upgrade through each minor release** in turn (0.4.x to 0.5.0, then 0.5.x to
0.6.0). An upgrade that skips a release isn't supported, because a release only takes over the
work of the one before it. Read the release's section of `CHANGELOG.md` first.

1. Stop `agent-loop server start` and every worker (Ctrl-C in their terminals).
2. Upgrade both programs, and on macOS sign the new build (see "Keychain trust" in §2):

   ```bash
   brew upgrade mayusuk/tap/agent-loop mayusuk/tap/agent-loop-claude
   agent-loop sign
   agent-loop version
   ```

3. Start the server, then the workers, as in §5. Restarting also applies any profile edits (see
   "Changing the profile" in §7).

Each item, mint and plan stays on the version that started it until something moves it. When the
server starts on a new version (from 0.5.0), it checks every one that an earlier version left
running, by replaying its recorded progress on the new code, and moves those that replay to the
new version. It prints each move, and `agent-loop log <issue>` records it:

```text
moved item/my-project/42 from 0.4.0 to 0.5.0
```

One the new version can't take over stays on its old version. The server prints it on every start,
with the step that didn't replay and what to do, and notifies you once:

```text
can't move item/my-project/42 from build 0.4.0 to 0.5.0: its history doesn't replay on 0.5.0: <event>. Run an agent-loop 0.4.0 worker until it ends, or abort it (agent-loop item abort 42).
```

Such an item waits on the board as `build 0.4.0`, in place of any other wait, because only a
worker of that version can run it. Either run a worker of the old version until the item ends
(the server and the other items keep running on the new one), or abort it with
`agent-loop item abort <issue>`. A mint or plan can't be aborted: run the old worker until it ends.
To list everything waiting for a version no healthy worker runs, without the server:

```bash
agent-loop host check   # exits 1 while anything waits for an old build
```

A worker from before 0.5.0 doesn't record its version, so while one runs, the board shows no
`build` waits.

Running a second `server start` moves nothing twice and notifies nothing again.

### Going back to 0.5.0

Going back isn't tested, so do it only if you must. A release after 0.5.0 adds two things that 0.5.0
doesn't accept:

1. Stop the server and every worker.
2. Remove `max_gate_reruns` from `.agent-loop.toml` if you set it. 0.5.0 refuses a profile with a key
   it doesn't know.
3. If you gave the loop app the Actions permission ("Letting the loop rerun CI jobs" in §3), set it
   back to **No access**. Otherwise 0.5.0's `agent-loop project validate` reports it as an error. The
   loop itself still runs.
4. Install 0.5.0 of both programs from the GitHub release `v0.5.0`, and on macOS run
   `agent-loop sign`. Then start the server and the workers.

0.5.0 checks the items the newer version left running in the same way as an upgrade does. One it
can't take over waits as `build <newer version>` until a worker of that version runs it or you abort it.

## 9. Troubleshooting

| Symptom | Check |
|---|---|
| Nothing gets picked | Run `agent-loop run --dry-run <project>`: it gives the rule that excludes each issue |
| `init` stops at rulesets | The repository's plan doesn't support rulesets on private repositories. agent-loop needs them to keep outside commits off the agent branches |
| You get a `tracker_events_missed` notification | The server was away so long that GitHub no longer lists every issue change since its last poll. The loop read the running items again, so closed and assigned issues are handled. Any label change you made on a running issue in that time was missed: pause, resume, abort, release (`in-progress` or `aborted` removed), escalate (`needs-owner` added) and unblock (`blocked` removed). Check `agent-loop board`, and make the change again: undo it and repeat it on the issue, or use `agent-loop item pause\|resume\|abort <issue>`. Assigning the issue to a person also releases it |
| A stage keeps failing | `agent-loop log <issue>` shows each run's log and result |
| `project validate` reports `handler_not_sandboxed` | The stage uses your own handler with the default `local` runner. Run it in a container ("Use your own handler" in §7) |
| `project validate` reports `required_checks_missing` | Your default branch has no required checks. List them at the top of `.agent-loop.toml` (`gates = ["test"]`) and run `agent-loop init`, which offers to create a ruleset for them, or add them yourself in a new ruleset (or in classic branch protection) with "Require branches to be up to date before merging" on. Don't add them to `agent-loop: base branch`: the loop app bypasses that ruleset, so its merges would skip them |
| `project validate` reports `gate_unknown` | No check with that name has run on your default branch's latest commit or on the 5 most recently updated pull requests. Check the spelling against the checks a pull request shows. If the name is wrong, correct it in `gates` and also in the ruleset that requires it, such as `agent-loop: required checks`. If the check just hasn't run yet, the warning goes away once it has |
| `project validate` reports `required_check_not_in_gates` or `gate_not_required` | The checks GitHub requires and your profile's `gates` differ. The loop doesn't wait for a required check that isn't in `gates`, and GitHub refuses the merge until it passes. A gate that isn't required holds only the loop, not GitHub. Usually, make the two lists the same: edit `gates` in `.agent-loop.toml`, or the ruleset under Settings → Rules on GitHub. Don't add a check to `gates` if it runs only later, such as after an approval: every item would wait for it until the time limit. If only the loop should wait for a gate, ignore `gate_not_required` |
| Every agent run fails on Linux | Claude Code's sandbox can't start. Install `bubblewrap` and `socat` (§1), and read the run's log, which `agent-loop log <issue>` names |
| Stuck in `checking` or `merging` | A required check hasn't reported on the head commit. `agent-loop board` shows the item waiting on `required gate pending`; the pull request's checks show which one |
| Every change escalates as untrusted, or `project validate` reports `ruleset_bypass_unverified` | A ruleset changed since your login last read its bypass list, which the loop app can't see. Run `agent-loop project validate --owner-login <project>` (or `agent-loop init`) to check and record it, then resume the escalated issues |
| macOS asks for your password to let agent-loop use a key, or `server start` says the Keychain items trust a different build | The build isn't signed, or the items trust an older one. Run `agent-loop sign`, then `agent-loop init` (see "Keychain trust" in §2) |
| `server start` says workflows of projects that aren't registered are still running | A project was removed from `deployment.toml` while its work was running. Run the `agent-loop project remove <project>` it names, then start the server again (§6, "Removing a project") |
| An item, mint or plan waits with `build <id>` on the board, or `server start` says it can't move a workflow | It is pinned to an older version that no worker runs, and the new version can't take it over. Run a worker of that version until it ends, or, for an item, abort it; a mint or plan can't be aborted (§8, "Upgrading") |
| Something drifted (labels, apps, ruleset) | `agent-loop init --check` reports it, and `agent-loop init` repairs it |
