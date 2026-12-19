# Work plan: Build-system connectors for gate_failed runs

**Issue:** [#488](https://github.com/mayusuk/agent-loop/issues/488) (feature)
**Branch:** `issue/488-build-system-connectors-for-gate-failed`
**Base:** `origin/main @ 0da72df` (checked before branching)
**Status:** In progress

## Summary

Profile `[connectors.<name>]` entries let a `gate_failed` address run read a build system other than GitHub Actions: the run gets the connector's `agent_secrets` and egress domains, and each failed gate from it gets the connector's `hint` (TECHNICAL-SPEC §7.3, §13; INTEGRATION-SPEC §4.2; PRODUCT-SPEC D48).

## Context

- TECHNICAL-SPEC §7.3 "Build-system connectors", §13 `connectors.<name>.*` rows; INTEGRATION-SPEC §4.2 `failed_gates[].hint`, §13; plan T7, plan D9.
- `agent_secrets` today: `profile.stages()` checks names with `CheckAgentSecretName`; `workflows.agentEnv` reads them; `project validate` (`checkAgentSecrets`) and the Keychain trust list (`agentSecretNames`) cover each stage's.
- Egress today: `profile.Egress.Effective` → `workflows.Config.Egress` → `RunSpec.Egress`; the runners drop loopback names (`runners.LoopbackDomains`).

## Approach

- `internal/profile`: `Connector{BuildSystems, AgentSecrets, Egress, Hint}` in `Profile.Connectors`; schema for the keys; Go checks: `github-actions` reserved, a build system in two connectors, secret names, loopback domains.
- `cmd/agent-loop`: `wire.go` passes the connectors to `workflows.Config.Connectors`; `checkAgentSecrets` and `agentSecretNames` include connector secrets.
- `internal/workflows/stage.go`: for a `gate_failed` address run, the connectors whose build systems are in `failed_gates` add their secrets to the run's agent env and their domains to `RunSpec.Egress`; `writeInput` sets each failed gate's `hint` from its connector. No other run changes.
- GETTING-STARTED §7: a connector example.

## Steps

- [ ] Profile: connectors, schema and checks, with tests.
- [ ] Wiring and `project validate` secrets, Keychain trust list.
- [ ] Workflows: secrets, egress and hints for gate fix runs only, with fake runner tests under local and docker.
- [ ] GETTING-STARTED §7 connector example.

## Acceptance criteria

- A `gate_failed` run whose failed gate is from a configured connector gets that connector's secrets in its env, its domains in the egress allowlist and its hint in the input, under the local and the docker runner (fake runner tests).
- Other runs, including other address modes, get neither secrets nor domains.
- `project validate` rejects a reserved or duplicate build system, a bad secret name and a loopback domain.
- A failed gate with no connector still starts the run, with its URL and no hint.
- GETTING-STARTED §7 shows a connector example.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §13: A connector's name matches `^[a-z0-9][a-z0-9_-]*$` (it appears only in error messages); `build_systems` entries are non-empty strings, matched exactly against the code host's build system.
- **D2** [gap] TECHNICAL-SPEC §13: `hint` is one line (no CR or LF), at most 200 characters, checked by the schema.
- **D3** [ambiguity] TECHNICAL-SPEC §13 "domains under the same rules as `egress.allow`": connector domains use `egress.allow`'s pattern and are also refused when they name a loopback or local host (`localhost`, `*.localhost`, `*.local`, `host.docker.internal`, `127.0.0.1`, `0.0.0.0`), which the runners would drop anyway. `egress.allow` itself is unchanged.
- **D4** [gap] TECHNICAL-SPEC §7.3: A connector's secrets are checked by `project validate` and trusted in the Keychain like a stage's, under the key `connectors.<name>.agent_secrets`.
- **D5** [gap] TECHNICAL-SPEC §7.3: When a connector secret has the same variable name as one of the address stage's own `agent_secrets`, the run reads it once; the values come from the same backend name either way.

## Verification

Repository checks; fake runner tests for both runner kinds. The live tier is T8 (#489).

## Risks and open questions

None.

## Outcome

_Filled in before shipping: what was done, deviations from this work plan's approach and why, follow-up issues filed. Details the specs should record go in Decisions, not here._
