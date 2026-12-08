package profile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var agentSecretRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// reservedHandlerEnv are the variables agent-loop already sets for a
// handler, or takes from the worker: the runner's own, the inherited ones,
// the default caches and the proxy variables. A stage's agent_secrets may
// not name one. internal/runners has a test that this list covers
// everything those runners set (TECHNICAL-SPEC §7.3, work plan #283 D2).
var reservedHandlerEnv = []string{
	"AGENT_LOOP_INPUT", "AGENT_LOOP_RESULT", "AGENT_LOOP_OUT", "AGENT_LOOP_CONTRACT",
	"AGENT_LOOP_CLAUDE_SETTINGS", "AGENT_LOOP_SANDBOX", "GH_TOKEN", "TMPDIR", "GIT_TERMINAL_PROMPT",
	"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL",
	"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "TZ",
	"GOCACHE", "XDG_CACHE_HOME", "GH_CONFIG_DIR", "PIP_CACHE_DIR", "GOMODCACHE", "CARGO_HOME",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY",
}

// ReservedHandlerEnv returns a copy of the variables agent_secrets may not
// name.
func ReservedHandlerEnv() []string { return slices.Clone(reservedHandlerEnv) }

// CheckAgentSecretName checks one name in a stage's agent_secrets: an
// upper-case environment variable name that agent-loop doesn't set itself.
func CheckAgentSecretName(n string) error {
	if !agentSecretRE.MatchString(n) {
		return fmt.Errorf("%q is not a variable name such as ANTHROPIC_API_KEY (^[A-Z][A-Z0-9_]*$)", n)
	}
	if slices.Contains(reservedHandlerEnv, n) || strings.HasPrefix(n, "AGENT_LOOP_") {
		return fmt.Errorf("%s is set by agent-loop for a handler and can't be an agent secret", n)
	}
	return nil
}

// AgentSecretName is the name of the secret in the backend that holds the
// value of variable n: the lower-case variable name, so ANTHROPIC_API_KEY
// is anthropic_api_key (TECHNICAL-SPEC §7.3).
func AgentSecretName(n string) string { return strings.ToLower(n) }
