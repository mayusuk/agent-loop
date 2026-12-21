package claude

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// AgentFlags are the claude flags a stage may pass after "--" in its
// command, each with a value (TECHNICAL-SPEC §7.2 "Agent flags",
// agent-loop 0.5.0 plan D10). Every other flag, including every one that
// sets permissions, settings, tools, directories, MCP servers, plugins,
// sessions or the output format, is refused, so no profile edit can
// weaken the sandbox. Adding a flag here needs a handler release.
var AgentFlags = []string{"--model", "--fallback-model", "--effort", "--append-system-prompt"}

// CheckAgentArgs checks the arguments a stage passes to claude: each is
// an allowed flag with its value, as "--flag value" or "--flag=value",
// and each flag is given at most once. A "--flag value" value must not be
// empty or start with "-", and a "--flag=value" value must not be empty
// (work plan #479 D1, D2). The error names the argument.
func CheckAgentArgs(args []string) error {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, value, hasValue := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") || a == "--" || !slices.Contains(AgentFlags, name) {
			return fmt.Errorf("claude flag %q isn't allowed (allowed: %s)", a, strings.Join(AgentFlags, ", "))
		}
		if seen[name] {
			return fmt.Errorf("claude flag %s is given more than once", name)
		}
		seen[name] = true
		if !hasValue {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return fmt.Errorf("claude flag %s needs a value (write %s=<value> for a value that starts with -)", name, name)
			}
			i++
			value = args[i]
		}
		if value == "" {
			return errors.New("claude flag " + name + " needs a value")
		}
	}
	return nil
}
