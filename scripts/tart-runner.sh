#!/bin/bash
# Self-hosted macOS GitHub Actions runners in throwaway Tart VMs.
# See docs/SELF-HOSTED-RUNNER.md for the why, the setup steps and how to undo it.
#
#   tart-runner.sh setup               build the template VM (runner + tmux baked in)
#   tart-runner.sh run <owner/repo>    loop: fresh VM -> one job -> delete VM (what launchd runs)
#   tart-runner.sh install [repo...]   install LaunchAgents that keep `run` going for each repo
#   tart-runner.sh uninstall           remove the LaunchAgents and stop the loops
#   tart-runner.sh status              show agents, VMs and the runners GitHub sees
#
# Each job gets its own VM cloned from the template and deleted afterwards, so
# nothing a job does (including a fork PR's code) survives into the next job.
# The host's GitHub token never enters a VM: a VM only gets a one-time
# registration token for its own ephemeral runner.
set -euo pipefail

export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

BASE_IMAGE="${TART_RUNNER_BASE:-ghcr.io/cirruslabs/macos-tahoe-base:latest}"
TEMPLATE="${TART_RUNNER_TEMPLATE:-gh-runner-template}"
CPU="${TART_RUNNER_CPU:-4}"
MEMORY_MB="${TART_RUNNER_MEMORY_MB:-6144}"
LABELS="${TART_RUNNER_LABELS:-tart}"
DEFAULT_REPOS="${TART_RUNNER_REPOS:-mayusuk/agent-loop mayusuk/Focus}"

INSTALL_DIR="$HOME/Library/Application Support/tart-runner"
LOG_DIR="$HOME/Library/Logs/tart-runner"
AGENT_PREFIX="com.${USER}.tart-runner"

log() { printf '%s %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*"; }
die() { log "error: $*" >&2; exit 1; }
slug() { printf '%s' "$1" | tr '/A-Z' '-a-z'; }

# Runs a command in the VM's login shell as the image's admin user.
vexec() { local vm=$1; shift; tart exec "$vm" /bin/bash -lc "$*"; }

wait_for_vm() {
  local vm=$1 i
  for i in $(seq 1 90); do
    if vexec "$vm" true >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  return 1
}

stop_and_delete() {
  local vm=$1
  tart stop "$vm" --timeout 20 >/dev/null 2>&1 || true
  tart delete "$vm" >/dev/null 2>&1 || true
}

# An ephemeral runner whose VM died before it took a job stays registered,
# offline. Deregister those of this loop so they don't pile up on GitHub.
remove_stale_runners() {
  local repo=$1 vm=$2 id
  gh api "repos/$repo/actions/runners" --paginate \
    -q ".runners[] | select(.status == \"offline\" and (.name | startswith(\"$vm-\"))) | .id" 2>/dev/null |
    while read -r id; do
      gh api -X DELETE "repos/$repo/actions/runners/$id" >/dev/null 2>&1 && log "removed stale runner $id"
    done || true
}

cmd_setup() {
  command -v tart >/dev/null || die "tart not installed (brew trust openai/tools && brew install openai/tools/tart)"
  command -v gh >/dev/null || die "gh not installed"
  local version url pid
  version=$(gh api repos/actions/runner/releases/latest -q .tag_name | sed 's/^v//')
  url="https://github.com/actions/runner/releases/download/v${version}/actions-runner-osx-arm64-${version}.tar.gz"

  log "pulling $BASE_IMAGE (first time is ~25 GB)"
  tart pull "$BASE_IMAGE"

  log "building template $TEMPLATE (runner $version)"
  stop_and_delete "$TEMPLATE"
  tart clone "$BASE_IMAGE" "$TEMPLATE"
  tart set "$TEMPLATE" --cpu "$CPU" --memory "$MEMORY_MB"
  tart run --no-graphics "$TEMPLATE" >/dev/null 2>&1 &
  pid=$!
  trap 'tart stop "$TEMPLATE" >/dev/null 2>&1 || true' EXIT
  wait_for_vm "$TEMPLATE" || die "template VM did not come up"

  vexec "$TEMPLATE" "
    set -euo pipefail
    rm -rf ~/actions-runner && mkdir ~/actions-runner && cd ~/actions-runner
    curl -fsSL -o runner.tgz '$url'
    tar xzf runner.tgz && rm runner.tgz
    brew install tmux >/dev/null
    echo \"runner \$(./config.sh --version) / \$(tmux -V) / \$(sw_vers -productVersion)\"
  "
  tart stop "$TEMPLATE" --timeout 60 || true
  wait "$pid" 2>/dev/null || true
  trap - EXIT
  log "template ready: $TEMPLATE"
}

cmd_run() {
  local repo=${1:?usage: tart-runner.sh run <owner/repo>}
  local vm token pid name
  vm="runner-$(slug "$repo")"
  trap 'log "stopping"; stop_and_delete "$vm"; exit 0' TERM INT

  tart list --quiet 2>/dev/null | grep -qx "$TEMPLATE" || die "no template VM $TEMPLATE; run: tart-runner.sh setup"
  log "runner loop for $repo (vm $vm, labels self-hosted,macOS,ARM64,$LABELS)"

  while true; do
    stop_and_delete "$vm"   # a VM left by a crash or a reboot
    remove_stale_runners "$repo" "$vm"

    # After a wake the network can take a while to come back.
    if ! token=$(gh api -X POST "repos/$repo/actions/runners/registration-token" -q .token 2>/dev/null); then
      log "no registration token (offline?); retrying in 60s"
      sleep 60
      continue
    fi

    tart clone "$TEMPLATE" "$vm"
    tart run --no-graphics "$vm" >/dev/null 2>&1 &
    pid=$!
    if ! wait_for_vm "$vm"; then
      log "VM did not come up; recreating"
      kill "$pid" 2>/dev/null || true
      sleep 10
      continue
    fi

    name="$vm-$(date +%Y%m%d-%H%M%S)"
    log "registered $name, waiting for a job"
    vexec "$vm" "cd ~/actions-runner &&
      ./config.sh --unattended --ephemeral --replace --url 'https://github.com/$repo' \
        --token '$token' --name '$name' --labels '$LABELS' >/dev/null &&
      ./run.sh" || log "runner exited with status $?"
    log "job done; discarding VM"
    stop_and_delete "$vm"
    wait "$pid" 2>/dev/null || true
    sleep 2
  done
}

plist_for() {
  local repo=$1 s label
  s=$(slug "$repo")
  label="$AGENT_PREFIX.$s"
  cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$label</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/bash</string>
    <string>$INSTALL_DIR/tart-runner.sh</string>
    <string>run</string>
    <string>$repo</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>TART_RUNNER_TEMPLATE</key><string>$TEMPLATE</string>
    <key>TART_RUNNER_LABELS</key><string>$LABELS</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>30</integer>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
  <key>ProcessType</key><string>Background</string>
  <key>StandardOutPath</key><string>$LOG_DIR/$s.log</string>
  <key>StandardErrorPath</key><string>$LOG_DIR/$s.log</string>
</dict>
</plist>
EOF
}

cmd_install() {
  local repos=("$@") repo label plist
  [ ${#repos[@]} -gt 0 ] || read -r -a repos <<<"$DEFAULT_REPOS"
  [ ${#repos[@]} -le 2 ] || die "macOS allows at most 2 macOS VMs at once per Mac; got ${#repos[@]} repos"
  mkdir -p "$INSTALL_DIR" "$LOG_DIR" "$HOME/Library/LaunchAgents"
  install -m 0755 "$0" "$INSTALL_DIR/tart-runner.sh"
  for repo in "${repos[@]}"; do
    label="$AGENT_PREFIX.$(slug "$repo")"
    plist="$HOME/Library/LaunchAgents/$label.plist"
    plist_for "$repo" >"$plist"
    launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
    launchctl bootstrap "gui/$(id -u)" "$plist"
    log "installed $label -> $LOG_DIR/$(slug "$repo").log"
  done
}

cmd_uninstall() {
  local plist label
  for plist in "$HOME/Library/LaunchAgents/$AGENT_PREFIX".*.plist; do
    [ -e "$plist" ] || continue
    label=$(basename "$plist" .plist)
    launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
    rm -f "$plist"
    log "removed $label"
  done
  tart list --quiet 2>/dev/null | grep '^runner-' | while read -r vm; do stop_and_delete "$vm"; done
}

cmd_status() {
  local plist label repo
  echo "== LaunchAgents"
  for plist in "$HOME/Library/LaunchAgents/$AGENT_PREFIX".*.plist; do
    [ -e "$plist" ] || { echo "(none)"; break; }
    label=$(basename "$plist" .plist)
    printf '%s: %s\n' "$label" "$(launchctl print "gui/$(id -u)/$label" 2>/dev/null | awk '/^\tstate =/{print $3}' || echo 'not loaded')"
  done
  echo "== VMs"; tart list
  echo "== Runners GitHub sees"
  for repo in $DEFAULT_REPOS; do
    gh api "repos/$repo/actions/runners" -q ".runners[] | \"$repo  \(.name)  \(.status)  busy=\(.busy)\"" 2>/dev/null || true
  done
  echo "== CI target (repo variable MACOS_RUNS_ON)"
  for repo in $DEFAULT_REPOS; do
    printf '%s: %s\n' "$repo" "$(gh variable get MACOS_RUNS_ON -R "$repo" 2>/dev/null || echo 'unset (macos-latest)')"
  done
}

case "${1:-}" in
  setup) shift; cmd_setup "$@" ;;
  run) shift; cmd_run "$@" ;;
  install) shift; cmd_install "$@" ;;
  uninstall) shift; cmd_uninstall "$@" ;;
  status) shift; cmd_status "$@" ;;
  *) sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
