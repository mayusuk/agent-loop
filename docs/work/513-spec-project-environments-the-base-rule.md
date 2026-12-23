# Work plan: Spec: project environments, the base rule and the environment check

**Issue:** [#513](https://github.com/mayusuk/agent-loop/issues/513) (feature), with [#521](https://github.com/mayusuk/agent-loop/issues/521) (spec)
**Branch:** `issue/513-spec-project-environments-the-base-rule`
**Base:** `origin/main @ 4a6a54a` (checked before branching)
**Status:** Done

## Summary

Writes the owner-approved plan for per-project container environments (tracking #512, plan `docs/plans/2026-12-20-per-project-container-environments.md`, merged in #522) into the three specs, as task T1 (#513), and folds its decisions D1 to D12 (#521). Docs only. Tasks #514 to #520 are coded from this text.

## Context

- The plan's decisions are the owner's and are not changed here. It leaves formats, orders and edge cases open, which #514 to #520 would otherwise each settle alone. Those are settled in the specs and listed under Decisions.
- Read for this: PRODUCT-SPEC §5, §6, FR-3 to FR-6, FR-10, FR-16, FR-18, §8, §9, §13; INTEGRATION-SPEC §2 to §6, §12.4, §13; TECHNICAL-SPEC §2, §6 to §8, §10, §11, §13; issues #514 to #520; the docker runner, `RunStage` and `project validate`.
- Open PR #611 edits TECHNICAL-SPEC §6.2 and the "Cursors" row of §10, and INTEGRATION-SPEC §8.2 and §9.4. This change stays away from those lines.

## Approach

Where each plan decision went ("PROD", "INT", "TECH"):

- **D1:** PROD §5, §6 (summary, diagram, state lists), FR-3 AC4 to AC7, FR-5 AC9, FR-10 AC2, FR-16 AC1, FR-18; TECH §8.2 rule 1a, §8.5.
- **D2:** TECH T10, §7.2 "The base rule" and "The label check", §11 (validate codes).
- **D3:** TECH T9, §7.2 "How it is built" and "Contained, not allowlisted".
- **D4:** PROD §8 item 9; TECH T10.
- **D5:** TECH §7.2 "Default egress allowlist".
- **D6:** PROD §8 item 9; INT §3.6; TECH §7.2 "Installing in a run".
- **D7:** PROD §9; INT §13; TECH §13, §7.2 "Which image a docker stage uses".
- **D8:** TECH §7.2 "The image's name", "The context", "When it is built".
- **D9:** PROD FR-3 AC6; INT §2, §6.5; TECH §8.5.
- **D10:** PROD FR-3 AC4; TECH §7.2 "The environment check's container".
- **D11:** PROD D53 (k); TECH §7.2 "Tool caches and config", with the owner's ruling.
- **D12:** TECH §11 `project check-environment`.

The Decisions section below lists only what this work settled beyond those twelve.

PROD D53 records all twelve as the owner's decisions, and INT I18 records contract 1.2. The input is INT §4, but #513 asks for the fields in §3, so a new §3.6 defines them and §4.2 points to it.

No user doc changes: nothing a user can see changes until #514 to #519 are built, and #520 writes the guide and the changelogs.

## Steps

- [x] PRODUCT-SPEC (#513, #521)
- [x] INTEGRATION-SPEC (#513, #521)
- [x] TECHNICAL-SPEC (#513, #521)
- [x] Verify

## Acceptance criteria

- PRODUCT-SPEC §6 shows `implementing → verifying → checking`, the `verifying → implementing`/`addressing` re-run edges, and escalation with `environment_check_failed`.
- TECHNICAL-SPEC §7.2 states the base rule (D2), the image tag (D8), the build containment and its gap (D3), and the check run (D10).
- INTEGRATION-SPEC §3 defines contract 1.2's new input fields and the `environment_failed` mode; §13 lists `environment.dockerfile`, `.context`, `.check` and `.max_fixes` with defaults.
- D11 is recorded with the owner's ruling.
- #521: every entry D1 to D12 is in the spec it cites.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §7.2 "The proxy hint": the proxy a build is pointed at allows any public host, logs it, and refuses local addresses; it doesn't apply the allowlist. A build also gets a run's `NO_PROXY` value, so a step can reach its own server. Why: apt and similar tools obey the proxy variables, so an allowlisting proxy would refuse the apt mirrors that plan D5 says need no entry, and plan D3 says builds are "contained, not allowlisted". The run's own proxy can't be used: it listens only inside its container.
- **D2** [gap] INTEGRATION-SPEC §3.6: `environment_check` has a fifth field, `step` (`build` or `check`), beside the four that #517 names. Why: without it a handler can't tell a Dockerfile that doesn't build from a failing check, and would try to reproduce the wrong thing.
- **D3** [gap] TECHNICAL-SPEC §8.5: a build that fails, a broken base rule, a base image that can't be pulled, a missing label or a missing Dockerfile at the pushed head is a failed check and starts an environment fix. A fault of the host is no answer and is rerun under the crash rule. Why: only the first kind can be fixed by the coder.
- **D4** [gap] TECHNICAL-SPEC §7.2 "The base branch's environment instead": a fix for a failed build, and any run on a commit with no Dockerfile, runs in the base branch tip's environment. This is only for a docker stage with no `image`. A mint always uses the base tip's. Why: otherwise the run that must repair the Dockerfile could never start, and a mint changes only its plan directory.
- **D5** [gap] TECHNICAL-SPEC §8.5 "The held result": a valid `done` is checked at once and held unposted. The item state keeps the run and head, and the text stays in the run's directory. Why: titles and replies don't belong in Temporal history, and may be too big for it.
- **D6** [gap] INTEGRATION-SPEC §3.6: an implement environment fix returns a title and body for the whole change, which replace the earlier ones. An address fix answers nothing, and the earlier replies are kept. Why: contract 1.2 adds no result field, and `change` is required in an implement `done`.
- **D7** [gap] INTEGRATION-SPEC §3.6, §4.2: an implement run says its mode in `implement: {"mode": "environment_failed"}`, absent otherwise; `environment` and `environment_check` are top-level. Why: implement had no stage object, and both stages share the fields.
- **D8** [gap] INTEGRATION-SPEC §3.6: `environment` is also sent on an `environment_failed` run under a runner other than docker. Why: the check runs for every project with `[environment]`, and the fix has to know the Dockerfile.
- **D9** [gap] INTEGRATION-SPEC §3.6: the log is a file name next to `input.json`, redacted, cut to its last 256 KiB. Why: the directory's absolute path differs between the runners.
- **D10** [gap] INTEGRATION-SPEC §2: the new fields go by the stage's declared contract, not by the input's `contract_version`, which is the worker's. The check itself runs for a handler of any contract.
- **D11** [gap] TECHNICAL-SPEC §8.2 rule 1a: with a held result, the next stage after any wait is `verifying`, which checks the branch's current head. Why: the owner may have pushed the fix, and it costs no agent run. It is numbered 1a so that other references to the §8.2 rules stay right.
- **D12** [gap] TECHNICAL-SPEC §8.5: a head that already passed isn't checked again, and a head that moved during the check is.
- **D13** [gap] PRODUCT-SPEC FR-3 AC7, TECHNICAL-SPEC §6.5: a check, build included, has the time limit of the coder stage it follows, and takes no agent-run slot or daily-limit unit. Why: it is the project's own command, not an agent run.
- **D14** [gap] TECHNICAL-SPEC §6.4: the check needs the coder stage's capabilities plus `docker`, and is a `stage_runs` row with stage `environment_check`. Why: the board's host and waits then work as for any run.
- **D15** [gap] TECHNICAL-SPEC §7.2: the exact bytes hashed for the image's name, the project name's Docker-safe form, and `.git` left out of the context. Why: Docker refuses upper case, and `.git` would change the hash on every commit.
- **D16** [gap] TECHNICAL-SPEC §7.2 "Reading the Dockerfile": which `FROM` forms, variables and `# syntax=` frontends the base rule accepts. Variables are resolved only in the final `FROM` and the stages it is followed to, because plan D2 leaves earlier stages free. Only `docker/dockerfile` is allowed as a frontend, from 1.4 and not by digest, and only through `# syntax=`: a file that starts with `#!`, `//` or `{`, or has a line that isn't an instruction, is refused (review R12 of #622). In the chain, a variable is declared once with a literal default and a stage name is unique; anything else is refused rather than resolved as Docker would, because four reviews of #622 each found a form where the two readings differed (R12, R16, R17, R19). An environment build needs Docker Engine 23.0 or later, else it is a host fault and `project validate` reports `docker_too_old`. Why: frontends before 1.4, and the ones built into older daemons, don't know here-documents, so a `FROM` hidden in one would be built (review R16 and R17 of #622; `docker/dockerfile` 1.2 and 1.3 by real builds, Docker 20.10 and 23.0 from their BuildKit sources). Another frontend could read the file differently from the check, and BuildKit's tagged sources up to 1.1.1 don't know the cache namespace (D24).
- **D17** [gap] TECHNICAL-SPEC T10: `ARG AGENT_LOOP_VERSION` defaults to `dev`, and an empty label counts as missing. Why: local and release-gate builds pass no version and would otherwise be refused. Base images published before the label are refused, so projects on them have to move their pin.
- **D18** [gap] TECHNICAL-SPEC §11: `environment_base` also covers a local pre-built `image` without the label, `dockerfile_missing` also covers a missing context, and `check-environment` gives `environment_missing` for a profile with no `[environment]`.
- **D19** [gap] TECHNICAL-SPEC §7.2 "Installing in a run": "install anything" (plan D6) means what the container's user can install. The container is unchanged and not root, so system packages go in the Dockerfile and the check builds them.
- **D20** [gap] INTEGRATION-SPEC §6.5: the record event `environment_fix` carries `attempt` and the checked head in `commits`. Neither comment quotes the log. Why: the log is output of the change's code.
- **D21** [gap] TECHNICAL-SPEC §8.5 "A lost result": if the workflow itself is lost, a change whose new head has no review goes on without an environment check. Why: the held result isn't in the tracker, and the change's gates and review still apply.
- **D22** [gap] TECHNICAL-SPEC §13: `dockerfile` takes effect as `both`, `max_fixes` as `server`, `context` and `check` as `worker`. Why: the server only has to know whether there is an environment, and the fix limit.
- **D23** [gap] TECHNICAL-SPEC §8.3, §8.5, INTEGRATION-SPEC §9.8 step 3a, PRODUCT-SPEC FR-13 AC5: the trust check runs before every environment check, and before a review or a first implement run that uses the environment. A new `CodeHost.TrustBranch` covers an item with no change. It dates the branch's commits at the item's first claim, not its latest, so a ruleset change between two claims isn't hidden (review R13 of #622). Why: a build runs the commit's own steps with the daemon's network, and §8.1 says nothing else may run on an untrusted change. Source: review R1 of #622.
- **D24** [gap] TECHNICAL-SPEC §7.2 "Cache mounts": each build gets `BUILDKIT_CACHE_MOUNT_NS=<the image's hash>`, instead of refusing cache mounts. Why: plan D11 keeps caches separate so one run can't poison the next, and BuildKit otherwise shares cache mounts between all builds. Source: Docker's Dockerfile reference, "BuildKit built-in build args" ("Set optional cache ID namespace") and "RUN --mount=type=cache"; BuildKit's `convert_runmount.go`, which prefixes every cache ID with it; and a local build on Docker 29.5.2, where the same namespace saw the earlier content and another one didn't.
- **D25** [gap] TECHNICAL-SPEC §7.2 "No registry login": builds run with a Docker config of their own, without the owner's registry login, so a private image can't be pulled in a build. The spec also says that build steps can read any image already on the host. Why: plan D3 (owner) says a build gets no secrets. The config has a placeholder login, because the Docker CLI looks up the platform's credential store when a config names none (`LoadDefaultConfigFile` in docker/cli; confirmed locally with a fake credential helper). Source: plan D3, review R3 of #622. The build also gets `DOCKER_BUILDKIT=1` and never `DOCKER_DEFAULT_PLATFORM`, so the owner's shell can't change the builder or the platform (review R14 of #622).
- **D26** [ambiguity] PRODUCT-SPEC FR-3 AC7, FR-10 AC7, FR-12 AC4, TECHNICAL-SPEC §8.5 "Abort and release": under an abort or a release, the environment check of a finished or finishing coder run still happens, and a result that passes is posted. Only one whose check doesn't pass is dropped, with no fix. Why: PRODUCT-SPEC §6 says these actions let a run in progress finish and record its result. Source: PRODUCT-SPEC §6, review R5 of #622.
- **D27** [gap] INTEGRATION-SPEC §3.6, §6.5: `exit_code` is `-1` whenever `docker build` itself didn't fail, the missing base label included. The log then ends with the reason, and the comments give the reason in place of the code. Source: review R4 of #622.
- **D28** [gap] TECHNICAL-SPEC §8.5 "Records and the board": a check with no answer of its own is recorded as `timed_out`, `worker_lost` or `stopped`, the values other stage runs have in `stage_runs`. Source: review R10 of #622.

## Verification

`wf.py verify --plan`, and `TestFR12AC5_ProfileEffectsMatchTheSpec`, which parses the §13 table. `git merge-tree` against #611's branch shows no conflict.

## Risks and open questions

- D1 is a reading of plan D3 that the owner may want to confirm. The gap it leaves is the one plan D3 accepts.
- D25 states an exposure plan D3 didn't name: build steps can read images already on the host, private ones included.
- D23 adds a port method, which #518 has to build in the GitHub and fake adapters and add to the INTEGRATION-SPEC §8.3 block (`internal/ports` tests hold that block to the code, so it isn't there yet).
- An agent can edit the Dockerfile, so build steps are a way out to any network the Docker daemon reaches, the LAN included. Plan D3 accepts this, and TECHNICAL-SPEC §7.2 says it plainly.

## Outcome

The three specs hold plan D1 to D12 and the details above. No deviation from the approach.

Review round 1 of #622: R1 to R10 were valid and changed the specs (D23 to D28, and D1, D3, D4 and D16 amended). R11 is the pending macOS CI job.
