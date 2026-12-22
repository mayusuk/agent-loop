#!/bin/bash
# Self-hosted macOS GitHub Actions runners in throwaway Tart VMs.
# See docs/SELF-HOSTED-RUNNER.md for the why, the setup steps and how to undo it.
#
#   tart-runner.sh setup               build the template VM (runner + tmux baked in)
#   tart-runner.sh run <loop>          loop: fresh VM -> one job -> delete VM (what launchd runs)
#   tart-runner.sh install [loop...]   add LaunchAgents that keep `run` going; running loops are left alone
#   tart-runner.sh remove <loop>       stop and remove one loop, and any job it is running
#   tart-runner.sh uninstall           stop and remove all loops
#   tart-runner.sh status              show agents, VMs and the runners GitHub sees
#
# A <loop> is owner/repo, or owner/repo:2 for a second loop on the same repo.
# The default is two loops for mayusuk/Focus.
#
# Each job gets its own VM cloned from the template and deleted afterwards, so
# nothing a job does (including a fork PR's code) survives into the next job.
# The host's GitHub token never enters a VM: a VM only gets a one-time
# registration token for its own ephemeral runner.
set -euo pipefail

# launchd's PATH has no Homebrew. Tests set TART_RUNNER_PATH to a directory of stubs,
# so that a missing stub fails instead of reaching the real tart, launchctl or gh.
export PATH="${TART_RUNNER_PATH:-$PATH:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin}"

BASE_IMAGE="${TART_RUNNER_BASE:-ghcr.io/cirruslabs/macos-tahoe-base:latest}"
TEMPLATE="${TART_RUNNER_TEMPLATE:-gh-runner-template}"
CPU="${TART_RUNNER_CPU:-4}"
MEMORY_MB="${TART_RUNNER_MEMORY_MB:-6144}"
LABELS="${TART_RUNNER_LABELS:-tart}"
DEFAULT_LOOPS="${TART_RUNNER_REPOS:-mayusuk/Focus mayusuk/Focus:2}"
MAX_LOOPS=2   # macOS allows at most 2 macOS VMs at once per Mac

INSTALL_DIR="$HOME/Library/Application Support/tart-runner"
LOG_DIR="$HOME/Library/Logs/tart-runner"
AGENT_PREFIX="com.${USER}.tart-runner"

log() { printf '%s %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*"; }
die() { log "error: $*" >&2; exit 1; }
slug() { printf '%s' "$1" | tr 'A-Z/' 'a-z-'; }

# Checks a <loop> argument and prints it in one spelling: slot 1 has no suffix.
parse_loop() {
  [[ "$1" =~ ^[^/:[:space:]]+/[^/:[:space:]]+(:[12])?$ ]] || die "not owner/repo or owner/repo:2: $1"
  printf '%s' "${1%:1}"
}
loop_repo() { printf '%s' "${1%:*}"; }

# Names a loop's VM, LaunchAgent and log. Slot 2 is told apart at the front: a
# "-2" at the end would also match slot 1's "<vm>-" prefix in
# remove_stale_runners.
loop_key() {
  case "$1" in
    *:2) printf 'slot2-%s' "$(slug "${1%:2}")" ;;
    *) slug "$1" ;;
  esac
}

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
  local repo=$1 vm=$2 id name
  gh api "repos/$repo/actions/runners" --paginate \
    -q '.runners[] | select(.status == "offline") | "\(.id) \(.name)"' 2>/dev/null |
    while read -r id name; do
      [[ "$name" == "$vm-"* ]] || continue
      gh api -X DELETE "repos/$repo/actions/runners/$id" >/dev/null 2>&1 && log "removed stale runner $id"
    done || true
}

# Builds under another name and swaps at the end: a running loop clones either the
# old template or the finished new one, and a failed build leaves the old one.
cmd_setup() {
  command -v tart >/dev/null || die "tart not installed (brew trust openai/tools && brew install openai/tools/tart)"
  command -v gh >/dev/null || die "gh not installed"
  local version url pid
  build="$TEMPLATE-new"   # global: the EXIT trap reads it
  version=$(gh api repos/actions/runner/releases/latest -q .tag_name | sed 's/^v//')
  url="https://github.com/actions/runner/releases/download/v${version}/actions-runner-osx-arm64-${version}.tar.gz"

  log "pulling $BASE_IMAGE (first time is ~25 GB)"
  tart pull "$BASE_IMAGE"

  log "building template $TEMPLATE (runner $version)"
  stop_and_delete "$build"   # left by an interrupted setup
  trap 'stop_and_delete "$build"' EXIT
  tart clone "$BASE_IMAGE" "$build"
  tart set "$build" --cpu "$CPU" --memory "$MEMORY_MB"
  tart run --no-graphics "$build" >/dev/null 2>&1 &
  pid=$!
  wait_for_vm "$build" || die "template VM did not come up"

  vexec "$build" "
    set -euo pipefail
    rm -rf ~/actions-runner && mkdir ~/actions-runner && cd ~/actions-runner
    curl -fsSL -o runner.tgz '$url'
    tar xzf runner.tgz && rm runner.tgz
    brew install tmux >/dev/null
    echo \"runner \$(./config.sh --version) / \$(tmux -V) / \$(sw_vers -productVersion)\"
  "
  tart stop "$build" --timeout 60 || true
  wait "$pid" 2>/dev/null || true
  trap - EXIT   # the build is finished: a failed swap must not delete it
  stop_and_delete "$TEMPLATE"
  tart rename "$build" "$TEMPLATE"
  log "template ready: $TEMPLATE"
}

cmd_run() {
  local loop repo vm vms token pid name
  loop=$(parse_loop "${1:?usage: tart-runner.sh run <owner/repo[:2]>}")
  repo=$(loop_repo "$loop")
  vm="runner-$(loop_key "$loop")"
  trap 'log "stopping"; stop_and_delete "$vm"; exit 0' TERM INT

  # Not piped into grep -q: that stops at the match, and under pipefail tart's
  # SIGPIPE would then read as "no template". Not a here-string either: that needs
  # a temporary file, so a full disk would read the same way.
  vms=$(tart list --quiet) || die "tart list failed"
  [[ $'\n'"$vms"$'\n' == *$'\n'"$TEMPLATE"$'\n'* ]] || die "no template VM $TEMPLATE; run: tart-runner.sh setup"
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
  local loop=$1 s label
  s=$(loop_key "$loop")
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
    <string>$loop</string>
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

loaded() { launchctl print "gui/$(id -u)/$1" >/dev/null 2>&1; }

# Stops an agent and waits until it is gone, so that its loop can't start
# another VM after the caller deletes the current one.
unload() {
  local label=$1 i
  launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
  for i in $(seq 1 60); do
    loaded "$label" || return 0
    sleep 1
  done
  die "$label is still stopping; try again"
}

installed_labels() {
  local plist
  for plist in "$HOME/Library/LaunchAgents/$AGENT_PREFIX".*.plist; do
    [ -e "$plist" ] && basename "$plist" .plist
  done
  return 0
}

# Never stops a loop: that would kill the job it is running.
cmd_install() {
  local args=("$@") loops=() arg loop label plist labels tmp
  [ ${#args[@]} -gt 0 ] || read -r -a args <<<"$DEFAULT_LOOPS"
  labels=$(installed_labels)
  for arg in "${args[@]}"; do
    loop=$(parse_loop "$arg")
    loops+=("$loop")
    labels+=$'\n'"$AGENT_PREFIX.$(loop_key "$loop")"
  done
  labels=$(printf '%s\n' "$labels" | sed '/^$/d' | sort -u)
  [ "$(printf '%s\n' "$labels" | wc -l)" -le "$MAX_LOOPS" ] ||
    die "macOS allows at most $MAX_LOOPS macOS VMs at once per Mac; remove a loop first. Installed and requested:"$'\n'"$labels"
  for loop in "${loops[@]}"; do
    label="$AGENT_PREFIX.$(loop_key "$loop")"
    if loaded "$label" && ! plist_for "$loop" | cmp -s - "$HOME/Library/LaunchAgents/$label.plist"; then
      die "$label is loaded with other settings; when it has no job, run: tart-runner.sh remove $loop, then install again"
    fi
  done

  mkdir -p "$INSTALL_DIR" "$LOG_DIR" "$HOME/Library/LaunchAgents"
  # Renamed into place: a running loop's bash is still reading the old file.
  tmp=$(mktemp "$INSTALL_DIR/.tart-runner.XXXXXX")
  cp "$0" "$tmp"
  chmod 0755 "$tmp"
  mv -f "$tmp" "$INSTALL_DIR/tart-runner.sh"

  for loop in "${loops[@]}"; do
    label="$AGENT_PREFIX.$(loop_key "$loop")"
    plist="$HOME/Library/LaunchAgents/$label.plist"
    if loaded "$label"; then
      log "$label is already loaded; left alone (it uses this script from its next start)"
      continue
    fi
    plist_for "$loop" >"$plist"
    launchctl bootstrap "gui/$(id -u)" "$plist"
    log "installed $label -> $LOG_DIR/$(loop_key "$loop").log"
  done
}

cmd_remove() {
  local loop label plist
  loop=$(parse_loop "${1:?usage: tart-runner.sh remove <owner/repo[:2]>}")
  label="$AGENT_PREFIX.$(loop_key "$loop")"
  plist="$HOME/Library/LaunchAgents/$label.plist"
  [ -e "$plist" ] || loaded "$label" || die "$label is not installed"
  unload "$label"
  rm -f "$plist"
  stop_and_delete "runner-$(loop_key "$loop")"
  log "removed $label"
}

cmd_uninstall() {
  local label
  for label in $(installed_labels); do
    unload "$label"
    rm -f "$HOME/Library/LaunchAgents/$label.plist"
    log "removed $label"
  done
  tart list --quiet 2>/dev/null | { grep '^runner-' || true; } | while read -r vm; do stop_and_delete "$vm"; done
}

cmd_status() {
  local plist label repo repos
  # The repos of the default and the installed loops, each listed once.
  repos=$({
    for repo in $DEFAULT_LOOPS; do loop_repo "$repo"; echo; done
    for label in $(installed_labels); do
      repo=$(sed -n '/<string>run</{n;s/.*<string>\(.*\)<.*/\1/p;}' "$HOME/Library/LaunchAgents/$label.plist")
      loop_repo "$repo"; echo
    done
  } | sed '/^$/d' | sort -u)
  echo "== LaunchAgents"
  for plist in "$HOME/Library/LaunchAgents/$AGENT_PREFIX".*.plist; do
    [ -e "$plist" ] || { echo "(none)"; break; }
    label=$(basename "$plist" .plist)
    printf '%s: %s\n' "$label" "$(launchctl print "gui/$(id -u)/$label" 2>/dev/null | awk '/^\tstate =/{print $3}' || echo 'not loaded')"
  done
  echo "== VMs"; tart list
  echo "== Runners GitHub sees"
  for repo in $repos; do
    gh api "repos/$repo/actions/runners" -q ".runners[] | \"$repo  \(.name)  \(.status)  busy=\(.busy)\"" 2>/dev/null || true
  done
  echo "== CI target (repo variable MACOS_RUNS_ON)"
  for repo in $repos; do
    printf '%s: %s\n' "$repo" "$(gh variable get MACOS_RUNS_ON -R "$repo" 2>/dev/null || echo 'unset (macos-latest)')"
  done
}

case "${1:-}" in
  setup) shift; cmd_setup "$@" ;;
  run) shift; cmd_run "$@" ;;
  install) shift; cmd_install "$@" ;;
  remove) shift; cmd_remove "$@" ;;
  uninstall) shift; cmd_uninstall "$@" ;;
  status) shift; cmd_status "$@" ;;
  *) sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
