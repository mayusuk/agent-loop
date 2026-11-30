# Work plan: Add the Docker runner

**Issue:** [#164](https://github.com/mayusuk/agent-loop/issues/164) (feature)
**Branch:** `issue/164-add-the-docker-runner`
**Base:** `origin/main @ 0a2e5a3` (checked before branching)
**Status:** Done

## Summary

Adds `runners.Docker`, the `runner = "docker"` runner (TECHNICAL-SPEC T8–T10, §7.2, §7.3): one container per run from the stage's `image`, mounting only the run's tree and a per-run input and result directory, on a per-run network whose only way out is an egress proxy that allows the allowlist. Credentials reach the handler without entering the container's env, arguments, image or logs. The worker picks the runner by the stage's `runner` and advertises `docker` when the Docker daemon answers.

## Context

- TECHNICAL-SPEC T8, T9, T10, §6.4, §6.5 (kill the container on timeout or cancellation), §7.2 (docker row, reserved variables, caches, git identity, default allowlist), §7.3 (credential helper over a per-run socket, read token as `GH_TOKEN`, redaction).
- Plan `docs/plans/2026-11-25-v0-2-minter-materialise-and-multiple.md` T11 and the "Docker in CI" risk: unit tests use a fake `docker`, real containers only with `AGENT_LOOP_LIVE=1`.
- T10 (#163): the base image runs as `agent` (10001) with `git`, `node`, `claude`, `agent-loop-claude`; `stages.<s>.image` is required for `runner = "docker"` (work plan #163 D4, D5).
- `internal/runners/local.go` sets the reserved variables, caches and coder git identity; `credhelper.go` serves git credentials on a Unix socket. The run's tree is a `--shared` clone of a cache (`internal/workspace/git.go`), and the run directory (`internal/workflows/stage.go`) holds `input.json`, `result.json`, `out/` and `run.log`.
- Docker Desktop on macOS can't connect to a host Unix socket bind-mounted into a container (checked: `connect ENOTSUP`), and an `--internal` network has no route out and no external DNS (checked).

## Approach

- `internal/runners/docker.go`: `Docker` implements `ports.Runner` for `runner = "docker"`:
  1. Check the spec (image, command, absolute paths, time limit, extra variable names).
  2. Make the run's clone self-contained (D4) and point its credential helper at the in-container client.
  3. Make a per-run io directory with a copy of `input.json`, an empty `out/`, and the result path (D3).
  4. Create an `--internal` network, the egress proxy container (D5) and the handler container (D6, D7) with only the two mounts, copy the run's files into the containers through `docker cp` from stdin (D2), start the proxy and wait until it listens.
  5. `docker start -a` the handler, its output through the redactor into the run log; start the credential relay with `docker exec -i` (D1).
  6. At the time limit or cancellation, `docker kill` (TERM, then KILL after the grace); always remove both containers and the network (D8). Copy the result and `out/` back.
- `internal/runners/dockerfiles/`: the in-container scripts (entry, credential client, relay, egress proxy), embedded.
- `credhelper.go`: the answer logic is shared by the socket server and the relay.
- `runners.ByRunner` picks the local or docker runner by `RunSpec.Runner`; `RunSpec.Image` and `workflows.StageConfig.Image` carry the stage's image.
- `cmd/agent-loop`: the worker wires the docker runner and advertises `docker` when the daemon answers (D9).

## Steps

- [x] Docker runner, in-container scripts, shared credential answers, unit tests with a fake `docker`.
- [x] Runner selection, `RunSpec.Image`, worker wiring and the `docker` capability.
- [x] Live tests (`AGENT_LOOP_LIVE=1`): mounts, egress, credentials, timeout.

## Acceptance criteria

- T8: a docker run mounts only the worktree and the input and result directory, checked from the arguments the fake `docker` receives.
- T9: egress outside the allowlist fails in a live run, and the allowlist hosts are reachable.
- NFR-7 AC1: a handler that never exits is stopped at the time limit, with its container removed, and the item is escalated.
- NFR-4: no secret appears in the container's env, arguments or logs (redaction test).
- FR-14 AC2: a docker stage runs only on a worker that advertises `docker`.

## Decisions

- **D1** [ambiguity] TECHNICAL-SPEC §7.3: "a credential helper served by the worker over a per-run socket in the run's temp directory" is read as a socket in the container's temp directory (`/tmp/agent-loop/git.sock`), not a host socket bind-mounted in. A relay (`node`, from the image) listens on it and the worker answers each request over the relay's `docker exec -i` stdin and stdout; git's helper is a `node` client script in the container. The image must have `node` (the base image does). Why: Docker Desktop on macOS refuses connections to bind-mounted host sockets (`ENOTSUP`), and a mounted socket would be a third mount (T8).
- **D2** [gap] TECHNICAL-SPEC §7.3, NFR-4: the read token (`GH_TOKEN`) and the values of passed-on worker variables reach the handler through a 0600 file copied into the container by `docker cp` from stdin. The entry script sources it, deletes it and then runs the handler, so the handler's environment has `GH_TOKEN` (INTEGRATION-SPEC §3) but the container's configured env (`docker inspect`), the `docker` arguments and the image don't. The container uses `--log-driver none`, so Docker stores no copy of the handler's output; the run log goes through the redactor as in the local runner. Why: the issue requires no secret in the container's env or arguments, and `-e` or `--env-file` values are visible in `docker inspect`.
- **D3** [gap] TECHNICAL-SPEC §7.2 (docker: "the input and result directory"): the mounted input and result directory is a fresh per-run directory in the runner's temp root, mounted at its own path. It holds a read-only copy of `input.json`, the `out/` directory and the result path, which `AGENT_LOOP_INPUT`, `AGENT_LOOP_OUT` and `AGENT_LOOP_RESULT` name. After the run the runner copies the result file and `out/` (regular files and directories only; links and other files are skipped) to the spec's paths. Why: the worker's run directory also holds `run.log` and the worker's own files, which the local sandbox doesn't let a handler write either.
- **D4** [gap] TECHNICAL-SPEC §7.2: before a docker run, the run's clone is made self-contained (`git repack -a -d`, then its `objects/info/alternates` is removed), and its local `credential.helper` is set to the in-container client. Why: the clone shares the cache's objects through alternates, and the cache isn't mounted (T8).
- **D5** [gap] TECHNICAL-SPEC T9, §7.2: each run gets a Docker network created with `--internal` (no route out, no external DNS) and an egress proxy container from the stage's image, on that network under the alias `egress` and on the default `bridge`. The proxy (a `node` script, port 3128) allows `CONNECT` and plain HTTP only to a host the allowlist names: an exact name, or a subdomain for a `*.<domain>` entry, as in the Claude sandbox's allowlist; `LoopbackDomains` are refused even when listed. Every other request gets 403. The handler gets `HTTPS_PROXY`, `HTTP_PROXY`, `https_proxy` and `http_proxy` set to `http://egress:3128`, which the runner sets over any value the run's env gives, and `NO_PROXY` is not set. Why: Docker networks can't filter by domain, and the allowlist is domains (T9).
- **D6** [gap] TECHNICAL-SPEC §7.2 (caches, git identity), #163 D4: the container runs as the worker's uid and gid (`--user`), not the image's `agent` user, with `HOME=/tmp/agent-loop/home` and `TMPDIR=/tmp/agent-loop/tmp` inside the container's own filesystem, and the caches in that `TMPDIR`. Coder runs set the six git variables, with `GIT_CONFIG_GLOBAL=/tmp/agent-loop/gitconfig` (empty). The worker's `PATH`, `HOME` and the other inherited variables are not passed: the image provides them. A worker running as root (uid 0) is refused a docker run with "the docker runner won't run a handler as root", since `--user 0:0` would override the image's non-root user. Why: on Linux a file the handler writes in the tree must belong to the worker, which removes the tree; the caches stay inside the container and go with it.
- **D7** [gap] TECHNICAL-SPEC §7.2: containers run with `--init`, `--cap-drop ALL`, `--security-opt no-new-privileges` and the label `dev.agent-loop.run=<run id>`, and are named `al-<run id>` (characters other than letters, digits, `_`, `.` and `-` become `-`) with `-egress` for the proxy; the network has the container's name. `AGENT_LOOP_CLAUDE_SETTINGS` is not set: the container is the sandbox. Why: the specs name no flags; these drop privileges a handler doesn't need.
- **D8** [gap] TECHNICAL-SPEC §6.5: at the time limit or on cancellation the runner sends `docker kill -s TERM`, then `docker kill` after the grace (10 s by default, as the local runner), and the outcome is `TimedOut` with exit code -1. After every run, including a failed start, it runs `docker rm -f` on both containers and `docker network rm`, with a context that the run's cancellation doesn't end. A missing image is pulled by `docker create`. The runner's kill timer starts only when the handler's container starts, but the stage's limit (FR-16, the activity's StartToCloseTimeout, which also sets the handler's `input.json` deadline) already runs: the repack, the pull and the proxy's start count against it, so a slow pull can end the stage at StartToClose instead of through `TimedOut`, and it is escalated either way. Why: §6.5 says the container is killed but not how, nor when a pull counts.
- **D9** [ambiguity] TECHNICAL-SPEC §7.2 ("A host with Docker advertises the capability docker"): `agent-loop worker` adds `docker` to its `--capabilities` when `docker version` answers within 10 seconds. When `--capabilities` names `docker` and the daemon doesn't answer, the worker stops with an error before it polls. Why: a docker queue must only be polled by a host that can run containers (FR-14 AC2).
- **D10** [open] TECHNICAL-SPEC §7.2 ("Agents may use skip-permissions only here"): `agent-loop-claude` refuses to run without `AGENT_LOOP_CLAUDE_SETTINGS` unless given `--unsandboxed`, and never passes `--dangerously-skip-permissions`. Letting it skip permissions in a docker run needs a way for it to know it runs under the docker runner; that is handler work for a follow-up, tracked in #206 with how agent credentials reach a docker run.
- **D11** [open] TECHNICAL-SPEC §6.5: containers and networks left by a worker that died during a run are not removed by a later worker. They carry the `dev.agent-loop.run` label for a sweep. Tracked in #207.
- **D12** [gap] TECHNICAL-SPEC §7.2, §7.3: the limits and refusals a docker run applies, which the specs don't name: (a) the handler's entry script waits up to 30 s for the credential relay's socket, then exits 125 with "the run's credential helper didn't start"; (b) the egress proxy must listen within 15 s (`ProxyStartLimit`), or the run fails with "the egress proxy didn't start"; (c) git's credential client retries the socket for 30 s, each relay connection times out after 30 s, and a credential request is capped at 64 KiB; (d) a run whose env, pass-on or cache values contain a newline or NUL is refused ("variable X has a newline"), where the local runner accepts them, because the values reach the container through `--env` arguments and a shell-sourced file; (e) the image must have `sh` and `node` on its `PATH`; its own `ENTRYPOINT` is ignored, since the runner passes `--entrypoint sh` (handler) and `--entrypoint node` (proxy), and its `CMD` is replaced. Why: someone rebuilding from the sources would otherwise choose each value differently.
- **D13** [gap] TECHNICAL-SPEC T9, §7.2 (handlers must not reach the server's gateway or other local services): the egress proxy resolves an allowed name itself and refuses the request (403, "leads to a local address") when any address it resolves to, or an address literal, is loopback, private (RFC 1918), CGNAT, link-local (including 169.254.169.254), unique-local, unspecified, multicast or reserved, then connects to the address it checked, so a DNS-rebinding name can't lead to the Docker host or the LAN. An allowlist entry for a LAN host therefore never works under docker. The run's network is created with `com.docker.network.bridge.gateway_mode_ipv4=isolated` (and `_ipv6`), so on a Linux daemon (Docker 28.1 or later) the host has no address on it. Checked live on Docker Desktop 29.5: the handler reaches neither the worker's machine (a listener on every interface, through the gateway, the default bridge's gateway, Desktop's host address or `host.docker.internal`), nor a public address, nor DNS. Risk: on Docker Desktop the run network's `.1` still reaches listeners inside Desktop's Linux VM (Docker's own services only, not the Mac's); older Linux daemons ignore the option, and there the gateway is the machine itself, so services listening on all of its interfaces would be reachable.

## Verification

- `$WF verify --plan` (gofmt, vet, build, plans, race tests); `GOOS=linux go build ./...`; `CGO_ENABLED=0 GOOS=darwin go build ./...`.
- `AGENT_LOOP_LIVE=1 go test -run 'Docker|TestT9' ./internal/runners/` against Docker 29 with the base image built locally.

## Risks and open questions

- The in-container scripts need `node`; a project image that drops it can't run docker stages (D1).
- Docker's embedded DNS on an internal network answers only container names; a handler that ignores the proxy variables has no network at all, which is the intent.

## Outcome

- Added `runners.Docker` (`internal/runners/docker.go`) with its in-container scripts (`internal/runners/dockerfiles/`), `runners.ByRunner`, `RunSpec.Image` and `StageConfig.Image`. The worker wires the docker runner and advertises `docker` when the daemon answers (D9). The credential server's answer logic is shared with the relay.
- Unit tests use the test binary as a fake `docker`: T8 mounts, T9 network and proxy config, NFR-4 secrets, NFR-7 AC1 kill and removal, cancellation, refusals, the self-contained clone, and FR-14 AC2 runner selection and worker capability. Live tests (`AGENT_LOOP_LIVE=1`, image `agent-loop-base:dev`) passed against Docker 29.5 on Docker Desktop: github.com reachable, gitlab.com and a direct IP blocked, only the two mounts, `git credential fill` served the push token, `GH_TOKEN` set with no secrets file left, and a handler that ignores SIGTERM killed at its limit with nothing left behind.
- NFR-7 AC1's escalation: the docker runner returns the same `TimedOut` outcome as the local runner, which the existing stage and workflow tests escalate.
- No deviation from the approach. D10 (the handler skipping permissions under docker) and D11 (sweeping leftovers) go to the spec follow-up.
- Review round 1 (PR #203): R1 (the image's ENTRYPOINT, now overridden), R2 (unit tests for the proxy's rules), R3 (a live test that the handler can't go around the proxy; the network's gateway is isolated, D13), R4 (cleanup after a failed start), R5 (limits recorded as D12, and in GETTING-STARTED), R8 (resolved addresses checked, D13), R9 (a root worker refused, D6) and R10 (D8 reworded) led to changes. R6 and R7 (D10, D11) are follow-ups #206 and #207.
