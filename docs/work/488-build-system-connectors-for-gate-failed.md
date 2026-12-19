# Work plan: Build-system connectors for gate_failed runs

**Issue:** [#488](https://github.com/mayusuk/agent-loop/issues/488) (feature)
**Branch:** `issue/488-build-system-connectors-for-gate-failed`
**Base:** `origin/main @ 0da72df` (checked before branching)
**Status:** Done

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

- [x] Profile: connectors, schema and checks, with tests.
- [x] Wiring and `project validate` secrets, Keychain trust list.
- [x] Workflows: secrets, egress and hints for gate fix runs only, with fake runner tests under local and docker.
- [x] GETTING-STARTED §7 connector example.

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
- **D6** [gap] INTEGRATION-SPEC §4.2, §12.4: The starter handler's run facts show each failed gate's `run_ref` ("run `12`"), not only inside the GitHub Actions hint, so a connector's hint can refer to it. A fix to #487's prompt, found while writing the guide example.
- **D7** [gap] TECHNICAL-SPEC §7.3: Every connector whose build system appears among a run's failed gates is applied, in name order; their secrets and domains are added once each to the stage's and the profile's.
- **D5** [gap] TECHNICAL-SPEC §7.3: When a connector secret has the same variable name as one of the address stage's own `agent_secrets`, the run reads it once; the values come from the same backend name either way.

## Verification

Repository checks; fake runner tests for both runner kinds. The live tier is T8 (#489).

## Risks and open questions

None.

## Outcome

- `internal/profile`: `Connector` and `Profile.Connectors`; schema for `[connectors.<name>]`; checks for the built-in `github-actions`, a build system in two connectors, secret names and loopback or local hosts.
- `cmd/agent-loop`: connectors reach `workflows.Config`; `project validate` and the Keychain trust list include connector secrets.
- `internal/workflows`: a `gate_failed` address run gets the secrets and domains of the connectors serving its failed gates, and each gate its connector's hint; other runs are unchanged.
- `handlers`: the run facts show a failed gate's run reference (D6).
- GETTING-STARTED §7 "Let the coder read another build system", with a test that its example loads.
- Tests: profile reading and checks, validate (missing secret, bad connectors), wiring, Keychain names, fake runner tests under the local and docker runners, other runs, gates with no connector.
- The live tier wasn't run; T8 (#489) runs the live scenario.
