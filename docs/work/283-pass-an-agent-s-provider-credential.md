# Work plan: Pass an agent's provider credential from the secrets backend (`agent_secrets`)

**Issue:** [#283](https://github.com/mayusuk/agent-loop/issues/283) (feature)
**Branch:** `issue/283-pass-an-agent-s-provider-credential`
**Base:** `origin/main @ 0306a07` (checked before branching)
**Status:** Done

## Summary

A stage can list `agent_secrets = ["ANTHROPIC_API_KEY"]`. The worker reads each value from the secrets backend (Keychain or env file) under the variable's lower-case name and hands it to the handler like the read token, in the local and the Docker runner, and masks it in logs. `agent-loop secrets set <NAME>` stores one from stdin, and `project validate` / `init --check` report a missing one by name.

## Context

TECHNICAL-SPEC §7.3 "Agent secrets", §13, §15 release-gate bullet; release-gate plan D7, D13 (owner decision 2026-12-08). Builds on the runners' read-token handover (#164 D2) and `secrets.WritableBackend`.

## Approach

- `internal/profile`: `agent_secrets` on handler stages (schema + `Stage.AgentSecrets`), `CheckAgentSecretName`, `AgentSecretName`, `ReservedHandlerEnv`.
- `ports.RunSpec.AgentEnv` carries the values; `Local.env` and `Docker.env` add them (Docker: secrets file only) and `Redactor.Add` them.
- `workflows.Activities.AgentSecrets` (a `secrets.Backend`) is read by `agentEnv` in the stage activity; `cmd/agent-loop/wire.go` fills it.
- `cmd/agent-loop/secrets.go` (`secrets set`), `checkAgentSecrets` in `validate.go`.
- Docs: TECHNICAL-SPEC §7.3, §11, §13 and GETTING-STARTED §7.

## Steps

- [x] Profile key, name rules and schema tests
- [x] Runners and RunSpec.AgentEnv, with local and Docker tests
- [x] Stage activity reads the backend and redacts
- [x] `secrets set` and validate check, with tests
- [x] Docs

## Acceptance criteria

- Schema tests: a valid list, a bad name, a duplicate and a reserved name each give the expected result (`internal/profile/agentsecrets_test.go`).
- `secrets set` tests on the env-file backend and a fake Keychain: stored, never in stdout/stderr, empty refused (`cmd/agent-loop/secrets_test.go`).
- Runner tests: the handler sees the value; `docker inspect` env, docker args and the worker's env don't; the log is redacted (`TestD13_*` in `internal/runners`).
- `project validate` fails naming a missing secret, not its value.
- No test calls Claude or GitHub.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §13: `agent_secrets` is a per-stage key on `implement`, `review`, `address` and `mint`, not on `merge` (which runs no handler). Why: the spec says "a stage lists the variable names" and `merge` has no handler.
- **D2** [gap] TECHNICAL-SPEC §7.3 "reserved-variable rule": the names `agent_secrets` may not take are the runner's own variables, any `AGENT_LOOP_*`, the inherited variables (`PATH`, `HOME`, ...), the default cache variables and the docker proxy variables (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`). Why: all are set by agent-loop for a handler. The list lives in `internal/profile` (it can't import the runners) and a runners test checks it covers what the runners set.
- **D3** [gap] TECHNICAL-SPEC §11: `agent-loop secrets set <NAME>` takes the variable name (not the secret name), has `--config`, reads only the first line of stdin and strips its line ending, hides input on a terminal with `stty -echo`, refuses an empty or blank value, and scrubs the value from any backend error. Why: the spec gives no more than "set with `agent-loop secrets`".
- **D4** [gap] TECHNICAL-SPEC §11 `project validate`: a missing or empty agent secret is an error `agent_secret_missing` (an unreadable one, `agent_secret_unreadable`), on the stage's `agent_secrets` key. `init --check` shows it because its Validate step runs `project validate`. Why: the spec says only "reports".
- **D5** [gap] TECHNICAL-SPEC §7.3: a missing or empty secret at run time fails the stage run with an error naming the secret and the `secrets set` fix, and no handler starts. Why: nothing says what a run does without its credential.
- **D6** [gap] TECHNICAL-SPEC §7.2 "reserved variables", §7.3: a name that is an agent secret and also in the run's own `Env` (`RunSpec.Env`) or a runner's pass-on list (`PassEnv`) refuses the run, in both runners, with an error naming the variable and never a value. Why: that is how every other credential-bearing collision is answered (the run is refused), and two sources disagreeing about a credential is a misconfiguration to surface, not hide. The profile has no stage `env` setting today, so there is no profile-validation case to add; if one is added, it must refuse a name listed in `agent_secrets`. (Review R2; replaces the earlier "agent secret wins" reading.)
- **D7** [gap] TECHNICAL-SPEC §7.2 "Keychain trust": the Keychain items of the profile's `agent_secrets` are in the same stale-item check as the identity items: `server start`, `worker` and `init` / `init --check` use them. Why: the worker reads them unattended in every run, so a stale one must stop the start, not stall a run at a password prompt. (Review R1.)
- **D8** [gap] TECHNICAL-SPEC §7.3: an empty or whitespace-only agent secret is refused by `secrets set`, `project validate`, the stage activity and both runners, and is never added to the redactor. Why: a blank value in the redactor would mask every space in posted text. (Review R3.)
- **D9** [gap] TECHNICAL-SPEC §11 `secrets set`: on a terminal, if echo can't be turned off the command refuses (and says to pipe the value in); echo is restored when the read ends and on SIGINT or SIGTERM. Why: the prompt says input is hidden, so it must be. (Review R5.)

## Verification

`$WF verify --plan`, plus `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

None.

## Outcome

Done as planned. No follow-up issues.

Review round 1: R1 (agent-secret Keychain items in the trust check, D7), R2 (D6 now refuses a conflict), R3 (blank values refused, D8), R4 (validate tests for empty and unreadable) and R5 (refuse when echo can't be hidden, restore on signal, D9) all led to changes. No pushbacks. The signal restore path is not unit-tested (it needs a real terminal); the failure and restore-on-return paths are.
