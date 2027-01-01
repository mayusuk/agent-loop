# Getting started with agent-loop

> This guide is for agent-loop 0.7.0, which runs your GitHub projects on your Mac or Linux machine, with one or more workers. Labels such as "v0.2" and "v0.3" below are product milestones (`specs/PRODUCT-SPEC.md` §12), not release numbers. The guide follows the onboarding in `specs/INTEGRATION-SPEC.md` §12. `agent-loop help` lists every command, and `agent-loop <command> --help` shows the flags of each command that takes any.

agent-loop runs your project's development loop with coding agents. It picks issues labelled `ready`, has one agent implement them, waits for your checks to pass, has another agent review the change, answers the review, and merges once nothing blocks it. When it needs you, it stops and asks.

This guide takes a GitHub repository to its first merged pull request in about 30 minutes, without writing any code.

## Contents

- [1. What you need](#1-what-you-need)
- [2. Install](#2-install)
- [3. Set up your project](#3-set-up-your-project)
- [4. See what it would do](#4-see-what-it-would-do)
- [5. Start the loop](#5-start-the-loop)
  - [Several workers](#several-workers)
  - [Several projects](#several-projects)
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
- Docker, to run Temporal, the workflow engine agent-loop uses. Any version works, unless your project describes [its own container environment](#run-stages-in-a-container-v02): that needs Docker Engine 23.0 or later.
- The [Claude Code](https://docs.anthropic.com/claude-code) CLI, version 2.1.126 or later, logged in (`claude` works in your terminal). This is only needed for the starter handlers.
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
- **If your keychain is locked** (for example, after a restart with no one logged in), `server start` and `worker` stop with "the keychain is locked". Unlock it with `security unlock-keychain` or by logging in, then start them again. While they run, a locked keychain only keeps a new or skipped project from loading: the workers try again within 5 minutes, and `agent-loop project reload <project>` has the server try again. `agent-loop init` lets macOS ask you to unlock it.

If you'd rather not use the Keychain, set `backend = "envfile"` under `[secrets]` in the deployment config. The keys then go into `~/.config/agent-loop/secrets.env`, which is also the default on Linux.

## 3. Set up your project

In your repository, run:

```bash
cd ~/code/my-project
agent-loop init
```

`init` asks before each change. Here's what it does:

1. **Detect**: checks that you're an admin on the repository, that it supports rulesets, and that no other project uses it.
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

### Add another project

One server and one worker can run several projects, each in its own repository. Leave them running, and do the same
in the other repository:

```bash
cd ~/code/my-other-project
agent-loop init
```

The steps are the ones above, and this project gets three GitHub Apps of its own. When the server is running, `init`
ends with one more question: whether the server should load the project now. Answer `y`, and it prints:

```text
Loaded my-other-project and started project/my-other-project. Running workers load it on their next heartbeat, within 15 seconds.
```

Nothing restarts, and the first project's runs go on. Commit the profile, and check what the loop would do:

```bash
git add .agent-loop.toml && git commit -m "Add agent-loop profile" && git push
agent-loop run --dry-run my-other-project
```

Then label an issue `ready` and `feature` (or `bug`) there, as in [step 5](#5-start-the-loop), and watch it:

```bash
agent-loop board my-other-project   # without a name, the board shows every project
```

[Several projects](#several-projects) in §5 says what the projects share, and what one project's agents can read of
another's.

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

This changes nothing, and doesn't need the server running. It lists the issues the loop would pick and in what order, why it would skip the others, the workflows it would start and what it would write to GitHub. With the server running it also shows the claimed items' next actions and the WIP and daily limits; without it, it assumes no limit applies. It also lists the issues the loop claimed that have no run, which the server takes up again.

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

You can start more workers, each with its own `--name` (default: the machine's host name) and `--capabilities`. A worker with a name that a healthy worker already uses, with other capabilities, is refused. The board's hosts section lists each worker, its capabilities and whether it's healthy (it has recorded itself within the last minute). In v0.2 every worker must run on the same machine as the server. Workers on other machines come with the remote server in v0.3. Each worker runs every registered project that it can load, so you don't need one per project.

A stage runs only on a worker whose capabilities include all the stage's. By default a stage needs `agent`. To make a stage need more, list the capabilities in the profile, for example a review that needs a tool only one machine has:

```toml
[stages.review]
command      = ["agent-loop-claude", "review"]
contract     = "1.2"   # "1.1" with 0.5.0 and older
capabilities = ["x", "agent"]
```

Then start one worker with `--capabilities agent` and another with `--capabilities agent,x`. The review runs only on the second one, and the other stages run on either. While no healthy worker has `x`, the review waits, the item stays in `in_review`, and `agent-loop board` shows `capable_host agent,x` as the reason. It doesn't time out or use a retry. Start a worker with `x` and it runs at once. A worker adds `docker` to its capabilities itself when the Docker daemon answers; `--capabilities docker` fails if it doesn't.

An item in progress keeps the capabilities it started with when you change a stage's. Restart the workers after such a change: they then also pick up the runs of those items, if they have the old capabilities, and `docker` too once a stage uses it. The runs use the runner the profile now gives the stage. When only some stages moved to Docker, a worker without `docker` can still take such an item's moved stage. From 0.7.0 it hands the run back before it starts anything, and the run waits for a worker with `docker`: the board shows `capable_host agent,docker` while there is none. This uses no attempt and no second run of the daily limit. Only a run that 0.6.0 had already queued still fails there. A worker you didn't restart stops taking the runs of such items and logs `the profile's stages changed since this worker started: restart it`.

Two limits keep many workers from running too much at once: `limits.agent_runs` in the profile (default 2) caps one project's agent runs at a time, and `[limits] agent_runs` in the deployment config (default 4) caps all projects together. A stage over either limit waits, and the board shows `waiting for an agent-run slot`. A stage that no worker takes within 5 minutes gives its place back, so it doesn't hold up the others while it waits for one.

### Several projects

One server and one worker can run several projects. Run `agent-loop init` in the other repository too ([Add another project](#add-another-project) in §3 shows every step). When the server is running, `init` ends by asking to have it load the project, and the workers load it within 15 seconds after that. Nothing needs a restart, and the other projects' runs go on. If you say no, or the server can't load the project, `init` prints the command that loads it later:

```bash
agent-loop project reload <project>
```

Use the same command after you add a `[projects.<project>]` entry to `deployment.toml` by hand.

Each project has its own profile, limits, GitHub tokens, agent secrets and queues, so a pause, a daily limit or a provider's usage limit in one leaves the others working. They share the `[limits] agent_runs` of the deployment config. An agent secret's name is one for the whole deployment, so give two projects' secrets different names if their values differ.

Two projects can't share a repository, as tracker or as code host, because they would fight over the same labels and branches. `init` stops before it changes anything when another project has the repository. `project reload` and `project validate` report `repository_shared`, and `server start` and `worker` stop and name both projects. A worker that is already running keeps its projects, and logs that it didn't load the second one. Change the repository in one of the profiles, or [remove one of the projects](#removing-a-project). If you moved a project that a worker is running, restart that worker too: until then it keeps the old repository.

Issues of two projects can have the same number. When a command could mean more than one, it changes nothing and names the projects. Say which one you mean with `--project`:

```bash
agent-loop item pause --project <project> 42
agent-loop log --project <project> 42
agent-loop plan abandon --project <project> <plan-key>
```

The board shows each project under its own line. A desktop notification has the title `agent-loop`, and its subtitle starts with the project's name.

The commands that an agent runs in Claude Code's sandbox can't read another project's clone, trees or run logs in agent-loop's work area. Your own Claude Code settings still apply in a run, with these effects on that rule:

- `sandbox.filesystem.allowRead` entries in your settings are ignored in a run, so they can't open another project's files.
- Claude's own file tools, such as Read, are refused another project's files too, even with a permission rule that allows `Read` everywhere.
- Commands that you both exclude from the sandbox (`sandbox.excludedCommands`) and allow, and your hooks and MCP servers, run outside the sandbox. If you allow the Skill tool, treat every command that you exclude as allowed.
- On Linux, don't let commands write agent-loop's work area (`~/.cache/agent-loop/workspaces`) in your settings, with `sandbox.filesystem.allowWrite` or `permissions.additionalDirectories`: they could then read all of it.
- If an administrator manages Claude Code on your machine, their managed settings replace the ones that agent-loop passes, and your `allowRead` entries can count again.

Your other files, such as a checkout in `~/code`, stay readable to every project's agents. So are the temporary directories of a run, which aren't in the work area: other projects' runs can read them while they exist.

All of this is for `agent-loop-claude`. agent-loop doesn't run a handler of your own with `runner = "local"`. In a container it sees only what is mounted, and with `local-unsandboxed` it can read everything that you can ([Use your own handler](#use-your-own-handler)).

**Your repository's own Claude Code files.** With `runner = "local"`, a run uses only these of them: CLAUDE.md, rules, agents, skills and commands, and from `.claude/settings.json` the `deny` and `ask` permission rules, the model and a few other settings (TECHNICAL-SPEC §7.2 lists them). These don't work in a local run:

- hooks, `env`, plugins and helper commands such as `apiKeyHelper` in the repository's settings
- the servers in its `.mcp.json`
- skills and commands that declare hooks, and links in `.claude` that lead out of the repository

The run log names what was left out. If your agents need one of these, put it in your own `~/.claude/settings.json`, where it runs with your access for every project, or use `runner = "docker"`, where the repository's hooks and MCP servers run in the container.

The server and each worker load every registered project. A project that one of them can't load, for example because its profile has an error or a key is missing, is skipped, and the others run. A worker says why:

```
agent-loop worker: project widgets not loaded: <reason>
```

The board shows the same reason on the project's line, as `not loaded on host <worker>: <reason>`, and `no healthy host has loaded the project` when no worker has it. That project's stages wait and use no retry. Fix the cause. Then run `agent-loop project reload <project>` if the server skipped the project too. The workers try a skipped project again by themselves: at once when its profile or `deployment.toml` changes, and otherwise every 5 minutes. When you start a server or worker that can load no project, it stops. One that loses its last project while it runs waits for a new one.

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

- **Waiting for checks.** Before every review the item waits in `checking` until the required checks on its latest commit pass, with no agent running. A failed check goes back to the coder, who reads the failure from the build system (GitHub Actions through `gh`; another build system needs a connector, §7), fixes it and pushes; the review follows once the checks are green. This costs no review round. It needs `stages.address` on `contract = "1.1"` or later, which `agent-loop init` writes from 0.4.0; with `"1.0"` a failed check escalates with `gate_failed` at once. If the pull request conflicts with its base branch, GitHub may run no checks on it, so from 0.6.0 the loop merges the base into the branch first (the coder resolves the conflicts), within `max_base_updates`, and then waits for the checks again.
- **The daily limit.** When `limits.daily_agent_runs` (default 20) is reached, items that need an agent run go to `waiting_limit` until the day boundary in your `timezone`, then continue on their own. If you raise `limits.daily_agent_runs` or `limits.daily_spend` past what the day has used and restart the server or reload the profile (see [Changing the profile](#changing-the-profile)), they continue at once. Lowering a limit never stops a stage that is already running.
- **Your AI provider's usage limit.** If a stage fails because the provider says its usage or rate limit is reached and when it resets, the run uses no retry. The item goes to `waiting_limit` with the reason `provider_limit`, and the board shows the scope and when the wait ends. The project starts no other run that uses the same scope until then, and you're notified once. At the reset the item carries on. `agent-loop item resume <issue>` ends that one item's wait early. If an item's waits add up to more than `limits.provider_wait` (default 7 days), it escalates with `provider_limit`.

Other controls: `agent-loop item pause|resume|abort <issue>`, `agent-loop project pause|resume <project>`, `agent-loop pause|resume` for the whole deployment, or the `paused` and `aborted` labels. After an upgrade, `agent-loop restart <workflow>` gets work going that the new version couldn't take over (§8).

### Removing a project

To stop running a project, remove it with agent-loop rather than by editing `deployment.toml`:

```bash
agent-loop project remove <project>
```

It lists the project's running workflows (the project, its items, its mint and its plans), asks, stops them and removes `[projects.<project>]` from the deployment config. It doesn't touch the project's issues, pull requests or branches: items keep their labels and comments. Then it has the running server drop the project, and the workers close it within 15 seconds: they stop polling for it and revoke its GitHub tokens. Nothing needs a restart, and the other projects' runs go on. `--yes` skips the question.

To run the project again, run `agent-loop init` in its repository again, with the same project name, and let it load the project (§5, "Several projects"). About 2 minutes after the server has loaded it, each issue the loop had in progress continues from its last finished stage, with a comment that says so. You don't change any label. An issue that was paused, aborted, blocked or waiting for you stays that way until you act on it, and one whose pull request you merged or closed meanwhile is finished or handed to you. If you closed the issue, assigned it to someone or removed `in-progress` meanwhile, the loop ends its claim and removes its labels. An open plan proposal, or a plan whose issues weren't all created yet, continues too. A `mint` that was running doesn't: run it again. The project itself starts unpaused. An issue that only has the label `in-progress`, without the loop's own claim comment, is left alone: give it `ready` instead.

A project that is running does the same for an issue whose own run failed or was stopped: it takes the issue up again at its next full check (every 10 minutes by default), with the same comment.

If the server answers but can't drop the project, the command says so and exits 1. Run `agent-loop project reload <project>` to try that part again.

If it says `the deployment wasn't told to free <project>'s agent-run slots`, Temporal stopped answering partway. The project's workflows are stopped, but the slots its runs held (`agent_runs` in `deployment.toml`) aren't free for your other projects yet. Run the same command again until it no longer says so. Do the same if 0.6.0 or older printed that line as a warning when you removed a project: the command then answers `nothing to remove` and exits 1, but it has told the deployment to free the slots, and says so.

If you already removed the project from `deployment.toml` by hand, the workers close it within 15 seconds and end its runs. `agent-loop project reload <project>` drops it from the running server and lists the workflows that still run. `server start` refuses to start while its workflows run and names the command to run, `agent-loop project remove <project>`, which then only stops them. A worker never runs another project's work: it refuses it and logs `Refused another project's activity`.

## 6a. Plan the next milestone (v0.2)

Instead of writing issues yourself, you can have an agent propose the next milestone from your specs and create the issues once you approve. This needs two things in `.agent-loop.toml`: `source_of_truth`, an ordered list of the spec files, and a `[stages.mint]` handler. From 0.3.0 the starter handler mints:

```toml
source_of_truth = ["specs/PRODUCT-SPEC.md", "specs/TECHNICAL-SPEC.md"]

[stages.mint]
command  = ["agent-loop-claude", "mint"]
contract = "1.2"   # "1.1" with 0.5.0 and older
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

`contract` is the version your handler was written for. If you type your own command in `agent-loop init`, it declares the latest version, `1.2`, and says so. Lower it in the profile if your handler was written for an older one, or it gets runs it doesn't know, such as `environment_failed`.

The command is looked up in the image; [Run stages in a container](#run-stages-in-a-container-v02) has the details. `runner = "local-unsandboxed"` runs it straight on your machine instead, with your full user access: it can read your files, reach any network address and open agent-loop's local API socket. `project validate` warns about that every time.

### Changing the profile

The server and the workers read `.agent-loop.toml` when they load the project, usually when they start; nothing watches the file of a project that runs. After you edit it:

- **Server settings** (WIP, priority, rounds, limits, intervals, time zone, each stage's time limit, attempts and capabilities, whether there is a mint stage, whether the address stage's `contract` allows gate fixes, whether the implement and address stages' `contract` allows environment fixes, whether the project has an `[environment]`, and its `max_fixes`) apply with a server restart, or without one:

  ```sh
  agent-loop project reload <project>
  ```

  The server reads the profile again and checks it as `agent-loop project validate` does. A profile with errors is refused: the errors are printed, the command exits 1, and the project keeps running with the settings it had. Otherwise it prints `Reloaded project/<project>` and the server settings it applied, or `No server setting changed.`

  To see what a reload would change first, add `--dry-run`: it checks the profile the same way and prints the server and worker settings that differ, and sends nothing.

  `agent-loop board` shows the config each project runs with on its project line, as `config <hash> applied <time>`: the hash changes when a restart or reload applies different settings, and the time is when it did.

- **Worker settings** (a stage's `command`, `contract`, runner or image, the environment's `dockerfile`, `context` and `check`, markers, gates, egress, caches, identities, merge method and the others in `specs/TECHNICAL-SPEC.md` §13, "Takes effect" `worker`) apply when you restart the workers. `project reload` lists the ones that changed since the server loaded the project, so you know a restart is due. It also names each worker that runs the project with older settings, until you restart it: `The worker on <worker> runs <project> with older settings: restart it.`

An item, mint or plan that is already running keeps the settings it started with until it ends; new ones get the new settings. For example, an item in its third review round keeps `max_rounds = 3` after you raise it to 5.

Which review findings go back to the coder is a server setting too. While an item has rounds left (`max_rounds`), every unresolved finding at or above `address_threshold` (default 1, so every finding) gets an address run. Findings only below it merge, and the loop files them as one `follow-up` issue. Once the rounds are used up, a finding at or above `blocking_threshold` (default 4) escalates and the others merge with a follow-up. Set `address_threshold` equal to `blocking_threshold` for the behaviour before v0.5.0, when only blocking findings went back to the coder.

### Run stages in a container (v0.2)

By default agents run on your machine, in Claude Code's sandbox. With `runner = "docker"` a stage runs in
a container instead, with the tools your project needs. You describe that container in one Dockerfile
in your repository, the project's **environment**. agent-loop builds it, and runs your project's checks
in it before it shows you a coder's work. This needs 0.6.0 or later.

#### Set up an environment

> **Items in progress go on after you move stages to Docker**, once you restart the workers: a worker with
> Docker takes their next runs, in the container. From 0.7.0 this also holds if you move only some stages and
> also run a worker without Docker: when that worker takes such an item's moved stage, it hands the run back,
> and the run waits for a worker with Docker.

**1. Check Docker** on the machine that runs the worker. An environment needs Docker Engine 23.0 or later:

```bash
docker version --format '{{.Server.Version}}'
```

**2. Write the Dockerfile**, for example `.agent-loop/Dockerfile`. This one adds tmux and Go. Leave out
what you don't need:

```dockerfile
# Use the version that `agent-loop version` prints. It must be later than 0.5.0.
FROM ghcr.io/mayusuk/agent-loop-base:0.7.0
USER root
RUN apt-get update && apt-get install -y --no-install-recommends tmux && rm -rf /var/lib/apt/lists/*
COPY --from=golang:1.25-bookworm /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
USER agent
```

The base image has git, the GitHub CLI `gh`, Node 22, Claude Code and `agent-loop-claude`. End with
`USER agent`, and never put a token or key in the file. Base images up to 0.5.0 don't work: a run refuses
them. `check-environment` and `project validate` can't tell, because for an environment they read only the
Dockerfile. Step 4 shows how to find out.

**3. Add the environment to `.agent-loop.toml`**, and change your stages to use it:

```toml
[environment]
dockerfile = ".agent-loop/Dockerfile"   # a path in the repository
check      = ["go", "test", "./..."]    # your project's checks, run from the repository root with no shell

[stages.implement]
command       = ["agent-loop-claude", "implement"]
contract      = "1.2"
runner        = "docker"
agent_secrets = ["ANTHROPIC_API_KEY"]

[stages.review]
command       = ["agent-loop-claude", "review"]
contract      = "1.2"
runner        = "docker"
agent_secrets = ["ANTHROPIC_API_KEY"]

[stages.address]
command       = ["agent-loop-claude", "address"]
contract      = "1.2"
runner        = "docker"
agent_secrets = ["ANTHROPIC_API_KEY"]
```

A container can't use the Claude login on your machine, so each stage needs a key or a subscription
token. [Store it once](#give-a-stage-its-agents-api-key-or-subscription-token).

**4. Check it**, in the repository. Building the image once yourself shows a mistake now and not in a run:

```bash
agent-loop project check-environment     # prints: .agent-loop/Dockerfile: extends ghcr.io/...
agent-loop project validate my-project
docker build -t my-project-env -f .agent-loop/Dockerfile .agent-loop
docker image inspect --format '{{index .Config.Labels "dev.agent-loop.base"}}' my-project-env
```

The last command must print a version. An empty line means that the base image is 0.5.0 or older, and every
run would be refused.

`check-environment` reads only the repository's files. It exits 1 and names the line when something is wrong.
It needs no Docker, network or secrets, so you can also
[run it in your CI](#check-the-dockerfile-in-your-ci).

**5. Merge both files into your default branch**, and pull it where the server and the worker run. Reload
the profile, then restart the workers:

```bash
agent-loop project reload my-project
```

The next issue runs in the environment. An item that was already running finishes without the environment
check, but its next runs use the container. The first build takes a few minutes. After that the image is used
again until the Dockerfile or its context changes.

The other two settings are optional:

| Setting | Default | Meaning |
|---|---|---|
| `context` | the Dockerfile's directory | The directory whose files the build can `COPY`. Use `"."` for the whole repository, with a `.dockerignore` (at most 1,000 patterns and 256 KiB): a change to any file in it means a new image |
| `max_fixes` | `2` | How often the coder may try to fix a failed environment check, 1 to 10 |

#### Check the Dockerfile in your CI

Agents can change the Dockerfile, so a CI step that checks its rules finds a mistake on the pull request. For
GitHub Actions on an `ubuntu-latest` runner, add this after the step that checks out the repository:

```yaml
- name: Check the agent-loop environment
  env:
    VERSION: X.Y.Z   # what `agent-loop version` prints; later than 0.5.0
  run: |
    cd "$RUNNER_TEMP"
    file="agent-loop_${VERSION}_linux_amd64.tar.gz"
    url="https://github.com/mayusuk/agent-loop/releases/download/v${VERSION}"
    curl -fsSLO "$url/$file"
    curl -fsSLO "$url/checksums.txt"
    grep " $file\$" checksums.txt | sha256sum --check -
    tar -xzf "$file" agent-loop
    ./agent-loop project check-environment "$GITHUB_WORKSPACE"
```

It doesn't build the image. Change `VERSION` when you upgrade agent-loop.

#### What the environment check does

Agents may install tools while they work, but the container is thrown away after the run. So whatever
the change needs has to be in the Dockerfile, and agent-loop proves it. When an implement or address run
finishes its work, the item goes to `verifying`. The worker builds the environment from the pushed commit and
runs `check` in a fresh container, with no agent, no credentials and the same network limits as a run.
This happens for every project with `[environment]`, even if its stages use the local runner, so it always
needs a worker with Docker. The check itself uses no agent run.

- **It passes** (exit code 0): the pull request opens, or the replies are posted, and the item goes on to
  `checking`.
- **The build or the check fails**: the coder gets the log and the exit code, and fixes the change,
  usually by adding a tool to the Dockerfile. Then the check runs again. You don't need to do anything:
  a comment on the issue says what failed and which fix it is. Each fix counts as an agent run in the daily limit, but
  not as a review round.
- **It still fails after `max_fixes` fixes**, or the stage's `contract` is below `"1.2"`: the item stops with
  `needs-owner` and the reason `environment_check_failed`. The comment says whether the build or the check
  command failed, and how. Read the log that `agent-loop log <issue>` names, push a fix to the issue's branch, or fix what is
  wrong outside it, and remove `needs-owner`. The check runs again, and the coder gets `max_fixes` more tries.

- **It gives no answer**, for example because Docker stopped: it runs again, up to 3 times, and then the item
  stops with `worker_lost`. If it reaches the stage's time limit, its build included, the item stops with
  `time_limit`. Neither starts a fix.

`agent-loop init` writes `contract = "1.2"` from 0.6.0. A profile you already have keeps its
version, so change it in `[stages.implement]` and `[stages.address]` to get the fixes.

The same check runs before a review when the pull request can have a commit of the coder that never passed it:

- A coder run pushed, and a limit, a pause, a crash or another failure cut it short. If you push on top of that
  commit, the check covers your commit too. Otherwise your own pushes aren't checked. If you rebase, squash or
  amend the coder's commit, the result counts as your own push, so the check doesn't run on it.
- You released the item, it was claimed again, and no review covers the pull request's latest commit. That
  includes a pull request you opened yourself.

If a commit on the branch came from someone else, nothing is built from it until you approve it (§6).

A stage whose image doesn't build fails with `the project environment didn't build: <reason>`, and the
build's output is in the run log. A mint, a run on a branch that has no such Dockerfile yet, and a fix of a
failed build use the environment of the default branch. The environment check never does: a branch without
the Dockerfile fails it.

#### Rules for the Dockerfile

The last stage must be built on the agent-loop base image, at a fixed version. Earlier stages may use any
public image. `project check-environment` and `project validate` report a broken rule as
`environment_base`, with the line:

| Refused | Do this |
|---|---|
| A last `FROM` with another image, `latest` or no version | Write `ghcr.io/mayusuk/agent-loop-base:<X.Y.Z>`, `@sha256:<digest>`, or both |
| A last `FROM` with a variable that has no plain default, is declared twice, or is set by Docker (such as `TARGETARCH`) | Write the version out, or declare one `ARG` with a plain default before the first `FROM` |
| A last `FROM` that names an earlier stage by its number, or by a name that two stages have | Give that stage its own name with `AS`, and use it. It must be built on the base image too |
| `# syntax=` with anything but `docker/dockerfile` with no tag, `latest`, `1`, or `1.4` and later | Remove the line |
| A file that starts with `#!`, `//` or `{` | Start with a comment or an instruction |
| `<<` in an instruction that isn't in the plain form, when a later line starts with `FROM` | See [Here-documents](#here-documents) below |
| `# escape=` after another directive such as `# check=`, or a backslash or backtick in a `FROM` of a file with ``# escape=` `` | Put `# escape=` first, or remove it |
| Text that isn't UTF-8, control characters except tab, and no-break or other unusual spaces where they could change how a line is read. In a `FROM`, anything but ASCII | Type the line again with plain characters |

##### Here-documents

This rule matters most in a file with several stages, because it applies to every `<<` that has a line
starting with `FROM` anywhere after it. Such an instruction must be a `RUN`, `COPY` or `ADD` with only:

- `<<EOF`, `<<'EOF'` or `<<"EOF"` (or `<<-`), with a space before and after. The name can have letters, digits and `_`.
- words of letters, digits and `_ . / : = , @ % + - & | ; >`.

**Every other character is refused** beside the `<<`: `~`, `$`, quotes, backslashes, `*`, `?`, `!`, `#`, `<`,
brackets, braces, parentheses and anything that isn't ASCII. So these are refused in an earlier stage, though
Docker accepts them:

```text
RUN cat > ~/.npmrc <<EOF
COPY <<EOF ${D}/app.conf
COPY <<EOF "/etc/app.conf"
```

Write the path out (`COPY <<EOF /etc/app.conf`), or move the command into the here-document, whose own text can
be anything:

```dockerfile
RUN <<'EOF'
echo "prefix=$HOME/.npm" > ~/.npmrc
EOF
```

The search for `FROM` ignores case and looks inside here-documents too, so a Python line `from os import path`
counts. Docker also reads a shell shift with spaces, such as `$((1 << 3))`, as a here-document in any file. Write it
inside one as well.

Three more errors from `project validate`:

- `dockerfile_missing`: the Dockerfile or the context isn't in the repository, or is reached through a
  symbolic link. Fix the path, or put the real file there.
- `docker_unreachable`: Docker doesn't answer on this machine. Start it.
- `docker_too_old`: update Docker to Engine 23.0 or later.

#### What a build can reach

**Build steps are not limited by the network allowlist.** A `RUN` step can reach any host, your local network
included, while an agent's run and the environment check reach only the allowlist. Agents can edit the
Dockerfile, so keep this in mind:

- A build gets no secret, no token and no registry login. **A private image therefore doesn't work as a base**,
  in an earlier stage or in `COPY --from`, unless it is already on the machine. If you need one, build the
  image yourself (below).
- A build can use every image that is already on the machine, private ones included. If you keep private
  images there, use a separate Docker for agent-loop.
- A host that only the build needs, such as a package mirror, doesn't have to be in `egress.allow`. One that
  `check` needs does.

#### Keep the environment up to date

- **Base version:** agent-loop never edits your Dockerfile. When you upgrade agent-loop, change the version
  in `FROM` in a pull request of your own. Until then, runs keep the older Claude Code and
  `agent-loop-claude` of that image.
- **Newer packages**, for example for a security update: an image isn't built again while its files stay the
  same. Removing the image doesn't help, because Docker then takes the unchanged steps from its build cache,
  with the old packages. Put a date above the install step, after the `FROM` of the same stage, and change it
  in a pull request whenever you want newer packages. If several stages install packages, each needs its own:

  ```dockerfile
  ARG PACKAGES_FROM=2026-12-23
  RUN apt-get update && apt-get install -y --no-install-recommends tmux && rm -rf /var/lib/apt/lists/*
  ```

  A new value makes Docker run every `RUN` step below it again, on every machine. A changed comment doesn't.
  For a tool you copy from another image, such as Go, name a newer version of that image.
- **Disk space:** agent-loop never deletes old images. `docker image ls 'agent-loop-env/*'` lists them, and
  `docker image rm <image>` removes one.

#### Use an image you built yourself

Instead of `[environment]`, a docker stage can name a ready-made image. It must be built on the base image
as well, and it gets no environment check:

```toml
[stages.implement]
command       = ["agent-loop-claude", "implement"]
contract      = "1.2"
runner        = "docker"
image         = "widgets-agent:1"
agent_secrets = ["ANTHROPIC_API_KEY"]
```

Build it where the worker runs (`docker build -t widgets-agent:1 -f .agent-loop/Dockerfile .`), or push it to
a registry that the worker's Docker is logged in to. Any Docker version works for this. With both
`[environment]` and an `image`, the stage runs in its `image` and the check runs in the environment.

`project validate` can report:

- `environment_missing` (error): a docker stage has neither an `image` nor an `[environment]`.
- `environment_base` (error): the image isn't built on a base image later than 0.5.0. See
  [Upgrading from 0.5.0 with docker stages](#upgrading-from-050-with-docker-stages).
- `image_not_local` (warning): the first run pulls the image. Run `docker pull <image>` to do it now.

#### What a docker run needs and refuses

- The worker needs Docker. It adds the `docker` capability itself when Docker answers, and a docker stage
  waits until such a worker runs. The stage's command is looked up in the image, not on your machine.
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
  variables; a tool that ignores them has no network.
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
contract      = "1.2"   # "1.1" with 0.5.0 and older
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
left running. **Upgrade through each minor release** in turn (0.5.x to 0.6.0, then 0.6.x to
0.7.0). An upgrade that skips a release isn't supported, because a release only takes over the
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
moved item/my-project/42 from 0.6.0 to 0.7.0
```

One the new version can't take over stays on its old version and gets no further. This is rare. The
server prints it on every start, with the step that didn't replay and the command that gets it going, and
notifies you once. Above each message, the server can also print `ERROR Workflow panic` with a long stack trace.
The trace is harmless and the server goes on. The message below it is the one that counts:

```text
can't move item/my-project/42 from build 0.6.0 to 0.7.0: its history doesn't replay on 0.7.0: <event>. To continue the item from its last completed stage, run agent-loop restart item/my-project/42. To abort it, run agent-loop item abort --project my-project 42.
```

It also waits on the board as `build 0.6.0`, in place of any other wait. A worker of the old version
can't help, because only the server moves work forward. The server never restarts it by itself, because an
agent run in progress at that moment is lost and done again. With the server and a worker running, run the
command that the message names:

| What is stuck | Command | What happens |
|---|---|---|
| An item | `agent-loop restart item/my-project/42` | After about 2 minutes the issue continues from its last completed stage, on the pull request it has. Its review rounds and approvals are kept |
| An item you don't want any more | `agent-loop item abort --project my-project 42` | After about 2 minutes the issue gets the label `aborted`, as with any abort (§6) |
| A plan whose issues are being created | `agent-loop restart plan/my-project/<plan>` | After about 2 minutes it goes on. Issues it already created aren't created again |
| A mint | `agent-loop restart mint/my-project` | The mint ends. Wait 2 minutes, then run `agent-loop mint my-project` again. If the ended mint had already opened its plan pull request, `mint` names it: close that first |

An issue that was paused, aborted or waiting for you stays that way after the restart, even if you removed
its label while it was stuck. The loop's comment on it says which label to remove.

Nothing else of the project stops. `restart` refuses work that isn't stuck, and if it reports a failure,
run the same command again. It also starts a plan again whose run was stopped outside agent-loop (§9). To list everything that waits for another version, without the server:

```bash
agent-loop host check   # exits 1 while anything waits for another version
```

Running a second `server start` moves nothing twice and notifies nothing again.

### Upgrading from 0.6.0

Check these before step 1:

- **Claude Code.** Local stages need Claude Code 2.1.126 or later on every machine that runs a worker. Run `claude --version`.
  An older one isn't supported, and its runs can fail.
- **Your repository's own Claude Code files.** With `runner = "local"`, a run doesn't use the hooks, `env`, plugins
  and helper commands in the repository's `.claude/settings.json`, the servers in its `.mcp.json`, or its skills
  and commands that declare hooks. If your agents rely on one of these, move it first: "Your repository's own
  Claude Code files" in [Several projects](#several-projects) says where to.
- **Your own `allowRead` entries.** `sandbox.filesystem.allowRead` in your own Claude Code settings has no effect in a run.
- **Stages you moved to Docker.** A run that 0.6.0 had already queued for such a stage still fails on a worker without
  Docker. Let the items in progress finish first, or run only workers with Docker until they have.

Upgrade both programs together in step 2. A `Dockerfile` or image on base 0.6.0 keeps working.

**Work that 0.6.0 left queued goes on.** Runs that 0.6.0 had queued wait in queues that had no project in their
name. The 0.7.0 server notes at its first start which project they belong to, and that project's workers also take
those runs. Each worker says so:

```text
agent-loop worker: also polls core, for work that agent-loop 0.6.0 queued
agent-loop worker: also polls cap:agent, for work that agent-loop 0.6.0 queued
```

The lines stay for as long as you run 0.7.x, also when nothing is left there. **0.8.0 won't take that work.**
Before you upgrade to 0.8.0, run 0.7.x with workers that have every capability your stages need, until the items
that 0.6.0 started have ended.

After the upgrade you can [add another project](#add-another-project).

### Upgrading from 0.5.0 with docker stages

From 0.6.0, agent-loop refuses an image that isn't built on a labelled agent-loop base image, and the base
images up to 0.5.0 have no label. If a stage names an `image`, do this after step 2 above, before you
start the server and the workers again:

1. In your Dockerfile, change `FROM` to the base image of the version you now run. An image built on base 0.5.0
   or older can't be used again, so it has to be rebuilt.
2. Build the image under a new tag, and name that tag in each stage's `image`. Or let agent-loop build it:
   [set up an environment](#set-up-an-environment) and remove `image`.
3. Run `agent-loop project validate <project>` until it reports no `environment_base`. It checks the base
   version only of an `image` that is on this machine. For an environment, use the `docker image inspect`
   command in step 4 of [Set up an environment](#set-up-an-environment).

Until you do, every run in the old image fails with `image <ref> doesn't extend the agent-loop base image`,
and `project reload` refuses the profile.

### Going back to 0.6.0

Do this only if you must. 0.6.0 runs one project, and it can't take the work that 0.7.0 queued. With two projects
its server and worker refuse to start, and with work waiting its `server start` stops with
`proposed current version 'agent-loop:0.6.0' is missing active task queues`. So remove every project with 0.7.0
first, then set up one again with 0.6.0.

**Finish your plans first.** 0.6.0 doesn't know the plans that 0.7.0 worked on. So while 0.7.0 still runs, merge or
close each open plan proposal, and wait until `agent-loop board` no longer shows a plan on the project's line. A
plan in `materialise_escalated` needs your fix, or `agent-loop plan abandon <plan-key>` (§6a). Then:

1. With 0.7.0 still running, remove each project. Note the issues that are in progress first:

   ```bash
   agent-loop board
   agent-loop project remove my-project
   ```

2. Stop the server and every worker.
3. Install 0.6.0 of both programs from the GitHub release `v0.6.0`, and on macOS run `agent-loop sign`.
4. Set up one project again. `init` reuses its apps, labels and profile:

   ```bash
   cd ~/code/my-project
   agent-loop init
   ```

5. Start the server and the workers, as in §5. If the server still stops with `missing active task queues`, 0.7.0 had
   queued work less than about a minute before. Start it again.
6. 0.6.0 doesn't continue the items that were in progress by itself. On each of those issues, remove the label
   `in-progress` (and `needs-owner` or `paused`, if it has one) and add `ready`. The ones you leave stay stopped
   while you run 0.6.0.

A plan that you didn't finish on 0.7.0 does nothing on 0.6.0. If its issues weren't all created yet, the rest aren't
created. If you merge its proposal, no issues are created and nothing tells you. `agent-loop mint` isn't refused
either, and opens a second proposal. So leave the plan until you run 0.7.0 again. If its proposal is still open, you
can also close it and mint again on 0.6.0. 0.6.0 doesn't close the tracking issue of a plan from 0.7.0 either: close
it yourself when the plan's issues are done.

If your Dockerfile starts from `ghcr.io/mayusuk/agent-loop-base:0.7.0`, change it to `0.6.0`, so that it has the
`agent-loop-claude` of the version you run. When you upgrade to 0.7.0 again, do it with the same project: 0.7.0
keeps the project it noted at its first start, and takes only that one's work from 0.6.0. Then, with the server and a
worker of 0.7.0 running, remove the project and set it up once more:

```bash
cd ~/code/my-project
agent-loop project remove my-project
agent-loop init
```

About 2 minutes later the items and plans that you left continue, as under "Removing a project" in §6. A plan whose
proposal you merged on 0.6.0 gets its issues then. The upgrade alone doesn't continue the plans.

## 9. Troubleshooting

| Symptom | Check |
|---|---|
| Nothing gets picked | Run `agent-loop run --dry-run <project>`: it gives the rule that excludes each issue |
| `init` stops at rulesets | The repository's plan doesn't support rulesets on private repositories. agent-loop needs them to keep outside commits off the agent branches |
| You get a `tracker_events_missed` notification | The server was away so long that GitHub no longer lists every issue change since its last poll. The loop read the running items again, so closed and assigned issues are handled. Any label change you made on a running issue in that time was missed: pause, resume, abort, release (`in-progress` or `aborted` removed), escalate (`needs-owner` added) and unblock (`blocked` removed). Check `agent-loop board`, and make the change again: undo it and repeat it on the issue, or use `agent-loop item pause\|resume\|abort <issue>`. Assigning the issue to a person also releases it |
| `repository_shared`, or `server start` or `worker` says that two projects both use a repository | Two entries in `deployment.toml` name the same repository. Change it in one of the profiles, or run `agent-loop project remove <project>` for one of them (§5, "Several projects") |
| A stage keeps failing | `agent-loop log <issue>` shows each run's log and result |
| `project validate` reports `handler_not_sandboxed` | The stage uses your own handler with the default `local` runner. Run it in a container ("Use your own handler" in §7) |
| `project validate` reports `required_checks_missing` | Your default branch has no required checks. List them at the top of `.agent-loop.toml` (`gates = ["test"]`) and run `agent-loop init`, which offers to create a ruleset for them, or add them yourself in a new ruleset (or in classic branch protection) with "Require branches to be up to date before merging" on. Don't add them to `agent-loop: base branch`: the loop app bypasses that ruleset, so its merges would skip them |
| `project validate` reports `gate_unknown` | No check with that name has run on your default branch's latest commit or on the 5 most recently updated pull requests. Check the spelling against the checks a pull request shows. If the name is wrong, correct it in `gates` and also in the ruleset that requires it, such as `agent-loop: required checks`. If the check just hasn't run yet, the warning goes away once it has |
| `project validate` reports `required_check_not_in_gates` or `gate_not_required` | The checks GitHub requires and your profile's `gates` differ. The loop doesn't wait for a required check that isn't in `gates`, and GitHub refuses the merge until it passes. A gate that isn't required holds only the loop, not GitHub. Usually, make the two lists the same: edit `gates` in `.agent-loop.toml`, or the ruleset under Settings → Rules on GitHub. Don't add a check to `gates` if it runs only later, such as after an approval: every item would wait for it until the time limit. If only the loop should wait for a gate, ignore `gate_not_required` |
| Docker runs fail with `doesn't extend the agent-loop base image`, or `project validate` or `project reload` reports `environment_base` | The image or Dockerfile isn't built on a base image later than 0.5.0, or breaks a rule on the line it names (§7, "Rules for the Dockerfile"; §8, "Upgrading from 0.5.0 with docker stages") |
| Every agent run fails on Linux | Claude Code's sandbox can't start. Install `bubblewrap` and `socat` (§1), and read the run's log, which `agent-loop log <issue>` names |
| Stuck in `checking` or `merging` | A required check hasn't reported on the head commit. `agent-loop board` shows the item waiting on `required gate pending`; the pull request's checks show which one |
| Every change escalates as untrusted, or `project validate` reports `ruleset_bypass_unverified` | A ruleset changed since your login last read its bypass list, which the loop app can't see. Run `agent-loop project validate --owner-login <project>` (or `agent-loop init`) to check and record it, then resume the escalated issues |
| macOS asks for your password to let agent-loop use a key, or `server start` says the Keychain items trust a different build | The build isn't signed, or the items trust an older one. Run `agent-loop sign`, then `agent-loop init` (see "Keychain trust" in §2) |
| `server start` says workflows of projects that aren't registered are still running | A project was removed from `deployment.toml` while its work was running. Run the `agent-loop project remove <project>` it names, then start the server again (§6, "Removing a project") |
| An item, mint or plan waits with `build <id>` on the board, or `server start` says it can't move a workflow | It started on an older version, and the new version can't take it over. Run the command that `agent-loop host check` lists for it: `agent-loop restart <workflow>`, or for an item you don't want any more `agent-loop item abort <issue>` (§8, "Upgrading") |
| A plan's issues are no longer created, a merged fix changes nothing, or the tracking issue stays open after every task is closed, since its workflow was stopped with Temporal's own tools | Nothing starts a plan's run again by itself. Run `agent-loop restart plan/<project>/<plan>`. It says that the run had already ended, and the plan goes on after about 2 minutes |
| Something drifted (labels, apps, ruleset) | `agent-loop init --check` reports it, and `agent-loop init` repairs it |
