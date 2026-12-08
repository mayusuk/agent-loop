package profile

import (
	"strings"
	"testing"
)

func TestD283_AgentSecretsSchema(t *testing.T) {
	cases := []struct{ name, setting, key string }{
		{"valid", `agent_secrets = ["ANTHROPIC_API_KEY", "OTHER_KEY2"]`, ""},
		{"empty list", `agent_secrets = []`, ""},
		{"lower case", `agent_secrets = ["anthropic_api_key"]`, "stages.implement.agent_secrets[0]"},
		{"leading digit", `agent_secrets = ["1KEY"]`, "stages.implement.agent_secrets[0]"},
		{"has equals", `agent_secrets = ["A=B"]`, "stages.implement.agent_secrets[0]"},
		{"empty name", `agent_secrets = [""]`, "stages.implement.agent_secrets[0]"},
		{"duplicate", `agent_secrets = ["A_KEY", "A_KEY"]`, "stages.implement.agent_secrets"},
		{"reserved", `agent_secrets = ["GH_TOKEN"]`, "stages.implement.agent_secrets[0]"},
		{"reserved inherited", `agent_secrets = ["HOME"]`, "stages.implement.agent_secrets[0]"},
		{"reserved prefix", `agent_secrets = ["AGENT_LOOP_SECRET_X"]`, "stages.implement.agent_secrets[0]"},
		{"not a list", `agent_secrets = "A"`, "stages.implement.agent_secrets"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			header := "[stages.implement]\n"
			src := strings.Replace(minimalTables, header, header+c.setting+"\n", 1)
			p, err := parseProfile(testFile, []byte(src), nil)
			if c.key == "" {
				if err != nil {
					t.Fatalf("rejected a valid value:\n%v", err)
				}
				if c.name == "valid" && len(p.Stages["implement"].AgentSecrets) != 2 {
					t.Fatalf("agent secrets %v", p.Stages["implement"].AgentSecrets)
				}
				return
			}
			wantProblem(t, err, testFile, c.key)
		})
	}
}

func TestD283_AgentSecretsNotOnMerge(t *testing.T) {
	src := minimalTables + "\n[stages.merge]\nagent_secrets = [\"A_KEY\"]\n"
	_, err := parseProfile(testFile, []byte(src), nil)
	if err == nil {
		t.Fatal("stages.merge accepted agent_secrets")
	}
}

func TestD283_AgentSecretsDefaultEmptyAndName(t *testing.T) {
	p := mustLoad(t, "", "")
	if got := p.Stages["implement"].AgentSecrets; len(got) != 0 {
		t.Fatalf("default %#v, want empty", got)
	}
	if got := AgentSecretName("ANTHROPIC_API_KEY"); got != "anthropic_api_key" {
		t.Fatalf("secret name %q", got)
	}
}
