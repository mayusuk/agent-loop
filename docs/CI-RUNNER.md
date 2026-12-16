# Self-hosted macOS CI runner

The `test (macos-latest)` job in `.github/workflows/ci.yml` runs on a self-hosted runner on the owner's Mac (Apple silicon) for a push to `main` and for a pull request from a branch of this repository. A pull request from a fork never runs there: it can edit the workflow file, so it runs on GitHub's `macos-latest`, and the repository requires approval for every outside contributor's workflow run. TECHNICAL-SPEC §14 ("Platform") is the rule; this page is the setup. The release workflow stays on GitHub-hosted runners.

## Set it up

1. Create a separate, standard macOS user account for the runner (for example `ci-runner`). It must have no access to the owner's Keychain or `~/.config/agent-loop`: never run the runner as the owner's user.
2. In that account, install the Xcode Command Line Tools (`xcode-select --install`). The tests need cgo, for `-race` and for the Keychain backend in `internal/secrets`.
3. In the repository's **Settings → Actions → Runners → New self-hosted runner**, choose macOS / ARM64 and follow the download and `./config.sh` steps in the runner account. When asked for extra labels, add `agent-loop-ci`. The runner then has the labels `self-hosted`, `macOS`, `ARM64` and `agent-loop-ci`, which the workflow asks for.
4. Install and start it as a service, so it runs without a login session:

   ```sh
   ./svc.sh install
   ./svc.sh start
   ```

   `./svc.sh status` shows whether it is running.

`actions/setup-go` downloads the Go version from `go.mod` into the runner's tool cache, so Go need not be installed by hand.

## When the Mac is asleep or off

Jobs for the macOS leg queue until the runner comes back online; GitHub does not move them to a hosted runner. A pull request's `test (macos-latest)` check stays pending meanwhile. Keep the Mac awake (for example **System Settings → Energy → Prevent automatic sleeping**) when CI must not wait.

## Fall back to GitHub-hosted macOS

Revert the `runs-on` expression in `.github/workflows/ci.yml` to `runs-on: ${{ matrix.os }}`. Every macOS job then runs on GitHub's `macos-latest` again, with the same job name. Update the TECHNICAL-SPEC §14 "Platform" row to match.
