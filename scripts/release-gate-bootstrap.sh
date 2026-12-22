#!/usr/bin/env bash
# One-time setup and run of the release gate (docs/LIVE-SCENARIO.md,
# docs/RELEASING.md, issue #297), on the owner's Mac, from the repository root.
#
# Usage: scripts/release-gate-bootstrap.sh [step]
#
#   all       (default) every setup step in order, skipping what is done
#   prereqs   check gh, go, git, docker and temporal
#   accounts  record the OWNER, HUMAN and BOT logins
#   repos     create the two dummy repositories (stops at the app check the first time)
#   apps      register and install the coder, reviewer and loop GitHub Apps (--reinstall: open the install pages again)
#   people    invite HUMAN and BOT and accept the invitations with their tokens
#   claude    store tier 4's Claude credential: a subscription token (default) or an API key (alias: anthropic)
#   verify    run setup again: both repositories, apps and accounts must check out
#   actions   optional: the release-gate environment, its secrets and variables
#   run       build the base image and run every tier (hours); offer to post the status
#   help      this text
#
# Every step can be run again: it skips or refreshes what is already done.
# AGENT_LOOP_GATE_CONF_DIR moves ~/.config/agent-loop (the tests use it).
#
# Where things live:
#   ~/.config/agent-loop/release-gate.conf         the three logins (not secret)
#   ~/.config/agent-loop/release-gate.state        app installs you confirmed
#   ~/.config/agent-loop/runs/<time>-<commit>/     each run's report and result
#   ~/.config/agent-loop/release-gate.secrets.env  the gate's env-file secrets (mode 600):
#       the apps' IDs and keys, the HUMAN and BOT tokens and the Claude credential.
#   The OWNER token is never stored: it is read from `gh auth token` when needed.
# Secret values are read from hidden prompts or the GitHub API, passed on
# through pipes and the environment, and never put on a command line.
set -euo pipefail

SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
cd "$(dirname "${BASH_SOURCE[0]}")/.."
CONF_DIR="${AGENT_LOOP_GATE_CONF_DIR:-$HOME/.config/agent-loop}"
CONF="$CONF_DIR/release-gate.conf"
SECRETS="$CONF_DIR/release-gate.secrets.env"
STATE="$CONF_DIR/release-gate.state"     # steps done that the API can't check (app installs)
SANDBOX=agent-loop-sandbox
E2E=agent-loop-e2e-project
ROLES="coder reviewer loop"
IMAGE=agent-loop-base:dev
RUNS_DIR="$CONF_DIR/runs"   # each run's report and result, outside the work tree

say()  { printf '\n==> %s\n' "$*"; }
note() { printf '    %s\n' "$*"; }
die()  { printf '\nerror: %s\n' "$*" >&2; exit 1; }
pause() { printf '    Press Enter when done (Ctrl-C to stop) '; read -r _; }
ask() { # ask VAR "question" [default]
  local ans
  if [ -n "${3:-}" ]; then printf '    %s [%s]: ' "$2" "$3"; else printf '    %s: ' "$2"; fi
  read -r ans
  [ -n "$ans" ] || ans="${3:-}"
  printf -v "$1" '%s' "$ans"
}
ask_secret() { # ask_secret VAR "question": hidden input
  local ans
  printf '    %s (hidden): ' "$2"
  if [ -t 0 ]; then
    stty -echo || die "can't hide input on this terminal"
    trap 'stty echo; printf "\\n"; exit 130' INT TERM
    read -r ans || true
    stty echo
    trap - INT TERM
  else
    read -r ans || true # not a terminal: nothing is echoed
  fi
  printf '\n'
  printf -v "$1" '%s' "$ans"
}
yes_no() { local a; printf '    %s [y/N]: ' "$1"; read -r a; case "$a" in y|Y|yes) return 0;; *) return 1;; esac; }
open_url() {
  note "Opening $1"
  if command -v open >/dev/null 2>&1; then open "$1"; elif command -v xdg-open >/dev/null 2>&1; then xdg-open "$1"; fi
}

# --- the env-file secrets (the format internal/secrets/envfile.go reads) ----

# env_key NAME: the env-file key of a backend secret name, as secrets.EnvVar
# makes it: AGENT_LOOP_SECRET_ and the name upper-cased, every character that
# isn't a letter or digit turned into _.
env_key() { printf 'AGENT_LOOP_SECRET_%s' "$(printf '%s' "$1" | tr '[:lower:]' '[:upper:]' | tr -c 'A-Z0-9' '_')"; }

secrets_init() {
  mkdir -p "$CONF_DIR"
  chmod 700 "$CONF_DIR"
  [ -f "$SECRETS" ] || { (umask 077; : > "$SECRETS"); }
  chmod 600 "$SECRETS"
}

# put_secret NAME: stores stdin as the secret NAME, replacing an old value.
put_secret() {
  local key esc tmp
  secrets_init
  key=$(env_key "$1")
  esc=$(sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | awk 'NR>1{printf "\\n"} {printf "%s", $0}')
  [ -n "$esc" ] || die "refusing to store an empty $1"
  tmp=$(mktemp "$CONF_DIR/.secrets.XXXXXX")
  grep -v "^$key=" "$SECRETS" > "$tmp" || true
  printf '%s="%s"\n' "$key" "$esc" >> "$tmp"
  chmod 600 "$tmp"
  mv "$tmp" "$SECRETS"
}

# del_secret NAME: removes the secret NAME if it is stored.
del_secret() {
  local key tmp
  has_secret "$1" || return 0
  key=$(env_key "$1")
  tmp=$(mktemp "$CONF_DIR/.secrets.XXXXXX")
  grep -v "^$key=" "$SECRETS" > "$tmp" || true
  chmod 600 "$tmp"
  mv "$tmp" "$SECRETS"
}

has_secret() { [ -f "$SECRETS" ] && grep -q "^$(env_key "$1")=" "$SECRETS"; }

# get_secret NAME: prints the stored value, unescaped.
get_secret() {
  local key
  key=$(env_key "$1")
  awk -v k="$key" '
    index($0, k "=\"") == 1 {
      v = substr($0, length(k) + 3); v = substr(v, 1, length(v) - 1)
      out = ""
      for (i = 1; i <= length(v); i++) {
        c = substr(v, i, 1)
        if (c == "\\" && i < length(v)) {
          i++; d = substr(v, i, 1)
          if (d == "n") out = out "\n"; else out = out d
        } else out = out c
      }
      printf "%s", out
    }' "$SECRETS"
}

# --- config -------------------------------------------------------------------

load_conf() {
  # shellcheck disable=SC1090
  [ -f "$CONF" ] && . "$CONF"
  export AGENT_LOOP_GATE_OWNER="${AGENT_LOOP_GATE_OWNER:-}" AGENT_LOOP_GATE_HUMAN="${AGENT_LOOP_GATE_HUMAN:-}" AGENT_LOOP_GATE_BOT="${AGENT_LOOP_GATE_BOT:-}"
}
need_conf() {
  load_conf
  [ -n "$AGENT_LOOP_GATE_OWNER" ] && [ -n "$AGENT_LOOP_GATE_HUMAN" ] && [ -n "$AGENT_LOOP_GATE_BOT" ] ||
    die "the logins aren't recorded yet: run '$0 accounts' first"
}
owner_env() { # the owner token for the gate's tools, from gh, never stored
  local t
  t=$(gh auth token) || die "gh isn't logged in: run 'gh auth login'"
  export AGENT_LOOP_GITHUB_OWNER_TOKEN="$t"
  export "$(env_key gate/owner_token)=$t"
}

# --- steps --------------------------------------------------------------------

step_prereqs() {
  say "Step 0: tools"
  local missing=""
  for c in gh go git docker; do command -v "$c" >/dev/null 2>&1 || missing="$missing $c"; done
  [ -z "$missing" ] || die "install:$missing"
  gh auth status >/dev/null 2>&1 || die "gh isn't logged in: run 'gh auth login' (scopes repo, workflow)"
  docker info >/dev/null 2>&1 || die "Docker isn't running: start Docker Desktop"
  if ! command -v temporal >/dev/null 2>&1; then
    if command -v brew >/dev/null 2>&1 && yes_no "The temporal CLI is missing. Install it with 'brew install temporal'?"; then
      brew install temporal
    else
      die "install the temporal CLI (brew install temporal)"
    fi
  fi
  note "gh, go, git, docker and temporal are ready"
}

step_accounts() {
  say "Step 1: the three accounts"
  load_conf
  local me o h b
  me=$(gh api user --jq .login)
  note "OWNER is the account gh is logged in as, which holds both repositories."
  note "HUMAN and BOT are two other GitHub accounts you own (free accounts are fine). Create them first if you haven't:"
  note "  https://github.com/signup  (use a +alias of your email for each)"
  ask o "OWNER login" "${AGENT_LOOP_GATE_OWNER:-$me}"
  [ "$o" = "$me" ] || die "gh is logged in as $me, not $o: run 'gh auth login' as the owner"
  ask h "HUMAN login" "${AGENT_LOOP_GATE_HUMAN:-}"
  ask b "BOT login" "${AGENT_LOOP_GATE_BOT:-}"
  [ -n "$h" ] && [ -n "$b" ] || die "HUMAN and BOT are needed"
  [ "$h" != "$o" ] && [ "$b" != "$o" ] && [ "$h" != "$b" ] || die "OWNER, HUMAN and BOT must be three different accounts"
  for l in "$h" "$b"; do gh api "users/$l" --jq .login >/dev/null 2>&1 || die "no GitHub account $l"; done
  mkdir -p "$CONF_DIR"
  printf 'AGENT_LOOP_GATE_OWNER=%s\nAGENT_LOOP_GATE_HUMAN=%s\nAGENT_LOOP_GATE_BOT=%s\n' "$o" "$h" "$b" > "$CONF"
  note "saved to $CONF"
}

run_setup() { # run_setup: scripts/release-gate-setup.sh with the gate's secrets
  need_conf
  secrets_init
  owner_env
  scripts/release-gate-setup.sh --secrets env-file --secrets-file "$SECRETS"
}

step_repos() {
  say "Step 2: the dummy repositories ($SANDBOX, $E2E)"
  note "Setup creates them, seeds the e2e project and protects main. The first time, it stops at"
  note "the app and account checks: that's expected, the next steps fix those."
  if run_setup; then note "both repositories check out"; else note "setup stopped (expected until the apps and accounts are done)"; fi
}

# app_name ROLE: a unique app name (GitHub app names are global, at most 34 characters).
app_name() { printf 'agent-loop-gate-%s-%s' "$1" "$AGENT_LOOP_GATE_OWNER" | cut -c1-34 | sed 's/-*$//'; }

# html_escape: escapes stdin for an HTML attribute.
html_escape() { sed -e 's/&/\&amp;/g' -e 's/"/\&quot;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }

register_app() { # register_app ROLE
  local role=$1 name state page manifest url code row id slug
  name=$(app_name "$role")
  state=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  manifest=$(sed "s/\"name\": \"[^\"]*\"/\"name\": \"$name\"/" "tools/release-gate/manifests/$role.json" | tr -d '\n' | html_escape)
  page=$(mktemp -d)/create-$role.html
  cat > "$page" <<EOF
<!doctype html><meta charset="utf-8"><title>Create $name</title>
<p>Sending the $role app's manifest to GitHub...</p>
<form id="f" method="post" action="https://github.com/settings/apps/new?state=$state">
<input type="hidden" name="manifest" value="$manifest"></form>
<script>document.getElementById('f').submit()</script>
EOF
  say "Registering the $role app as $name"
  note "Your browser opens GitHub's 'Create GitHub App' page, filled in from tools/release-gate/manifests/$role.json."
  note "Check the name, click 'Create GitHub App'. GitHub then sends you to a page whose address ends in ?code=...&state=$state"
  open_url "file://$page"
  note "If GitHub refused the name or you closed the page, press Enter without a code to enter the app by hand."
  ask url "Paste that page's full address (or just the code)"
  if [ -z "$url" ]; then rm -f "$page"; manual_app "$role"; return; fi
  code=$(printf '%s' "$url" | sed -n 's/.*[?&]code=\([^&]*\).*/\1/p')
  [ -n "$code" ] || code=$url
  case "$url" in *state=*) printf '%s' "$url" | grep -q "state=$state" || die "the address doesn't carry this request's state; start the $role step again";; esac
  rm -f "$page"
  # The code converts once, within an hour, into the app's ID, slug and key.
  if row=$(gh api -X POST "app-manifests/$code/conversions" --jq '"\(.id) \(.slug) \(.pem|@base64)"'); then
    id=${row%% *}; row=${row#* }; slug=${row%% *}
    printf '%s' "$id" | put_secret "github-app/$role/app_id"
    printf '%s' "${row#* }" | base64 --decode | put_secret "github-app/$role/private_key"
    printf '%s' "$slug" | put_secret "github-app/$role/slug"
    note "stored the $role app's ID ($id) and private key"
  else
    note "GitHub refused the code (it works once, within an hour)."
    manual_app "$role"
  fi
}

# manual_app ROLE: stores an app created already (a code that didn't convert,
# or an app registered by hand): its ID, its slug and a private key file
# generated on its settings page.
manual_app() {
  local role=$1 id slug pem
  note "Open the app's settings page (https://github.com/settings/apps), note its App ID and the"
  note "name in its public link (github.com/apps/<slug>), and choose 'Generate a private key'."
  ask id "The $role app's App ID"
  case "$id" in ''|*[!0-9]*) die "an App ID is a number" ;; esac
  ask slug "The $role app's slug" "$(app_name "$role")"
  pem=$(ls -t "$HOME"/Downloads/*.private-key.pem 2>/dev/null | head -n 1 || true)
  ask pem "The private key file" "$pem"
  [ -f "$pem" ] && grep -q 'PRIVATE KEY' "$pem" || die "$pem isn't a private key file"
  printf '%s' "$id" | put_secret "github-app/$role/app_id"
  put_secret "github-app/$role/private_key" < "$pem"
  printf '%s' "$slug" | put_secret "github-app/$role/slug"
  note "stored the $role app's ID ($id) and private key; you can delete $pem now"
}

step_apps() {
  say "Step 3: the GitHub Apps (coder, reviewer, loop)"
  need_conf
  local role slug
  for role in $ROLES; do
    if has_secret "github-app/$role/app_id" && has_secret "github-app/$role/private_key"; then
      note "the $role app is already registered"
    else
      register_app "$role"
    fi
    if [ "${1:-}" != "--reinstall" ] && [ -f "$STATE" ] && grep -qx "installed $role" "$STATE"; then
      note "the $role app was installed (run '$0 apps --reinstall' to open its install page again)"
      continue
    fi
    slug=$(has_secret "github-app/$role/slug" && get_secret "github-app/$role/slug" || app_name "$role")
    say "Installing the $role app"
    note "Choose 'Only select repositories' and pick $SANDBOX and $E2E (nothing else). Then Install."
    open_url "https://github.com/apps/$slug/installations/new"
    pause
    secrets_init
    { [ -f "$STATE" ] && grep -vx "installed $role" "$STATE"; echo "installed $role"; } > "$STATE.tmp" || true
    mv "$STATE.tmp" "$STATE"
  done
}

accept_invites() { # accept_invites LOGIN TOKEN-SECRET-NAME
  local login=$1 tok ids
  tok=$(get_secret "$2")
  ids=$(GH_TOKEN=$tok gh api user/repository_invitations --jq \
    ".[] | select(.repository.full_name == \"$AGENT_LOOP_GATE_OWNER/$SANDBOX\" or .repository.full_name == \"$AGENT_LOOP_GATE_OWNER/$E2E\") | .id")
  for id in $ids; do GH_TOKEN=$tok gh api -X PATCH "user/repository_invitations/$id" >/dev/null; done
  note "$login: accepted $(printf '%s' "$ids" | grep -c . || true) invitation(s)"
}

store_token() { # store_token LOGIN SECRET-NAME
  local login=$1 name=$2 tok who
  if has_secret "$name"; then
    who=$(GH_TOKEN=$(get_secret "$name") gh api user --jq .login 2>/dev/null || true)
    if [ "$who" = "$login" ]; then note "$login's token is stored and works"; return; fi
    note "the stored token for $login doesn't work any more; replace it"
  fi
  note "Sign in to GitHub as $login and create a classic token with the 'repo' scope:"
  note "  https://github.com/settings/tokens/new?scopes=repo&description=agent-loop-release-gate"
  ask_secret tok "$login's token"
  who=$(GH_TOKEN=$tok gh api user --jq .login 2>/dev/null || true)
  [ "$who" = "$login" ] || die "that token belongs to '${who:-nobody}', not $login"
  printf '%s' "$tok" | put_secret "$name"
}

# invite_people: HUMAN with write and BOT with read on both repositories.
# A personal account's repositories have no read-only collaborators (GitHub
# refuses permission=pull there): every collaborator can write, so BOT gets
# write; the gate only needs BOT to have access.
invite_people() {
  local r bot_perm="" bot_level=write owner_type
  owner_type=$(gh api "users/$AGENT_LOOP_GATE_OWNER" --jq .type) || die "can't look up $AGENT_LOOP_GATE_OWNER on GitHub"
  if [ "$owner_type" = Organization ]; then
    bot_perm="-f permission=pull"; bot_level=read
  fi
  for r in "$SANDBOX" "$E2E"; do
    gh api "repos/$AGENT_LOOP_GATE_OWNER/$r" --jq .full_name >/dev/null 2>&1 || die "$r doesn't exist yet: run '$0 repos' first"
    gh api -X PUT "repos/$AGENT_LOOP_GATE_OWNER/$r/collaborators/$AGENT_LOOP_GATE_HUMAN" -f permission=push >/dev/null
    # shellcheck disable=SC2086
    gh api -X PUT "repos/$AGENT_LOOP_GATE_OWNER/$r/collaborators/$AGENT_LOOP_GATE_BOT" $bot_perm >/dev/null
  done
  note "invited $AGENT_LOOP_GATE_HUMAN (write) and $AGENT_LOOP_GATE_BOT ($bot_level) to both repositories"
}

step_people() {
  say "Step 4: the HUMAN and BOT accounts"
  need_conf
  store_token "$AGENT_LOOP_GATE_HUMAN" gate/human_token
  store_token "$AGENT_LOOP_GATE_BOT" gate/bot_token
  invite_people
  accept_invites "$AGENT_LOOP_GATE_HUMAN" gate/human_token
  accept_invites "$AGENT_LOOP_GATE_BOT" gate/bot_token
}

has_claude() { has_secret claude_code_oauth_token || has_secret anthropic_api_key; }

step_claude() {
  say "Step 5: the Claude credential (tier 4 runs agent-loop-claude with it)"
  local k kind
  if has_claude && ! yes_no "A credential is stored already. Replace it?"; then return; fi
  while :; do
    ask kind "Use a Claude subscription token or an Anthropic API key? (subscription/api)" subscription
    case "$kind" in
      subscription|sub|token) kind=subscription; break ;;
      api|key|anthropic) kind=api; break ;;
      *) note "answer 'subscription' or 'api' (not '$kind')" ;;
    esac
  done
  # Only one credential is kept: the gate prefers the token, so a stale one
  # would silently win over a newly stored key (or the reverse).
  case "$kind" in
    api)
      note "Create one at https://console.anthropic.com/settings/keys (tier 4 spends a few dollars a run)."
      ask_secret k "Anthropic API key"
      printf '%s' "$k" | put_secret anthropic_api_key
      del_secret claude_code_oauth_token
      ;;
    *)
      if command -v claude >/dev/null 2>&1 && yes_no "Run 'claude setup-token' now (you log in in the browser; it prints a token)?"; then
        claude setup-token || note "setup-token failed; run it yourself and paste the token below"
      else
        note "Run 'claude setup-token' in another terminal (it needs a Pro or Max plan) and copy the token."
      fi
      ask_secret k "Claude subscription token"
      printf '%s' "$k" | put_secret claude_code_oauth_token
      del_secret anthropic_api_key
      ;;
  esac
  note "stored"
}

step_anthropic() { step_claude; }

step_verify() {
  say "Step 6: check everything with setup"
  run_setup || die "setup still reports problems (above). Fix them and run '$0 verify' again"
  note "both repositories, the three apps and the two accounts check out"
}

step_actions() {
  say "Step 7 (optional): run the gate in GitHub Actions"
  need_conf
  local repo oid name akey val policies
  repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
  note "This sets up, on $repo: the 'release-gate' environment (deployments from main only, you as the"
  note "required reviewer), its secrets, and the three AGENT_LOOP_GATE_* repository variables."
  note "The owner token uploaded is gh's current token. A dedicated token with repo and workflow scopes is safer."
  yes_no "Go ahead?" || return 0
  oid=$(gh api user --jq .id)
  printf '{"reviewers":[{"type":"User","id":%s}],"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}' "$oid" |
    gh api -X PUT "repos/$repo/environments/release-gate" --input - >/dev/null
  # Not piped into grep -q: under pipefail, gh's SIGPIPE would read as "no policy".
  policies=$(gh api "repos/$repo/environments/release-gate/deployment-branch-policies" --jq '.branch_policies[].name') ||
    die "can't read the release-gate environment's branch policies"
  grep -qx main <<<"$policies" ||
    gh api -X POST "repos/$repo/environments/release-gate/deployment-branch-policies" -f name=main -f type=branch >/dev/null
  has_claude || die "no Claude credential is stored yet: run '$0 claude' first"
  for name in github-app/coder/app_id github-app/coder/private_key github-app/reviewer/app_id github-app/reviewer/private_key \
              github-app/loop/app_id github-app/loop/private_key gate/human_token gate/bot_token claude_code_oauth_token anthropic_api_key; do
    # The agent credential is either one: upload whichever is stored.
    case "$name" in claude_code_oauth_token|anthropic_api_key) has_secret "$name" || continue ;; esac
    has_secret "$name" || die "$name isn't stored yet: finish the setup steps first"
    akey=$(env_key "$name"); akey=${akey#AGENT_LOOP_SECRET_}
    case "$akey" in
      GITHUB_APP_*) akey=AGENT_LOOP_GATE_$akey ;;
      GATE_*) akey=AGENT_LOOP_$akey ;;
    esac
    get_secret "$name" | gh secret set "$akey" --env release-gate --repo "$repo"
  done
  # Mirror the local choice: a Claude credential that isn't stored here is
  # deleted from the environment, or an old token would still win there over
  # a newly uploaded key (#303). "Not found" means it was never uploaded.
  for name in claude_code_oauth_token anthropic_api_key; do
    has_secret "$name" && continue
    akey=$(env_key "$name"); akey=${akey#AGENT_LOOP_SECRET_}
    if ! err=$(gh secret delete "$akey" --env release-gate --repo "$repo" 2>&1); then
      case "$err" in
        *404*|*"Not Found"*|*"not found"*) ;;
        *) die "couldn't delete the old $akey from the release-gate environment: $err" ;;
      esac
    else
      note "deleted $akey from the release-gate environment (not stored here)"
    fi
  done
  gh auth token | gh secret set AGENT_LOOP_GATE_OWNER_TOKEN --env release-gate --repo "$repo"
  gh variable set AGENT_LOOP_GATE_OWNER --body "$AGENT_LOOP_GATE_OWNER" --repo "$repo"
  gh variable set AGENT_LOOP_GATE_HUMAN --body "$AGENT_LOOP_GATE_HUMAN" --repo "$repo"
  gh variable set AGENT_LOOP_GATE_BOT --body "$AGENT_LOOP_GATE_BOT" --repo "$repo"
  note "done. Dispatch it with: gh workflow run release-gate.yml -f ref=<commit>  (docs/RELEASING.md)"
}

step_run() {
  say "Run the release gate (--release minor by default: tiers 0, 1, 2, 4; --release major adds tier 3; tiers 3 and 4 take hours)"
  need_conf
  secrets_init
  [ -z "$(git status --porcelain)" ] || die "the work tree has changes: a dirty run never passes. Commit or stash them first"
  note "commit under test: $(git rev-parse --short HEAD) ($(git rev-parse --abbrev-ref HEAD))"
  note "building $IMAGE from this commit for tier 4's Docker runner"
  # Without the layer cache, so the gate builds what the base-image workflow
  # will: a cached layer hid a pinned version its source no longer serves
  # (#451 D3).
  docker build --pull --no-cache -t "$IMAGE" -f images/base/Dockerfile .
  owner_env
  local out keep=""
  out="$RUNS_DIR/$(date +%Y%m%d-%H%M%S)-$(git rev-parse --short HEAD)"
  mkdir -p "$out"
  command -v caffeinate >/dev/null 2>&1 && keep="caffeinate -i"
  if $keep scripts/release-gate.sh --secrets env-file --secrets-file "$SECRETS" --docker-image "$IMAGE" --out "$out" "$@"; then
    note "report: $out/release-gate-report.md"
    if [ $# -eq 0 ] && yes_no "Every tier passed. Post the release-gate status on $(git rev-parse --short HEAD)?"; then
      go run ./tools/release-gate status --post --dir "$out"
    fi
  else
    note "the gate failed: read $out/release-gate-report.md"
    return 1
  fi
}

step_all() {
  step_prereqs
  load_conf
  if [ -n "$AGENT_LOOP_GATE_OWNER" ] && [ -n "$AGENT_LOOP_GATE_HUMAN" ] && [ -n "$AGENT_LOOP_GATE_BOT" ]; then
    say "Step 1: the three accounts"; note "recorded in $CONF (run '$0 accounts' to change them)"
  else
    step_accounts
  fi
  step_repos
  step_apps
  step_people
  if has_claude; then say "Step 5: the Claude credential"; note "stored"; else step_claude; fi
  step_verify
  step_actions
  say "Setup is done. Run the gate with: $0 run"
}

usage() { sed -n '2,/^set -euo/p' "$SELF" | sed -e '$d' -e 's/^# \{0,1\}//'; }

main() {
  local step=${1:-all}
  [ $# -gt 0 ] && shift
  case "$step" in
    all) step_all ;;
    prereqs) step_prereqs ;;
    accounts) step_accounts ;;
    repos) step_repos ;;
    apps) step_apps "$@" ;;
    people) step_people ;;
    claude) step_claude ;;
    anthropic) step_claude ;;
    verify) step_verify ;;
    actions) step_actions ;;
    run) step_run "$@" ;;
    help|-h|--help) usage ;;
    *) usage >&2; exit 2 ;;
  esac
}

# Sourced (by tools/release-gate's test), it only defines the functions.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then main "$@"; fi
