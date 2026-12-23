# Work plan: Contract 1.2, `[environment]`, the base rule and `project check-environment`

**Issue:** [#517](https://github.com/mayusuk/agent-loop/issues/517) (feature), with [#515](https://github.com/mayusuk/agent-loop/issues/515) (feature)
**Branch:** `issue/517-contract-1-2-environment-input-and`
**Base:** `origin/main @ 1b4d29c`
**Status:** Draft

## Summary

Adds handler contract 1.2 (the `environment` input, the `environment_failed` mode and `environment_check`), and the profile's `[environment]` table with the base rule for its Dockerfile. `project validate` reports a broken rule, and the new `project check-environment` checks it without Docker, so a project can run it in its own CI.

## Context

- Specs, from #513 (PR #622): INTEGRATION-SPEC §2, §3.6, §4.2, §13; TECHNICAL-SPEC §7.2 "Project environments", §11, §13.
- The base rule is a security control: an agent may write the Dockerfile, and Docker builds what it reads there.
- #516 (build), #518 (`verifying`) and #519 (starter handler) build on this. No image is built and no check runs yet.
- Precedent for a contract minor: #483 (contract 1.1).

## Approach

- `contract/`: `Version` 1.2, the input types and schema, the result rules of §3.6 in `ValidateResult`, and `SupportsEnvironment(version)`.
- `internal/workflows`, `cmd/agent-loop/wire.go`: the worker writes `environment` for a docker run of a stage that declares 1.2 or later.
- `internal/profile/dockerfile.go`: `CheckDockerfile(content)` returns the base reference or a `*BaseRuleError` with the line. It parses with BuildKit's own parser. `Environment.Check(root)` applies the path rules and `CheckDockerfile` to a tree. The worker (#516) can call either.
- `cmd/agent-loop`: the validate codes and `project check-environment`.

## Steps

- [x] Contract 1.2: types, schema, result rules (#517)
- [x] The worker sends `environment` (#517)
- [ ] `[environment]` in the profile, and the base rule (#515)
- [ ] Validate codes and `project check-environment` (#515)
- [ ] Docs and changelog

## Acceptance criteria

- #517: 1.2 inputs with the new fields validate; 1.0 and 1.1 inputs never carry them. `environment_failed` without `environment_check` is invalid. Version negotiation reports 1.2 as supported.
- #515: a pinned tag or digest is accepted as the final stage, with any earlier `AS` stages. `:latest`, no tag, another repository, and a final `FROM` of a stage that doesn't end at the base are refused with `environment_base` and the line. `max_fixes` outside 1 to 10 and an empty `check` are errors. `check-environment` exits 0 or 1 without contacting Docker.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §12.4: `agent-loop init` goes on writing `contract = "1.1"`, no longer the core's own version. Why: `agent-loop-claude` handles 1.1 until #519, and a stage that declares 1.2 is sent `environment_failed` runs. #519 raises it.
- **D2** [gap] INTEGRATION-SPEC §3.6: the input schema also refuses the 1.2 fields in an input whose own `contract_version` is 1.0 or 1.1, an `implement` object on another stage, a non-empty answer list in `environment_failed` mode, and an `exit_code` that isn't above 0 when `step` is `check`. Why: §3.6 rules out each of them.
- **D3** [gap] TECHNICAL-SPEC §7.2 "Reading the Dockerfile": Docker versions the rule allows read some here-documents differently, so a `FROM` can be text to one and a stage to another. These are refused with `environment_base` on the instruction's line: a space after `<<` (a here-document only since Dockerfile 1.16), a name that isn't a plain word (optionally in quotes), and on the same line a `${...}` form other than the three allowed ones or a JSON list. Why: with `# syntax=docker/dockerfile:1.4`, or on Docker 23, the image could be built on another one than the check found.
- **D4** [gap] TECHNICAL-SPEC §7.2 "The frontend": every `# syntax=` in the block of `# name=value` lines at the top is checked, also after a name BuildKit doesn't know and when repeated. Why: the BuildKit in Docker 23 goes on past an unknown name and takes the last one, while newer ones stop at the first. For the same reason `# escape=` after another directive such as `# check=` is refused.
- **D5** [gap] TECHNICAL-SPEC §7.2 "Reading the Dockerfile": a `FROM` with a backslash or backtick left after line continuations, and a chain word with one or with a character that isn't ASCII, are refused. Why: versions read the escape differently there, and no valid image or stage name has one.
- **D6** [gap] TECHNICAL-SPEC §7.2: the Dockerfile is read with BuildKit's parser package (`github.com/moby/buildkit` v0.25.2), a new dependency. Why: a parser of our own would be one more reading that can differ from Docker's. v0.25.2 is the newest that needs no newer Go or gRPC than this module has.
- **D7** [gap] TECHNICAL-SPEC §11, §13: `environment_missing` is found when the profile is loaded, so a profile with a docker stage, no `image` and no `[environment]` still doesn't load in the server or the worker. `project validate` prints it with its own code instead of `profile`. `check-environment` prints it at `environment`.
- **D8** [gap] TECHNICAL-SPEC §13: `dockerfile` and `context` are cleaned (`./agent/` is `agent`) before use, and a backslash in one is refused. Why: §3.6 promises handlers paths with no leading `./`.

## Verification

Beyond the standard checks: `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

- A future Dockerfile frontend (the tags `1` and `latest` move) could read a file differently from the pinned parser.

## Outcome

_Filled in before shipping._
