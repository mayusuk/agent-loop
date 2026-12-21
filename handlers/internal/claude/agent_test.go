package claude

import (
	"strings"
	"testing"
)

// TestTS7_2_AgentFlagsAllowList: only --model, --fallback-model, --effort
// and --append-system-prompt pass, each with a value, as "--flag value" or
// "--flag=value" (TECHNICAL-SPEC §7.2, work plan #479 D1, D2).
func TestTS7_2_AgentFlagsAllowList(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--model", "opus"},
		{"--model=opus", "--effort", "high"},
		{"--fallback-model", "sonnet", "--append-system-prompt", "Be terse."},
		{"--append-system-prompt=- start with a dash"},
		{"--effort=high", "--model", "claude-opus-5-5"},
	} {
		if err := CheckAgentArgs(args); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// TestTS7_2_AgentFlagsRefused: every other flag, a bare word, a short
// flag, a second "--", a missing, empty or dash-led value, and a repeated
// flag are refused, naming the argument (TECHNICAL-SPEC §7.2, work plan
// #479 D1, D2).
func TestTS7_2_AgentFlagsRefused(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--dangerously-skip-permissions"}, `claude flag "--dangerously-skip-permissions" isn't allowed (allowed: --model, --fallback-model, --effort, --append-system-prompt)`},
		{[]string{"--permission-mode", "bypassPermissions"}, `"--permission-mode" isn't allowed`},
		{[]string{"--settings=/tmp/s.json"}, `"--settings=/tmp/s.json" isn't allowed`},
		{[]string{"--model", "opus", "--add-dir", "/"}, `"--add-dir" isn't allowed`},
		{[]string{"--allowedTools", "Bash"}, `"--allowedTools" isn't allowed`},
		{[]string{"--mcp-config", "x.json"}, `"--mcp-config" isn't allowed`},
		{[]string{"--output-format", "text"}, `"--output-format" isn't allowed`},
		{[]string{"--resume"}, `"--resume" isn't allowed`},
		{[]string{"-p"}, `"-p" isn't allowed`},
		{[]string{"-m", "opus"}, `"-m" isn't allowed`},
		{[]string{"opus"}, `"opus" isn't allowed`},
		{[]string{"--model", "opus", "--"}, `"--" isn't allowed`},
		{[]string{"--Model", "opus"}, `"--Model" isn't allowed`},
		{[]string{"--model"}, "claude flag --model needs a value (write --model=<value> for a value that starts with -)"},
		{[]string{"--model", "--dangerously-skip-permissions"}, "claude flag --model needs a value"},
		{[]string{"--effort", "-x"}, "claude flag --effort needs a value"},
		{[]string{"--model="}, "claude flag --model needs a value"},
		{[]string{"--model", ""}, "claude flag --model needs a value"},
		{[]string{"--model", "opus", "--model=sonnet"}, "claude flag --model is given more than once"},
	} {
		err := CheckAgentArgs(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want %q", c.args, err, c.want)
		}
	}
}
