# Work plan: Contract 1.2, `[environment]`, the base rule and `project check-environment`

**Issue:** [#517](https://github.com/mayusuk/agent-loop/issues/517) (feature), with [#515](https://github.com/mayusuk/agent-loop/issues/515) (feature)
**Branch:** `issue/517-contract-1-2-environment-input-and`
**Base:** `origin/main @ 1b4d29c`
**Status:** Done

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
- `internal/profile/dockerfile.go`: `CheckDockerfile(content)` returns the base reference or a `*BaseRuleError` with the line. It parses with BuildKit's own parser. `Environment.CheckTree(root)` applies the path rules and `CheckDockerfile` to a tree. The worker (#516) can call either.
- `cmd/agent-loop`: the validate codes and `project check-environment`.

## Steps

- [x] Contract 1.2: types, schema, result rules (#517)
- [x] The worker sends `environment` (#517)
- [x] `[environment]` in the profile, and the base rule (#515)
- [x] Validate codes and `project check-environment` (#515)
- [x] Docs and changelog

## Acceptance criteria

- #517: 1.2 inputs with the new fields validate; 1.0 and 1.1 inputs never carry them. `environment_failed` without `environment_check` is invalid. Version negotiation reports 1.2 as supported.
- #515: a pinned tag or digest is accepted as the final stage, with any earlier `AS` stages. `:latest`, no tag, another repository, and a final `FROM` of a stage that doesn't end at the base are refused with `environment_base` and the line. `max_fixes` outside 1 to 10 and an empty `check` are errors. `check-environment` exits 0 or 1 without contacting Docker.

## Decisions

- **D1** [gap] INTEGRATION-SPEC §12.4: `agent-loop init` goes on writing `contract = "1.1"`, no longer the core's own version. Why: `agent-loop-claude` handles 1.1 until #519, and a stage that declares 1.2 is sent `environment_failed` runs. #519 raises it.
- **D2** [gap] INTEGRATION-SPEC §3.6: the input schema also refuses the 1.2 fields in an input whose own `contract_version` is 1.0 or 1.1, an `implement` object on another stage, a non-empty answer list in `environment_failed` mode, and an `exit_code` that isn't above 0 when `step` is `check`. Why: §3.6 rules out each of them.
- **D3** [gap] TECHNICAL-SPEC §7.2 "Reading the Dockerfile": Docker versions the rule allows read some here-documents differently, so a `FROM` can be text to one and a stage to another. So a `RUN`, `COPY`, `ADD` or `ONBUILD` with `<<` anywhere in it must be in the plain form, or no line after its first may start with `FROM`. Otherwise it is refused with `environment_base` on its line. The plain form is `RUN`, `COPY` or `ADD` (also after `ONBUILD`) whose words, split at spaces and tabs, are only `<<NAME`, `<<'NAME'`, `<<"NAME"` (or with `<<-`), where `NAME` has letters, digits and `_` and doesn't start with a digit, and words of ASCII letters, digits and `_ . / : = , @ % + - & | ; >`. The search for `FROM` reads the raw text: any case, after spaces or tabs, split by continuations with either escape character, also with empty and comment lines in them, and also inside a here-document or a continued line. Why: a disagreement about a here-document matters only when it can hide or reveal a `FROM`. The check no longer works out how an odd form is read, because a mistake there let a file on another base pass (review R4 of PR #626). An odd form with no `FROM` after it, such as `<<< "text"` in the final stage, is accepted. The cost: an odd `<<` in an earlier stage is refused also where all versions agree, such as a quoted `1 << 3`, and so is one whose text has a line that starts with `from`, as in Python. The message says how to write it.
- **D4** [gap] TECHNICAL-SPEC §7.2 "The frontend": every `# syntax=` in the block of `# name=value` lines at the top is checked, also after a name BuildKit doesn't know and when repeated. Why: the BuildKit in Docker 23 goes on past an unknown name and takes the last one, while newer ones stop at the first. For the same reason `# escape=` after another directive such as `# check=` is refused.
- **D5** [gap] TECHNICAL-SPEC §7.2 "Reading the Dockerfile": in a file with "# escape=`", a `FROM` anywhere that has a backslash or backtick left in it is refused. Why: older versions still take the backslash as the escape character in a `FROM`'s flags, so they could read another stage name.
- **D6** [gap] TECHNICAL-SPEC §7.2: the Dockerfile is read with BuildKit's parser package (`github.com/moby/buildkit` v0.25.2), a new dependency. Why: a parser of our own would be one more reading that can differ from Docker's. v0.25.2 is the newest that needs no newer Go or gRPC than this module has. Docker moves on while it is pinned, so each new BuildKit release has to be compared with it (its `parser` and `shell` packages): v0.27 changed how directives are read (D13).
- **D7** [gap] TECHNICAL-SPEC §11, §13: `environment_missing` is found when the profile is loaded, so a profile with a docker stage, no `image` and no `[environment]` still doesn't load in the server or the worker. `project validate` prints it with its own code instead of `profile`. `check-environment` prints it at `environment`.
- **D8** [gap] TECHNICAL-SPEC §13: `dockerfile` and `context` are cleaned (`./agent/` is `agent`) before use, and a backslash in one is refused. Why: §3.6 promises handlers paths with no leading `./`.
- **D9** [gap] TECHNICAL-SPEC §11: the label check on a local pre-built `image` is built here. Why: §11 gives it to `project validate` as an error. `images/base/Dockerfile` sets the label since #514, but no published base image has it yet (0.5.0 is the newest). Until the image is rebuilt on the base image released with this version, `project validate` fails for a docker stage whose image is local, and so `project reload`, which refuses on any validate error, can't change any setting of that project. Its runs go on working.
- **D10** [gap] TECHNICAL-SPEC §7.2 "The frontend": a daemon version whose major number can't be read counts as too old. Why: an unknown daemon could read a here-document as instructions.
- **D11** [open] INTEGRATION-SPEC §3.6: the reason for an address fix that replied ends with "nothing was pushed", and the worker uses the same words. That is wrong when the run did push. The words are kept as specified.
- **D12** [open] INTEGRATION-SPEC §6.5: `records.schema.json` doesn't have the `environment_fix` event and the `environment_check_failed` reason yet. Neither #515 nor #517 names them, and #518 posts them.
- **D13** [gap] TECHNICAL-SPEC §7.2 "Reading the Dockerfile", "The frontend": characters that one reader takes for a space or a line end and another doesn't are refused with `environment_base` on their line. Anywhere in the file: text that isn't UTF-8, control characters except tab and the line end (so also a carriage return that isn't part of the line end), U+2028, U+2029, a byte order mark past the start, and a Unicode space (such as U+00A0) at either end of a line. A Unicode space elsewhere is refused before the value of a `# name=value` line at the top, and in an `ARG` before the first `FROM`. (Beside a `<<`, D3 covers it.) Only ASCII is allowed in an instruction's name, its flags and a whole `FROM`. The file is also refused when the parser's escape character isn't the one of the `# escape=` line the check saw. Other non-ASCII text is accepted, as in comments and `RUN` arguments. Why: BuildKit since v0.27 allows a Unicode space after the `#` of a directive and older versions don't, so a hidden `# escape=` changed which `FROM` was real (review R1 of PR #626). BuildKit also splits flags byte by byte, inside a letter such as `à`.

## Verification

Beyond the standard checks: `GOOS=linux go build ./...` and `CGO_ENABLED=0 GOOS=darwin go build ./...`.

## Risks and open questions

- A future Dockerfile frontend (the tags `1` and `latest` move) could read a file differently from the pinned parser. No test notices that: compare new BuildKit releases with it (D6).

## Outcome

Review round 1 (PR #626): R1 (D13, a hidden `# escape=`), R2 (what the label error blocks, D9) and R3 (advice for each refused here-document) were all valid and fixed. After R1, 44,000 generated files that the check accepts were read by the parsers of BuildKit v0.10.6, v0.12.5, v0.18.2, v0.27.1, v0.30.0 and v0.35.2. None gave other instructions or another `FROM` than v0.25.2 did.

Review round 2: R4 (a quote nested in `${...}` hid a here-document) was valid. The reading of odd forms is replaced by the rule in D3, which also settles R6 (a here-string with a space). R5 was only CI still running. Line continuations and `# escape=` were checked for the same weakness. BuildKit v0.10.6 to v0.35.2 have the same continuation code, and the top of the file is already limited to forms they read alike (D4, D13), so nothing changed there. The parsers of BuildKit v0.10.6, v0.12.5, v0.18.2, v0.25.2, v0.27.1, v0.30.0 and v0.35.2 read 148,005 generated files with odd here-documents: of the 28,179 the check accepts, none gave them different `FROM`s, while the check before this round accepted 230 that did. Another 399,972 files, also with odd directives and split `FROM`s, showed no difference either (13,030 accepted). Docker 29.5.2 builds R4's file on Alpine, and the check now refuses it.

As planned. Two things the approach didn't name:

- `core.Policy` has `Environment` and `MaxEnvironmentFixes` (§8.5 "Older items"), because §13 makes `environment.dockerfile` and `max_fixes` server settings. No rule reads them until #518.
- The branch includes #622's spec branch at 907ec7d, since `TestFR12AC5_ProfileEffectsMatchTheSpec` checks the new keys against §13's table.

For #516: `profile.CheckDockerfile(content)`, `Environment.CheckTree(root)`, `runners.DockerVersion`, `runners.DockerBuildsEnvironments` and `runners.DockerImageBaseLabel`. For #518: the worker sends `environment` only to a docker stage, so an `environment_failed` run under another runner still has to be given it, and `records.schema.json` needs the values in D12. For #519: raise `starterContract` in `cmd/agent-loop/init.go`.
