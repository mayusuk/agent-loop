#!/bin/sh
# Used by .github/workflows/release-gate.yml (release-gate plan T7, D1).
# Usage: scripts/release-gate-actions-secrets.sh [env-file]
# Logs gh in as the owner from AGENT_LOOP_GATE_OWNER_TOKEN, and, when env-file
# is given, writes the env-file secrets backend there (mode 600) from the
# AGENT_LOOP_GATE_* variables and the agent credential, CLAUDE_CODE_OAUTH_TOKEN
# and/or ANTHROPIC_API_KEY (the gate uses the token if both are set). The workflow passes the
# repository secrets in this step's environment only, never on a command
# line. A secret that is not set is left out, so the gate's preflight names it.
set -eu
umask 077

if [ -n "${AGENT_LOOP_GATE_OWNER_TOKEN:-}" ]; then
  printf '%s' "$AGENT_LOOP_GATE_OWNER_TOKEN" | gh auth login --with-token
fi
[ $# -ge 1 ] || exit 0
out=$1
: > "$out"
chmod 600 "$out"

# add NAME VALUE writes AGENT_LOOP_SECRET_<NAME>="<value>", the value escaped
# as the env-file backend reads it: \ and " escaped, newlines as \n.
add() {
  [ -n "$2" ] || return 0
  esc=$(printf '%s' "$2" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | awk 'NR>1{printf "\\n"} {printf "%s", $0}')
  printf 'AGENT_LOOP_SECRET_%s="%s"\n' "$1" "$esc" >> "$out"
}

add GITHUB_APP_CODER_APP_ID "${AGENT_LOOP_GATE_GITHUB_APP_CODER_APP_ID:-}"
add GITHUB_APP_CODER_PRIVATE_KEY "${AGENT_LOOP_GATE_GITHUB_APP_CODER_PRIVATE_KEY:-}"
add GITHUB_APP_REVIEWER_APP_ID "${AGENT_LOOP_GATE_GITHUB_APP_REVIEWER_APP_ID:-}"
add GITHUB_APP_REVIEWER_PRIVATE_KEY "${AGENT_LOOP_GATE_GITHUB_APP_REVIEWER_PRIVATE_KEY:-}"
add GITHUB_APP_LOOP_APP_ID "${AGENT_LOOP_GATE_GITHUB_APP_LOOP_APP_ID:-}"
add GITHUB_APP_LOOP_PRIVATE_KEY "${AGENT_LOOP_GATE_GITHUB_APP_LOOP_PRIVATE_KEY:-}"
add GATE_OWNER_TOKEN "${AGENT_LOOP_GATE_OWNER_TOKEN:-}"
add GATE_HUMAN_TOKEN "${AGENT_LOOP_GATE_HUMAN_TOKEN:-}"
add GATE_BOT_TOKEN "${AGENT_LOOP_GATE_BOT_TOKEN:-}"
add CLAUDE_CODE_OAUTH_TOKEN "${CLAUDE_CODE_OAUTH_TOKEN:-}"
add ANTHROPIC_API_KEY "${ANTHROPIC_API_KEY:-}"
