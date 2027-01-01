# Changelog

All notable changes to `agent-loop`. Versions follow semantic versioning; each release's git tag
is the version with a leading `v`. A release's GitHub notes are its section of this file.

## 0.7.0

One server and one set of workers run several projects, and you add or remove a project while they run (the
plan in `docs/plans/2026-12-29-release-0-7-0-several-projects-on-one.md`). It ships with `agent-loop-claude`
0.7.0, which speaks handler contract 1.2, as 0.6.0 does. No profile or deployment setting is new.

**Upgrade through each minor release** (0.6.x to 0.7.0): upgrades that skip a release aren't supported. The
steps are under "Upgrading from 0.6.0" in `docs/GETTING-STARTED.md` §8. Before you upgrade from 0.6.x:

- **Claude Code 2.1.126 or later** is needed on every machine that runs a worker with local stages. An
  older one isn't supported, and its runs can fail.
- **Check whether your agents rely on your repository's own Claude Code files.** With `runner = "local"`, a run
  doesn't use the hooks, `env`, plugins and helper commands (such as `apiKeyHelper`) in the repository's
  `.claude/settings.json`, the servers in its `.mcp.json`, or skills and commands that declare hooks.
  CLAUDE.md, rules, agents and the other skills and commands work. If your agents need one of these,
  put it in your own `~/.claude/settings.json`, or use `runner = "docker"`.
- **Upgrade both programs together.** The rules for what a local run reads and uses need both at 0.7.0.
- **Work that 0.6.0 left queued goes on.** The 0.7.0 server moves the items, mints and plans in progress to 0.7.0,
  and the workers also take the runs that 0.6.0 had queued. 0.8.0 won't take those, so let them finish on 0.7.x first.
- **Going back to 0.6.0** needs every project removed with 0.7.0 first, because 0.6.0 runs only one project and
  doesn't take the work that 0.7.0 queued. Finish your open plans first, because 0.6.0 doesn't continue them. The steps
  are in the guide's §8, "Going back to 0.6.0".

### Added

- **Several projects on one deployment** (#667, #666, #668): `server start` and `worker` load every project
  in `deployment.toml`. Each project has its own profile, limits, tokens, agent secrets and queues, and they
  share the deployment's `[limits] agent_runs`. A project that can't be loaded is skipped with its reason,
  on the board and in the worker's output, and the others run. The workers try it again when its profile
  or `deployment.toml` changes, and otherwise every 5 minutes.
- **Add and remove a project while everything runs** (#669): `agent-loop init` offers to have the running server
  load the project, and `agent-loop project reload <project>` loads one that the server doesn't run yet.
  The workers load it within 15 seconds. `agent-loop project remove <project>` has the server drop the project and the
  workers close it. None of this needs a restart.
- **Commands with several projects** (#670): two projects can have an issue with the same number. An item command, `log` or
  `plan abandon` that could mean more than one changes nothing and names the projects, and `--project` says
  which one you mean.
- **`repository_shared`** (#670): two projects can't use the same repository. `init`, `project validate`,
  `project reload`, `server start` and `worker` refuse it and name both projects.
- **`project reload` names the workers that run older settings** (#669), so you know which ones to restart.
- **`agent-loop restart <workflow>`** (#704) gets an item, mint or plan going that the new version couldn't take over
  after an upgrade. An item continues from its last completed stage and a plan from its saved state. A mint is
  ended, and you run `agent-loop mint` again. The command refuses work that isn't stuck. The server's message, the
  board and `host check` name the command to run. See "Upgrading" in the guide's §8.
- **`run --dry-run` lists the items that the loop would take up again** (#705), the ones it claimed that have no run, and
  counts them in the WIP.

### Changed

- **What a local run can read** (#689): the commands that an agent runs in Claude Code's sandbox can't read another project's
  clone, trees or run logs in agent-loop's work area, nor those of the same project's other runs. Claude's
  own file tools are refused them too. `sandbox.filesystem.allowRead` entries in your own Claude Code settings have no effect in a
  run. Your other files, such as a checkout in `~/code`, stay readable to every project's agents. The
  guide's "Several projects" (§5) lists the limits.
- **What a local run uses from the repository's own Claude Code files** (#689): see the upgrade notes above. The
  run log names what was left out.
- **After a docker run**, agent-loop puts the tree's git config back as it was before the run. A run that
  replaced `.git` itself fails (#689).
- **A stage that no worker takes within 5 minutes gives its agent-run slot back** (#677), so it doesn't hold up the
  others while it waits.
- **Setting a project up again after `project remove` continues its work** (#705): each issue the loop had in
  progress goes on from its last completed stage about 2 minutes after the server loads the project, with no label change. One that was
  paused, aborted, blocked or waiting for you stays so. Open plan proposals and unfinished plans continue too, but
  a mint that was running doesn't. The project's own pause isn't kept: it starts unpaused.
- **The board and `host check` show work that waits for another version whatever workers run** (#704), because no
  worker can help with it. `item pause`, `item resume`, `plan abandon` and `mint` are refused on such work, and name the
  command that helps.
- `server start` no longer stops when one project's keys or profile can't be read. It skips that project,
  and stops only when it can load none (#667).

### Fixed

- **The known issue of 0.6.0** (#650): a worker without Docker that takes a stage which moved to Docker hands the
  run back before it starts anything, and the run waits for a worker with Docker. This uses no attempt
  and no second run of the daily limit. A run that 0.6.0 had already queued still fails there.
- **Work that a new version can't take over is no longer stuck for good** (#704). The old advice, a worker of the old
  version or an abort, didn't work. `agent-loop restart` does, and `agent-loop item abort` now works on such an item.
- **An issue whose run is gone is taken up again** (#705), at the project's next full check (every 10 minutes by default)
  or when you set up a removed project again. Before, it kept `in-progress` and nothing ran.
- `server start` no longer exits 1 after an upgrade because waiting work has no worker yet (#680).
- `agent-loop project remove` can be repeated until the removed project's agent-run slots are free, and exits 1
  until then (#695). Before, they could stay taken for good.
- An error about a secret reference that isn't valid no longer quotes it (#683).

### Known issues

- **A gate fix that a limit stops can be counted wrongly towards `max_gate_fixes`** (#688). The item can come to
  you with `gate_failed` one try early.
- **After you pause and resume an item, the coder can get one try more** than `max_gate_fixes`, or `max_fixes` under
  `[environment]`, allows (#688, #719). It happens when a fix was still waiting to start when you paused.
- **`server start` can print a long stack trace above a `can't move ...` message** (#720), when it finds work that
  0.7.0 can't take over. The trace is harmless and the server goes on. The message below it counts: it names
  the command to run. See "Upgrading" in the guide's §8.

## 0.6.0

A project can describe the container its agents work in, its environment, and agent-loop checks each
change in it before the review (the plan in
`docs/plans/2026-12-20-per-project-container-environments.md`). CI jobs that never started, changes that
conflict with their base, and long server stops no longer leave work stuck. It ships with
`agent-loop-claude` 0.6.0, which speaks handler contract 1.2.

**Upgrade through each minor release** (0.5.x to 0.6.0): upgrades that skip a release aren't supported.
See "Upgrading" in `docs/GETTING-STARTED.md`. When you upgrade from 0.5.x:

- If a stage names a docker `image`, rebuild it on `ghcr.io/mayusuk/agent-loop-base:0.6.0` before you start
  the server and the workers. Every run in an image built on an older base is refused.
- To let the loop rerun CI jobs that never started, set Actions to Read and write on the loop app and accept
  the update on its installation.
- To get environment fixes in an existing profile, set `contract = "1.2"` on the implement and address stages.

**Known issue** (#650): if you move only some stages to Docker, a worker without Docker can still take such a
stage of an item that was already running, and the run fails. Let the items in progress finish first.

### Added

- **`[environment]` in the profile** (#515): `dockerfile`, `context`, `check` and `max_fixes` describe
  the container a project's agents work in. `project validate`
  reports `environment_base`, `environment_missing`, `dockerfile_missing` and `docker_too_old`, and
  the new `agent-loop project check-environment [<dir>]` checks, without Docker, that the
  Dockerfile's final stage is built on a pinned agent-loop base image.
- **agent-loop builds the environment's image** (#516): a stage with `runner = "docker"` and no `image`
  runs in the image of `[environment]`, built on the worker's host the first time a commit needs it and
  used again while the Dockerfile and the context's files stay the same. A build gets no secret, token
  or registry login, but its steps aren't held to the egress allowlist. A build that fails fails the
  run, with the build's output in the run log. Nothing is built from a commit that didn't pass the
  trust check: the item escalates instead, and your resume approves the commit.
- **The environment check and its fixes** (#518): in a project with `[environment]`, a finished implement
  or address run goes to the new state `verifying`. The worker builds the environment from the pushed
  commit and runs `check` in it, and only a pass opens the pull request or posts the replies. A failure
  goes back to the coder, up to `max_fixes` times, when the stage declares `contract = "1.2"`. Otherwise,
  and after the last try, the item escalates with `environment_check_failed`. An item that already runs
  finishes without the check. A commit that a coder run pushed before a limit, a pause, a crash or
  another failure cut it short is checked too, before it is reviewed (#640). A commit you push isn't,
  unless the branch still contains such a commit. When you release an item and it is claimed again, its
  pull request's latest commit is checked if no review covers it, also when you opened the pull request.
- **Handler contract 1.2** (#517): the input fields `environment` and `environment_check`, and the mode
  `environment_failed` for implement and address. Only a stage that declares `contract = "1.2"` gets
  them. `agent-loop-claude` speaks 1.2, and `agent-loop init` writes `"1.2"` for its stages (#519). An
  existing profile keeps its version, and 1.0 and 1.1 still work.
- **`max_gate_reruns`** (#581): how often the loop runs a never-started CI job again, for each gate on
  a head between owner resumes, 1 to 10, default 2.
- **`agent-loop init` offers to require your gates on GitHub** (#612): when the default branch has no
  required checks and the profile lists `gates`, it offers a separate ruleset, `agent-loop: required
  checks`, with those checks and "Require branches to be up to date before merging". Only repository
  admins bypass it, so it binds the loop's own merges. `init` creates it once, never changes its list
  of checks, and makes no offer for a branch that already has required checks. `--yes` accepts the
  offer, and `--check` counts it as a change to make.
- **`project validate` and `init` warn when `gates` and GitHub's required checks differ** (#612):
  `required_check_not_in_gates` names a check that GitHub requires and the loop doesn't wait for, so
  merges would be refused. `gate_not_required` names a gate missing from the ruleset `init` made.
- **`gate_unknown` also covers required gates** (#612): requiring a check no longer hides that it has
  never reported. A check that ran on one of the 5 most recently updated pull requests now counts as
  known, so a gate that runs only on pull requests isn't warned about.
- **The base image names its version** (#514): `ghcr.io/mayusuk/agent-loop-base` carries the label
  `dev.agent-loop.base=<version>`, and an image that extends it inherits the label.

### Changed

- `project validate` reports a docker stage's local `image` that has no `dev.agent-loop.base` label as
  the error `environment_base` (#515). Base images up to 0.5.0 have no label. Until you
  rebuild your image on the base image released with this version, `project reload` is refused too,
  so no setting of that project can be reloaded. The steps are in the guide's §8, "Upgrading from 0.5.0
  with docker stages" (#520).
- **`agent-loop init` names the contract it declares for a command you type** (#653): it declares the
  latest, 1.2, for every stage it writes, and now says so for your own handler. Lower it in the profile if the
  handler was written for an older one.
- **A docker run refuses an image without that label** (#516): the run fails before the handler starts,
  with `image <ref> doesn't extend the agent-loop base image`. An image that isn't on the host is pulled
  first, as before.

### Fixed

- **An item in progress no longer waits forever after its stages moved to Docker** (#639): it waited on
  the queue of its old capabilities, which no worker polled any more. A worker now polls such a queue
  too when it has the capabilities, plus `docker` once a stage uses it, and runs the stage under the
  runner the profile gives it now. Restart the workers after you change a stage's runner or capabilities,
  as before: until then a worker takes no run from such a queue, and logs why.
- **The reason for an environment fix that replied no longer says "nothing was pushed"** (#625, #633)
  when agent-loop itself finds it: the run may have pushed.
- **A project no longer stops when GitHub's events feed has moved past its last poll** (#550), for
  example after the server was stopped for a long time. The poll failed with `tracker cursor event ...
  is no longer in the events feed` and was retried forever. Now it starts from the feed's current end,
  reads the running items again for closes, assignments and closed blockers it missed, and notifies you
  with `tracker_events_missed`, since any label change you made on a running issue in that time
  (such as a pause, a release or an unblock) has to be made again. A project stuck this way recovers on upgrade.
- **A CI job that never got a runner is no longer treated as a failed check** (#581): the loop started a
  gate fix, the coder found nothing to fix, and the item waited for you. Now the loop asks GitHub to
  run the job again, with no agent run and no gate fix used, both in `checking` and in `merging`. When
  the reruns are used up or not allowed, or the run was cancelled, the item escalates with the new
  reason `gate_not_started` and a link to the job. Such a job on the base branch's tip no longer counts
  as failing there. When a push cancels the old head's run, the item follows the new head. A job that started and then failed or was cancelled is handled as before.
  **To allow reruns on an existing install**, set Actions to Read and write on the loop app and accept
  the update on its installation; until then `project validate` warns and such items escalate at once.
  No other token carries the permission, and handlers never get it. The code host port gets `RerunGate`
  and the gate state `not_started` (conformance case C28).
- **`project validate` gives a fix you can follow when the base branch has no required checks** (#542): it
  said to turn on "Require branches to be up to date before merging", which GitHub offers only inside
  required checks, and adding those to the ruleset `agent-loop: base branch` broke the next validate.
  The new warning `required_checks_missing` says to add the checks in a separate ruleset, and names
  your profile's gates. `up_to_date_not_required` is now only for a branch that has required checks.
  It is also given, and `init` offers to fix it, when the setting is on only in a rule with no checks.
- **The `base_update_limit` comment says what to do** (#539): merge the base branch into the change
  before you resume, or the item comes straight back.
- **A change that conflicts with its base no longer gets stuck in `checking`** (#539): GitHub runs no
  `pull_request` workflow on a pull request that conflicts with its base branch, so its required
  checks never reported, and the item waited for the merge stage's time limit and then for you. Now,
  when no check has failed and one has no result yet, the loop asks GitHub whether the pull request
  conflicts. If it does, the base is merged into the branch at once, with an address run in
  `base_update` mode to resolve the conflicts, and the item goes back to `checking` for the review it
  was waiting for. Each of these counts against `max_base_updates`; when they are used up, the item
  escalates with `base_update_limit`. A pull request that is only behind its base, with no conflict,
  behaves as before. Items already waiting in `checking` when you upgrade are picked up at their next poll. For items that
  0.5.0 had already escalated with `time_limit`, remove `needs-owner` after upgrading to resume them. The
  code host port gets `Conflicts` (conformance case C27).
- **A `base_update` review is told about every base merge since the last review** (#539): when the base
  was merged twice, or a gate fix followed the merge, `resolved_paths` listed only the paths of the
  reviewed commit's own merge.
- **The release gate says when it can't read a kept handler run's `result.json` or `run.log`** (#595).
- **A corrupt `hosts.build_id` in the projection database no longer breaks a worker's heartbeats, the
  `hosts` command and the board** (#555): the value is ignored and logged, and the host's next
  heartbeat rewrites it.
- **A docker call that never returns no longer stops the worker's sweep** (#596): each docker call of a
  sweep has 1 minute, a timeout is reported in the worker's log, and the next sweep runs. Before, the
  containers of crashed runs piled up until you restarted the worker. A `docker kill` or `docker rm`
  that fails is now logged with its run and container.
- **A trust check counts only for the commit it was made on** (#632): when the change's head moved
  between two reads, the merge check could use the trust result of another head, and an implement or
  address run could start on a commit that was pushed after its check. Now the merge check reads both
  again until they agree, and a run whose tree is at another commit than the checked one is checked
  again before its handler starts. If the code host still shows the commit before a push, the run waits
  for it within its time limit.
- **A gate fix never runs with the failed gates of an older commit** (#632): when the change's head moved
  before the gate fix started, or the gate fix pushed and then failed or crashed, the loop reads the new
  head's gates first. With an `[environment]`, the environment check of that head comes before them.
- **A killed worker's `al-io-*` temporary directories are removed** (#632): the docker runner names a run's
  input and result directory after the worker process, and the sweep removes those of a process that is
  gone. Directories that an earlier version left have no such name: delete them by hand while no
  docker stage runs.
- **Resuming an item whose review waits for a provider limit starts the review** (#637): the gate check
  before the review used up the resume, and the item went back to `waiting_limit` until the limit's
  reset. A gate fix or an address run after a base update had the same fault. The resume now also counts
  when the branch moved, the daily limit was reached or the environment's image didn't build before the
  agent started, and no longer counts after an escalation.
- **A run that waits for a late code host says so** (#638): the worker's log gets one warning with the
  change and both commits, and the run's log says it too. When the wait takes the whole time limit, the
  `time_limit` comment now says that no handler ran, and why.

## 0.5.0

You can upgrade agent-loop and change a project's profile without touching Temporal (the release
plan in `docs/plans/2026-12-20-release-0-5-0-safe-upgrades-and-live.md`, #526). After an upgrade,
`agent-loop server start` moves the work the previous release left running to the new version;
a profile change applies on a restart or with `agent-loop project reload`, and the board shows
the config each project runs with. It ships with `agent-loop-claude` 0.5.0.

**Upgrade through each minor release** (0.4.x to 0.5.0, then 0.5.x to 0.6.0): each release takes
over the work of the release before it, and upgrades that skip a release aren't supported. See
"Upgrading" in `docs/GETTING-STARTED.md`.

### Added

- **Upgrades move running work to the new version** (#530, #510): when `agent-loop server start`
  comes up on a new version, it checks each running item, mint and plan that an earlier version
  left pinned to its own build, by replaying its history on the new code, and moves the ones that
  replay to the new version, printing `moved <workflow> from <old> to <new>` and logging it in the
  item's (or mint's) `agent-loop log`. One that doesn't replay stays on its version: the server
  prints it with the event that diverged and what to do (run a worker of the old version until it
  ends, or `agent-loop item abort <item>`), and notifies you once. Starting again moves nothing
  twice.
- **The `build <id>` wait** (#529): each worker records its version with its heartbeat. An item,
  mint or plan pinned to a version no healthy worker runs shows `build <id>` (for example
  `build 0.4.0`) on the board instead of any other wait. `agent-loop host check` lists the same
  workflows and exits 1 when there are any; it works without the server.
- **`agent-loop project reload <project>`** (#525): applies the profile's server settings without
  a server restart. The server reads `.agent-loop.toml` again and validates it as `project validate`
  does; a profile with errors is refused, with the errors printed and exit 1, and the project keeps
  its settings. It prints the server settings it applied and the worker settings that changed
  since the server started, which apply when the workers restart. An item keeps the stage
  capabilities it started with, so the board's capable-host wait judges each item against its own
  set and only items started after the reload against the new one.
- **`project reload --dry-run`** (#532): checks the profile and lists the server and worker
  settings a reload would change, without sending anything.
- **The board shows the running config** (#532): each project line names the config the project
  runs with, `config <hash> applied <time>`, so a profile edit that isn't applied yet is visible.
- **`agent-loop project remove <project>`** (#477): stops a project's workflows (the project, its
  items, its mint and its plans), frees the agent-run slots it held and removes
  `[projects.<project>]` from `deployment.toml`, after asking (`--yes` doesn't ask). It doesn't
  change the project's issues, pull requests or branches. Restart the server and every worker
  afterwards.
- **Agent flags per stage** (#479): a stage can choose its agent's model, effort, fallback model or
  an appended system prompt in its own command, after `--`:
  `command = ["agent-loop-claude", "implement", "--", "--model", "opus", "--effort", "high"]`.
  `agent-loop-claude` allows only `--model`, `--fallback-model`, `--effort` and
  `--append-system-prompt`, and refuses any other flag before `claude` starts. `project validate`
  (and `init`) asks the handler first with its new `check-args` hook (INTEGRATION-SPEC §3.5) and
  reports a refused argument as the error `stage_args_refused`. It checks a stage only when its
  command is `<program> <stage>` followed by more arguments, and not a docker stage. See
  `handlers/CHANGELOG.md`.

### Changed

- **A server restart applies the profile's server settings** (#524): `server start` sends each
  running project its freshly loaded config, so WIP, rounds, limits, intervals, the time zone and
  each stage's time limit, attempts and capabilities change on a restart, not only for a new
  project. Items, mints and plans already running keep the settings they started with; new ones get
  the new settings.
- **The coder answers every finding while review rounds remain** (#564, PRODUCT-SPEC D50). A
  review that leaves only findings below `blocking_threshold` no longer merges at once with a
  follow-up: while the item has round allowance left, an address run answers every finding at or
  above the new profile setting `address_threshold` (default 1, from 1 to `blocking_threshold`) and
  a counted round follows. Once the allowance is used up, a finding at or above
  `blocking_threshold` escalates, as before, and findings only below it merge and file the
  follow-up. Items take more rounds and file far fewer follow-ups. Set `address_threshold` equal to
  `blocking_threshold` for the old behaviour; it applies on `agent-loop project reload`. Items
  already running when the server is upgraded keep the old rule. `agent-loop-claude`'s review prompt says so.
- **A worker only runs its own project's work** (#477): every activity carries its project, and a
  worker refuses another project's activity and logs `Refused another project's activity`.
  `server start` refuses to start while a project that `deployment.toml` no longer registers still
  has a running project workflow, and names `agent-loop project remove <project>` to stop it. Before,
  such a workflow ran with the new project's tracker and code host.
- **Specs** (#527, #528, #523, PR #537): the specs record the 0.5.0 decisions (PRODUCT-SPEC FR-12
  AC5, FR-15 AC3 and D49; TECHNICAL-SPEC §6.3 "Upgrades", §6.4 "Build wait", §7.2 "Agent flags",
  §13's "Takes effect" column and §14 "Upgrade compatibility"; INTEGRATION-SPEC §3.5 "Argument
  check"), #523's rulings on when a profile change takes effect, this release's spec follow-ups
  #534 and #536, and the open spec follow-ups from earlier releases: #349, #384, #396, #405, #490,
  #492, #494, #496, #499, #501, #503, #505 and #507.

### Fixed

- **A raised daily limit wakes waiting items** (#532, #480): raising `limits.daily_agent_runs` or
  `limits.daily_spend` in the profile past what the day has used, by a restart or `project reload`,
  lets the items waiting for the daily limit continue at once instead of at 00:00. Items waiting
  for a provider limit stay. Lowering a limit never stops a running stage. Only the profile's
  daily limits do this: `project reload` doesn't read the deployment config, whose `[limits]`
  holds only `agent_runs` and applies when the server restarts.
- **Follow-up rows link to the finding** (#498): each row of a follow-up issue links to the
  finding's comment on the pull request, or to the pull request for a finding with no thread,
  instead of the pull request followed by the thread's raw node ID (`PRRT_...`). The code host port
  returns each finding's link (`ReviewRecord.Links`, conformance case C26).

### Release and tests

- **Every release takes over the previous one's work** (#531, #511): each release records the
  workflow histories of every state its items, mints, plans and projects can stop in, under
  `internal/workflows/testdata/histories/<version>/` (`scripts/record-histories.sh <tag>`,
  `docs/RELEASING.md` step 5), starting with 0.4.0. CI replays the previous release's histories on
  the current code, and the release fails when they're missing. The release gate's tier 1 runs
  `TestLiveTemporal_Upgrade`, which builds the previous release from its tag, stops work in those
  states, upgrades and drives every item to merge or escalation.
- The live test driver retries a GitHub contents write that gets a 409 "does not match" or a 5xx
  after a push, without writing twice (#509).
- The `init` hook tests no longer fail when `agent-loop-claude` is installed on `PATH` (#470).

## 0.4.0

A change isn't reviewed until its required checks pass, and a failed check goes back to the coder
to fix instead of to you (the gates-before-review plan in
`docs/plans/2026-12-17-gates-before-review-and-coder-gate-fixes.md`, #478). It ships with
`agent-loop-claude` 0.4.0.

### Added

- **The `checking` state** (#485): after every push, the worker waits for the required gates on
  the new head before it starts a review. No agent runs while it waits, and the board shows it. A
  gate that never reports escalates with `time_limit` at the merge stage's time limit, naming it.
- **Gate fixes** (#486): a gate that fails before a review starts an address run in `gate_failed`
  mode, with no review in between and no review round used. The coder gets each failed gate's
  name, result, link, build system and run reference, never its log; it reads the failure itself,
  fixes the change, runs the repository's checks and pushes, and the gates are checked again. A
  `gate_failed` run that pushes nothing is failed and retried. Each gate fix posts a `gate_fix`
  status record and counts toward the daily limit.
- **`max_gate_fixes`** (#486): gate fixes per item between owner resumes, 1 to 10, default 2.
  When they're used up the item escalates with `gate_failed`, naming the gates and the attempts.
  Resuming starts the count again.
- **`base_gate_failed`** (#486): a gate that also fails on the base branch's tip escalates at
  once, since the change didn't cause it.
- **Handler contract 1.1** (#483, #484): the address stage's `gate_failed` mode and its
  `failed_gates` input, from the code host's details for each gate. Only an address stage that
  declares `contract = "1.1"` gets gate fixes; one on `"1.0"` escalates a failed gate as before.
- **Build-system connectors** (#488): `[connectors.<name>]` gives a `gate_failed` run what it
  needs to read a build system other than GitHub Actions: a read-only secret, egress domains and a
  hint, for that run only. `project validate` checks them (GETTING-STARTED §7).
- The release gate's tier 3 has a `gate fix` run, `--tiers 3gatefix`, which runs alone (#489).

### Changed

- Reviews now wait for the required checks. A required check that runs only after an approval,
  in a merge queue or by hand never passes before the review, so the item escalates: make every
  required check run on push.
- `agent-loop init` writes `contract = "1.1"` for the stages it writes, and the release gate's
  profiles declare 1.1 (#489). An existing profile keeps its version: raise `stages.address` to
  `"1.1"` to turn gate fixes on.
- The live scenario's held gates read pending only once the item's review has run, so held items
  wait at the merge check, not in `checking` (#489).

## 0.3.0

The starter handler mints: `agent-loop-claude mint` proposes the next plan from your specs with
real Claude, so a new project can start from its specs with the starter handlers alone (the
real-mint plan in `docs/plans/2026-12-16-a-real-agent-loop-claude-mint.md`). It ships with
`agent-loop-claude` 0.3.0. This is not PRODUCT-SPEC's v0.3 milestone: several projects on one
deployment and the remote server are still to come.

Contract versions: 1.0

Platforms: macOS (arm64, amd64) and Linux (amd64, arm64).

### Install

```bash
brew install mayusuk/tap/agent-loop mayusuk/tap/agent-loop-claude
agent-loop sign       # macOS: after installing and after every brew upgrade
agent-loop version    # prints: agent-loop 0.3.0
```

Docker-runner projects should use `FROM ghcr.io/mayusuk/agent-loop-base:0.3.0`.

### Added

- [#425](https://github.com/mayusuk/agent-loop/issues/425)–[#429](https://github.com/mayusuk/agent-loop/issues/429):
  `agent-loop-claude mint` is supported. With `[stages.mint]` pointing at it and a
  `source_of_truth` list, `agent-loop mint <project>` has Claude read the specs, the existing plans
  and the open issues and write the next plan. The handler checks the plan with the task-list rules
  before it pushes, gives Claude one pass to fix what fails, and never pushes an invalid plan
  (INTEGRATION-SPEC §12.4). See `handlers/CHANGELOG.md`.
- [#430](https://github.com/mayusuk/agent-loop/issues/430): the release gate runs PRODUCT-SPEC
  §11.2 step 10 live, with the real `agent-loop-claude mint` on the e2e project. Tier 4 has a third
  run, `real mint, 11.2 step 10` (sub-tier `mint`, `--tiers 4mint`, its own Actions job
  `tier4mint`): it mints a plan from a small two-feature spec, checks the proposal and that no item
  exists before the merge, merges as the owner, and checks that materialise creates every task once
  with its dependencies under one tracking item. Like the other §11.2 runs, it is retried once
  after a failure (TECHNICAL-SPEC §14), so its Actions job allows 200 minutes. The gate no longer
  accepts a skipped test: a skip fails its run.

### Known issues

- [#138](https://github.com/mayusuk/agent-loop/issues/138): the macOS binaries are not signed
  with an Apple Developer ID or notarized. Each Mac signs its own copy with `agent-loop sign`,
  which you must run again after every `brew upgrade`.

## 0.2.1

A patch release for 0.2.0: it publishes the base image 0.2.0 could not, and fixes three release-gate
problems. It ships with `agent-loop-claude` 0.2.1, which is unchanged apart from its version.

Contract versions: 1.0

Platforms: macOS (arm64, amd64) and Linux (amd64, arm64).

### Fixed

- [#451](https://github.com/mayusuk/agent-loop/issues/451): the base image
  `ghcr.io/mayusuk/agent-loop-base` failed to build for 0.2.0, because it installed a pinned `gh`
  version from an apt repository that keeps only the newest one. It now installs `gh` from its
  versioned release download, checked against pinned SHA-256 sums, and
  `ghcr.io/mayusuk/agent-loop-base:0.2.1` is published with this release. Docker-runner projects
  should use `FROM ghcr.io/mayusuk/agent-loop-base:0.2.1`.
- [#451](https://github.com/mayusuk/agent-loop/issues/451): the release gate builds the images it uses without Docker's layer cache, so it builds what the
  release workflow builds.
- [#444](https://github.com/mayusuk/agent-loop/issues/444): the release gate retries GitHub's transient errors (5xx, rate limits, dropped connections) on
  the reads of its credential-leak check, instead of failing a run that delivered every issue.
- [#316](https://github.com/mayusuk/agent-loop/issues/316): the release gate accepts a relative `--work-dir`, and tier 0 says to run `release-gate setup`
  again when a clone has no profile.

### Known issues

- [#138](https://github.com/mayusuk/agent-loop/issues/138): the macOS binaries are not signed
  with an Apple Developer ID or notarized. Each Mac signs its own copy with `agent-loop sign`,
  which you must run again after every `brew upgrade`.

## 0.2.0

Minting and materialising plans, several hosts with capabilities, agent-run slots and the Docker
runner (PRODUCT-SPEC §12 v0.2, the v0.2 plan in
`docs/plans/2026-11-25-v0-2-minter-materialise-and-multiple.md`), and the real-integration
release gate (`docs/plans/2026-12-08-real-integration-release-gate.md`). The starter handlers,
`agent-loop-claude` 0.2.0, now live in this repository under `handlers/` and are released with the
same tag.

Contract versions: 1.0

Platforms: macOS (arm64, amd64) and Linux (amd64, arm64).

### Install

```bash
brew install mayusuk/tap/agent-loop mayusuk/tap/agent-loop-claude
agent-loop sign       # macOS: after installing and after every brew upgrade
agent-loop version    # prints: agent-loop 0.2.0
```

Or build both from source with Go 1.25 or later: `go install ./cmd/agent-loop
./handlers/cmd/agent-loop-claude` in a checkout, then `agent-loop sign` on macOS.

### Added

- Minting: `agent-loop mint <project>` runs a mint handler that proposes a plan from the
  project's source of truth (FR-9). The plan is a pull request with `plan.md`, `tasks.yaml` and
  `tasks/<task>.md` under the profile's `plans_dir` (INTEGRATION-SPEC §7). The handler contract
  gains the mint stage and task-list validation, still as contract 1.0.
- Materialising: once a plan merges, `MaterialiseWorkflow` creates its tracking item and one item
  per task, with their dependencies, and keeps them in step with later edits to the plan.
  `agent-loop plan validate <dir>` checks a task list before you merge it, and
  `agent-loop plan abandon <plan>` gives up a plan stuck in `materialise_escalated`. The board
  shows plans and their tasks.
- Several hosts: `agent-loop worker --capabilities <list> [--name <name>]` names each worker and
  what it can run. The board shows each host's health and the items waiting for a capable host.
- Agent-run slots limit how many handler runs go at once across the deployment.
- The Docker runner (`runner = "docker"`): a stage runs in a container from a project image that
  extends the base image `ghcr.io/mayusuk/agent-loop-base:<version>`, published for each release.
  Containers and networks left by a crashed worker are removed.
- AI provider limits: a handler that hits its provider's rate or usage limit returns `failed`
  with `retry_at`. The project then waits in `waiting_limit` (reason `provider_limit`) and resumes
  by itself, up to `limits.provider_wait` (default 7 days).
- `agent-loop secrets set <NAME>` stores an agent's provider credential in the secrets backend,
  and a profile's `agent_secrets` passes it to the handler's run.
- `agent-loop init` runs each handler's own repository setup (`<handler> init`, and
  `init --check` for `agent-loop init --check`).
- An escalation for an untrusted commit names the trust checks that failed, in its comment and
  in its status record (`trust_causes`).
- The release gate: `scripts/release-gate.sh` (and `scripts/release-gate-bootstrap.sh` for the
  one-time setup) runs every live tier against real GitHub, Temporal and Claude: preflight,
  Temporal, the adapter conformance suite on GitHub, the §11 scenarios, and real delivery of three
  issues by `agent-loop-claude` under the local and Docker runners. It posts a `release-gate`
  commit status that `release.yml` requires before publishing a minor or major tag
  (`docs/RELEASING.md`). It can also run in GitHub Actions (`release-gate.yml`).
- The adapter conformance suite grows to C1–C24.

### Changed

- The starter handlers moved here from `mayusuk/agent-loop-handlers`, which is archived.
- A board row no longer shows the previous stage while the next stage's run is queued.
- An empty `base_branch` is resolved to the repository's default branch once.
- Branch rulesets cover nested branches under the coder's prefix (such as `agent/plan/<key>`).

### Fixed

Most of these were found by running the release gate against real GitHub:

- A merge pinned to an old head returns `head_moved` even when GitHub refuses it with 405 "Base
  branch was modified" first, instead of `not_mergeable`.
- `agent-loop init` repairs the loop's stale "agent-loop: other branches" ruleset even when
  another ruleset covers other branches, and `project validate` warns about it
  (`ruleset_other_branches_stale`).
- On macOS, git's credential helper no longer fails a push now and then with "socket is not
  connected" when the worker answers before git finishes its request.
- The release gate: tier 4 fails at once with the worker's output when its worker dies; the
  bootstrap's `actions` step removes the Claude credential you don't use; the scenario profile
  check reads its values from one place; and the gate's unit tests no longer rewrite a running
  gate's deployment config.
- A review whose findings are outside the diff no longer fails to post with 422 and escalates the
  item as `worker_lost`. Such findings become file-level comments, and a review GitHub refuses for
  good fails the run instead.
- Trust checks read the owner's ruleset, so a commit pushed by the coder no longer escalates at
  merge with `untrusted_commit`.
- An owner's push while the item is stopped is attributed to the owner, not `pusher_unknown`.
- Merges retry GitHub's `405` responses ("Base branch was modified", not mergeable yet) and read
  the merge back, instead of failing.
- `CreateItem` no longer creates duplicates, and reads tolerate GitHub's read-after-write lag.
- The coder's token can open pull requests (it was minted without pull-request access).
- Reading an app's bot user is authenticated, so it no longer hits GitHub's 60-an-hour limit.

### Not in this release

- v0.3: several projects on one deployment, host bootstrap (`agent-loop host check`), remote
  notifications and a remote server. `agent-loop host check` prints "not implemented yet".
- `agent-loop-claude mint` still returns `failed`: minting with the starter handlers comes later.
  Use your own mint handler with `agent-loop mint` until then.

### Known issues

- [#451](https://github.com/mayusuk/agent-loop/issues/451): the base image
  `ghcr.io/mayusuk/agent-loop-base:0.2.0` was not published (its build pins a `gh` version GitHub's
  apt repository no longer has). Docker-runner projects should use `agent-loop-base:0.2.1`, which
  comes with v0.2.1.
- [#138](https://github.com/mayusuk/agent-loop/issues/138): the macOS binaries are not signed
  with an Apple Developer ID or notarized. Each Mac signs its own copy with `agent-loop sign`,
  which you must run again after every `brew upgrade`. Until you do, `server start` and `worker`
  stop on the upgraded build once your keys are in the Keychain, and tell you to run it.

## 0.1.0

The first release: one project on GitHub, run locally on the owner's machine (PRODUCT-SPEC
§12 v0.1, TECHNICAL-SPEC §15). It ships with the starter handlers, `agent-loop-claude` 0.1.0
(`mayusuk/agent-loop-handlers`).

Contract versions: 1.0

Platforms: macOS (arm64, amd64) and Linux (amd64, arm64).

### Install

```bash
brew install mayusuk/tap/agent-loop
agent-loop sign       # macOS: after installing and after every brew upgrade
agent-loop version    # prints: agent-loop 0.1.0
```

Or build from source with Go 1.25 or later: `go install ./cmd/agent-loop` in a checkout, then
`agent-loop sign` on macOS. Install `agent-loop-claude` from source too
(`go install ./cmd/agent-loop-claude` in its checkout) until its Homebrew formula,
`brew install mayusuk/tap/agent-loop-claude`, is released
([mayusuk/agent-loop-handlers#58](https://github.com/mayusuk/agent-loop-handlers/issues/58)).
`docs/GETTING-STARTED.md` takes a repository to its first merged pull request.

### Added

- The loop: picks GitHub issues marked ready, has a handler implement each one and another review
  it, answers the review, and merges once the review is clean and the required checks pass. It
  escalates to the owner when it can't go on, and stays within its limits (review rounds,
  attempts, time limits and the daily agent-run limit).
- Durable workflows on Temporal (`ItemWorkflow`, `ProjectWorkflow` for one project,
  `DeploymentWorkflow` for the deployment pause), driven by a pure, deterministic core that
  records every decision.
- The GitHub adapter, with three GitHub App identities (coder, reviewer, loop) and short-lived,
  narrowly scoped tokens per run. Every write is idempotent, so a retry after a crash never writes
  twice.
- The handler contract 1.0: `input.json` in, `result.json` out, with JSON Schemas in
  `contract/v1/`. Handlers never write to GitHub; the worker posts their results.
- The local runner: each handler runs in a fresh tree under the Claude Code sandbox, with no
  secrets in its environment, and is stopped with everything it started at its time limit.
- Secrets in the macOS Keychain (each item trusts only agent-loop) or an env file, with log
  redaction of live tokens. `agent-loop sign` signs agent-loop with a self-signed certificate so
  the Keychain keeps trusting it across rebuilds and upgrades.
- The project profile (`.agent-loop.toml`) and deployment config, validated against JSON Schemas.
- The SQLite read model and decision log, the local API, and desktop and tracker notifications.
- The CLI: `init [--yes|--check]`, `project validate|pause|resume`, `run --dry-run`,
  `server init|start`, `worker`, `board`, `item pause|resume|abort`, `pause`, `resume`, `log`,
  `sign` and `version`.
- The adapter conformance suite (C1–C18) and an in-memory fake adapter.
- Releases with GoReleaser and the Homebrew formula in `mayusuk/homebrew-tap`.

### Not in this release

- v0.2: minting new work (`agent-loop mint`), materialising plans (`agent-loop plan abandon`),
  several hosts with capabilities, agent-run slots and the Docker runner.
- v0.3: several projects on one deployment, host bootstrap (`agent-loop host check`), remote
  notifications and a remote server.

The commands for these are listed in `agent-loop help` and print "not implemented yet".

### Known issues

- [#138](https://github.com/mayusuk/agent-loop/issues/138): the macOS binaries are not signed
  with an Apple Developer ID or notarized. Each Mac signs its own copy with `agent-loop sign`,
  which you must run again after every `brew upgrade`. Until you do, `server start` and `worker`
  stop on the upgraded build once your keys are in the Keychain, and tell you to run it.
