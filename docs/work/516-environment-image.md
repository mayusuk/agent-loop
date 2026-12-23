# Work plan: Build and cache the environment image in the docker runner

**Issue:** [#516](https://github.com/mayusuk/agent-loop/issues/516) (feature)
**Branch:** `issue/516-environment-image`
**Base:** `origin/main @ 53dde75`, with `issue/517-contract-1-2-environment-input-and` (PR #626) merged in
**Status:** Done

## Summary

A docker stage with no `image` runs in the project's environment: the worker builds the Dockerfile that `[environment]` names, keeps the image under a name made from its content, and refuses any image that lacks the base label.

## Context

- Spec: TECHNICAL-SPEC §7.2 "Project environments", §6.5 (time limit), §7.3 (tokens), §8.3 (trust), §8.5 "What failed means". Plan: `docs/plans/2026-12-20-per-project-container-environments.md`, T4.
- An agent may write the Dockerfile and the context, so the build is a security boundary: the bytes that were checked must be the bytes that Docker builds, with no secret within reach.
- #518 calls the build for the environment check.

## Approach

- `internal/ports`: `EnvironmentBuilder.BuildEnvironment(ctx, EnvironmentBuild) (image, error)`. An `*EnvironmentError` is the change's fault; any other error is the host's.
- `internal/runners/docker_build.go`: hash, private copy, base rule on the copy, daemon version, base image, proxy, `docker build`, label check. One build per name at a time.
- `internal/runners/docker.go`: the label check before every run.
- `internal/workflows/environment.go`: which commit a stage's environment is built from, before the run's tokens are issued.
- `internal/core/trust.go`: a review in a project with an environment asks for the trust check.
- `internal/ports`, both adapters: `TrustReport.Head`, the head the check was made on (conformance C10).

## Steps

- [x] The build and the label check in the runner
- [x] The worker builds for docker stages with no image
- [x] The trust check before a review
- [x] Docs and changelog

## Acceptance criteria

- The same Dockerfile and context build once. Changing either one builds a new tag, and the old tag is left alone.
- Two concurrent runs needing the same missing tag cause one build.
- A run whose image lacks the label fails before the handler starts, with "image <ref> doesn't extend the agent-loop base image".
- No `AGENT_LOOP_SECRET_*`, token or agent secret reaches `docker build`'s arguments or environment (unit test on the built command line).
- A build failure fails the run with the build's last lines in the run log.

## Decisions

- **D1** [gap] TECHNICAL-SPEC §7.2 "The context": the worker copies the Dockerfile and the context's files to a private directory, checks the base rule on that copy, hashes the bytes as it writes them, and builds from it. The Dockerfile there has an ignore file of its own with only a comment. Why: nothing that happens to the tree after the check can change the build, and Docker must not apply a second ignore file to files that were hashed.
- **D2** [gap] TECHNICAL-SPEC §7.2 "The context": an ignore file that is a symbolic link or isn't a regular file, or that has a pattern Docker can't read, fails the build as the change's fault. Why: the spec names neither, and following a link could read another file than the one reviewed.
- **D3** [gap] TECHNICAL-SPEC §8.5 "What failed means": a missing `buildx` plugin, and a daemon that no longer answers after a failed pull or build, are faults of the host. Why: no change to the Dockerfile fixes them, and they would use up environment fixes.
- **D4** [gap] TECHNICAL-SPEC §7.2 "The label check": containers are created with `--pull never`, and an `agent-loop-env/...` image that is gone is never pulled. Why: `docker create` would otherwise pull an image whose label nobody read, and a public registry could hold someone else's image of that name.
- **D5** [gap] TECHNICAL-SPEC §6.5: a handler run whose build meets a fault of the host counts as a crash, so it is made again with the same attempt, up to 3 times. Why: §7.2 calls it a fault of the host, not of the change, and §8.5 treats the environment check's the same way.
- **D6** [gap] TECHNICAL-SPEC §8.3: a review asks for the trust check in every project with `[environment]`, also when its stage runs elsewhere. Why: the core knows only that the project has an environment. The check costs one read, and an untrusted commit would stop the item before its merge anyway.
- **D7** [open] TECHNICAL-SPEC §8.3: an implement run whose branch has commits but no change is `failed`, and nothing is built. Why: the check for such a branch is `CodeHost.TrustBranch`, which INTEGRATION-SPEC §9.8 gives to #518, and nothing may be built from an unchecked commit. #518 replaces the refusal in `refusedTree`.
- **D8** [gap] TECHNICAL-SPEC §8.3: the worker makes the trust check itself, after the tree is ready, before every environment build, whatever the workflow checked. The report names the head it checked (`TrustReport.Head`), and only a report on the tree's own commit lets it be built. An untrusted commit goes to the core as `TrustRefused` and escalates the item, also when the item's policy has no environment, so every run on a change carries the owner's approved commits. When the change's head is another commit than the tree's, the run ends with the new event `RunMoved` and starts again with that head and the same attempt; a review reads that head's gates first. When the code host still reports an older head than the branch's tip, the check is made up to 3 times, and then the run counts as a crash. Why: §8.3 says what must happen but not how the worker learns which commit was checked, or what a late code host means.
- **D9** [gap] TECHNICAL-SPEC §7.2 "The proxy hint": the proxy writes each host to the log once, not once per request. Why: a build can make thousands of requests to one mirror.
- **D10** [gap] TECHNICAL-SPEC §7.2 "The context": an ignore file may have at most 256 KiB and 1,000 patterns. A larger one fails the build as the change's fault. Why: every pattern is matched against every path, in the worker that serves all projects, so a small file could use up its memory and time.
- **D11** [gap] TECHNICAL-SPEC §7.2 "The context": two names of a commit that are one name on the worker's file system, such as `a` and `A` where case doesn't count, fail the build as the change's fault. Why: the build would get other files than the ones hashed, and one of the names could be a symbolic link that leads out of the private copy.
- **D12** [gap] TECHNICAL-SPEC §7.2 "How it is built": a build's private directory has the worker's instance ID in its name. The sweep removes those of an instance whose lock file proves its process gone, and that lock file goes only after them. Why: §7.2 says the Docker config directory is deleted afterwards, which a killed worker can't do itself.
- **D13** [gap] TECHNICAL-SPEC §10 (`stage_runs`): a run that ended before its handler because of D8 has the result `untrusted` or `head_moved`. Why: `worker_lost` would be wrong, since the worker answered.

## Verification

Beyond the standard checks: `GOOS=linux go build ./...`, `CGO_ENABLED=0 GOOS=darwin go build ./...`, and `AGENT_LOOP_LIVE=1 go test -run TestLiveD53 ./internal/runners`, which builds, runs and stops real environments.

## Risks and open questions

- The mode `environment_failed` doesn't run yet. When its failed step was `build`, the run must use the base tip's environment (§7.2): #518 can take the path that a mint takes in `environmentImage`.

## Outcome

As planned. The tree is now prepared before a run's tokens are issued, for every stage: the workspace uses its own token.

Review round 1 (PR #629): R1 to R9 led to changes: the checked head in the trust report (R1), refusals and moved heads that follow §8.3 instead of failing the run (R2, R3, D8 rewritten), the copy's names (R4, D11), the ignore file's limits (R5, D10), the tests that were missing (R6, R7), the sweep of build directories (R8, D12) and a linked path that counted as no Dockerfile (R9). R10 needed no change. Directories named `al-io-*`, which every docker run makes, still stay after a killed worker; that is older than this change.

For #518: call `Activities.Environments.BuildEnvironment` with the fresh tree and the check's log path. `errors.As` to `*ports.EnvironmentError` is a failed check with step `build`; any other error is no answer.
