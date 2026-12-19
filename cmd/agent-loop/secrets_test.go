package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

const testKey = "sk-ant-CLIKEYSECRET0123456789"

func withStdin(t *testing.T, s string) {
	t.Helper()
	old := stdin
	t.Cleanup(func() { stdin = old })
	stdin = strings.NewReader(s)
}

// TestD283_SecretsSetStoresInTheEnvFileBackend: the value read from stdin is
// stored under the mapped name and never printed.
func TestD283_SecretsSetStoresInTheEnvFileBackend(t *testing.T) {
	tp := newTestProject(t, cleanProfile)
	withStdin(t, testKey+"\n")
	code, out, errOut := runCLI("secrets", "set", "--config", tp.cfg, "ANTHROPIC_API_KEY")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if strings.Contains(out+errOut, testKey) || !strings.Contains(out, "anthropic_api_key") {
		t.Errorf("stdout %q stderr %q", out, errOut)
	}
	b := &secrets.EnvFile{Path: filepath.Join(tp.dir, "secrets.env")}
	got, err := b.Get(context.Background(), "anthropic_api_key")
	if err != nil || got != testKey {
		t.Fatalf("stored value %q, %v", got, err)
	}
}

type memKeychain struct {
	m   map[string]string
	err error
}

func (k *memKeychain) Get(_ context.Context, n string) (string, error) {
	if v, ok := k.m[n]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %s not found in the keychain: %w", n, ports.ErrNotFound)
}

func (k *memKeychain) Set(_ context.Context, n, v string) error {
	if k.err != nil {
		return k.err
	}
	k.m[n] = v
	return nil
}

func TestD283_SecretsSetWritesToAFakeKeychain(t *testing.T) {
	tp := newTestProject(t, cleanProfile)
	kc := &memKeychain{m: map[string]string{}}
	old := openBackend
	t.Cleanup(func() { openBackend = old })
	openBackend = func(profile.Secrets) (secrets.Backend, error) { return kc, nil }
	withStdin(t, testKey+"\r\n")
	code, out, errOut := runCLI("secrets", "set", "--config", tp.cfg, "ANTHROPIC_API_KEY")
	if code != 0 || kc.m["anthropic_api_key"] != testKey {
		t.Fatalf("code %d, stored %v\n%s\n%s", code, kc.m, out, errOut)
	}
	if strings.Contains(out+errOut, testKey) {
		t.Errorf("the value was printed:\n%s\n%s", out, errOut)
	}
	// A backend error that echoes the value is scrubbed.
	kc.err = fmt.Errorf("keychain refused %s", testKey)
	withStdin(t, testKey+"\n")
	code, out, errOut = runCLI("secrets", "set", "--config", tp.cfg, "ANTHROPIC_API_KEY")
	if code != 1 || strings.Contains(out+errOut, testKey) || !strings.Contains(errOut, "anthropic_api_key") {
		t.Errorf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestD283_SecretsSetRefusals(t *testing.T) {
	tp := newTestProject(t, cleanProfile)
	for name, tc := range map[string]struct {
		in   string
		args []string
		code int
	}{
		"empty value":     {"\n", []string{"ANTHROPIC_API_KEY"}, 1},
		"blank value":     {"   \n", []string{"ANTHROPIC_API_KEY"}, 1},
		"no stdin":        {"", []string{"ANTHROPIC_API_KEY"}, 1},
		"bad name":        {testKey, []string{"anthropic"}, 1},
		"reserved name":   {testKey, []string{"GH_TOKEN"}, 1},
		"no name":         {testKey, nil, 2},
		"unknown command": {testKey, []string{"get", "X"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			withStdin(t, tc.in)
			args := []string{"secrets", "set", "--config", tp.cfg}
			if name == "unknown command" {
				args = []string{"secrets", "get", "--config", tp.cfg, "X"}
			} else {
				args = append(args, tc.args...)
			}
			code, out, errOut := runCLI(args...)
			if code != tc.code || strings.Contains(out+errOut, testKey) {
				t.Errorf("code %d, want %d\n%s\n%s", code, tc.code, out, errOut)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(tp.dir, "secrets.env")); err == nil {
		t.Error("a refused set wrote the secrets file")
	}
}

// TestD283_ValidateNamesAMissingAgentSecretNotItsValue: project validate
// fails for a stage whose agent secret isn't in the backend, naming the
// secret; once it is stored the project validates.
func TestD283_ValidateNamesAMissingAgentSecretNotItsValue(t *testing.T) {
	prof := strings.Replace(cleanProfile, `command  = ["agent-loop-claude", "implement"]`,
		`command  = ["agent-loop-claude", "implement"]`+"\nagent_secrets = [\"ANTHROPIC_API_KEY\"]", 1)
	tp := newTestProject(t, prof)
	code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	if code != 1 {
		t.Fatalf("code %d\n%s", code, out)
	}
	for _, want := range []string{
		"error   agent_secret_missing: stages.implement.agent_secrets: the secret anthropic_api_key (variable ANTHROPIC_API_KEY)",
		"fix: store it with: agent-loop secrets set ANTHROPIC_API_KEY",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	withStdin(t, testKey+"\n")
	if code, out, errOut := runCLI("secrets", "set", "--config", tp.cfg, "ANTHROPIC_API_KEY"); code != 0 {
		t.Fatalf("set: %d %s %s", code, out, errOut)
	}
	code, out, errOut := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	if code != 0 || strings.Contains(out+errOut, testKey) {
		t.Fatalf("after set: code %d\n%s\n%s", code, out, errOut)
	}
}

// TestT7_3_ValidateNamesAMissingConnectorSecret: project validate checks
// a connector's agent_secrets like a stage's, under the connector's key
// (work plan #488 D4).
func TestT7_3_ValidateNamesAMissingConnectorSecret(t *testing.T) {
	prof := cleanProfile + "\n[connectors.buildkite]\nbuild_systems = [\"buildkite\"]\nagent_secrets = [\"BUILDKITE_API_TOKEN\"]\negress = [\"api.buildkite.com\"]\n"
	tp := newTestProject(t, prof)
	code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	want := "error   agent_secret_missing: connectors.buildkite.agent_secrets: the secret buildkite_api_token (variable BUILDKITE_API_TOKEN)"
	if code != 1 || !strings.Contains(out, want) {
		t.Fatalf("code %d, want %q in\n%s", code, want, out)
	}
	withStdin(t, "bkua_x0123456789\n")
	if code, out, errOut := runCLI("secrets", "set", "--config", tp.cfg, "BUILDKITE_API_TOKEN"); code != 0 {
		t.Fatalf("set: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := runCLI("project", "validate", "--config", tp.cfg, "widgets"); code != 0 {
		t.Fatalf("after set: code %d\n%s\n%s", code, out, errOut)
	}
}

// TestT7_3_ValidateRefusesBadConnectors: project validate fails on a
// reserved or duplicate build system, a bad secret name and a loopback
// domain, naming the key (TECHNICAL-SPEC §13).
func TestT7_3_ValidateRefusesBadConnectors(t *testing.T) {
	for name, tc := range map[string]struct{ toml, want string }{
		"reserved":  {"[connectors.gha]\nbuild_systems = [\"github-actions\"]\n", "connectors.gha.build_systems[0]"},
		"duplicate": {"[connectors.a]\nbuild_systems = [\"bk\"]\n[connectors.b]\nbuild_systems = [\"bk\"]\n", "connectors.b.build_systems[0]"},
		"secret":    {"[connectors.a]\nbuild_systems = [\"bk\"]\nagent_secrets = [\"AGENT_LOOP_TOKEN\"]\n", "connectors.a.agent_secrets[0]"},
		"loopback":  {"[connectors.a]\nbuild_systems = [\"bk\"]\negress = [\"localhost\"]\n", "connectors.a.egress[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			tp := newTestProject(t, cleanProfile+"\n"+tc.toml)
			code, out, errOut := runCLI("project", "validate", "--config", tp.cfg, "widgets")
			if code == 0 || !strings.Contains(out+errOut, tc.want) {
				t.Fatalf("code %d, want a problem at %s\n%s\n%s", code, tc.want, out, errOut)
			}
		})
	}
}

// failingBackend is a secrets backend whose Get fails with err.
type failingBackend struct{ err error }

func (f failingBackend) Get(context.Context, string) (string, error) { return "", f.err }

// TestD283_ValidateReportsEmptyAndUnreadableAgentSecrets: an empty or blank
// value is agent_secret_missing, a backend that can't be opened or read is
// agent_secret_unreadable, and no output shows a value (TECHNICAL-SPEC §13,
// work plan #283 D4).
func TestD283_ValidateReportsEmptyAndUnreadableAgentSecrets(t *testing.T) {
	prof := strings.Replace(cleanProfile, `command  = ["agent-loop-claude", "implement"]`,
		`command  = ["agent-loop-claude", "implement"]`+"\nagent_secrets = [\"ANTHROPIC_API_KEY\"]", 1)
	for name, tc := range map[string]struct {
		open func(profile.Secrets) (secrets.Backend, error)
		want string
	}{
		"empty": {func(profile.Secrets) (secrets.Backend, error) {
			return &memKeychain{m: map[string]string{"anthropic_api_key": ""}}, nil
		}, "error   agent_secret_missing: stages.implement.agent_secrets: the secret anthropic_api_key (variable ANTHROPIC_API_KEY) is empty"},
		"blank": {func(profile.Secrets) (secrets.Backend, error) {
			return &memKeychain{m: map[string]string{"anthropic_api_key": "  \t"}}, nil
		}, "agent_secret_missing: stages.implement.agent_secrets: the secret anthropic_api_key (variable ANTHROPIC_API_KEY) is empty"},
		"read error": {func(profile.Secrets) (secrets.Backend, error) {
			return failingBackend{fmt.Errorf("keychain exploded with " + testKey)}, nil
		}, "error   agent_secret_unreadable: stages.implement.agent_secrets: can't read the secret anthropic_api_key (variable ANTHROPIC_API_KEY)"},
		"open error": {func(profile.Secrets) (secrets.Backend, error) {
			return nil, fmt.Errorf("no such keychain")
		}, "error   agent_secret_unreadable: can't open the "},
	} {
		t.Run(name, func(t *testing.T) {
			tp := newTestProject(t, prof)
			old := openBackend
			t.Cleanup(func() { openBackend = old })
			openBackend = tc.open
			code, out, errOut := runCLI("project", "validate", "--config", tp.cfg, "widgets")
			if code != 1 || !strings.Contains(out, tc.want) || strings.Contains(out+errOut, testKey) {
				t.Fatalf("code %d, want %q\n%s\n%s", code, tc.want, out, errOut)
			}
		})
	}
}

// TestD283_SecretsSetRefusesATerminalItCannotHide: on a terminal, when echo
// can't be turned off the command refuses and stores nothing; when it can,
// echo is turned back on afterwards (review R5).
func TestD283_SecretsSetRefusesATerminalItCannotHide(t *testing.T) {
	devnull, err := os.Open(os.DevNull) // a character device, like a terminal
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	old, oldStty := stdin, sttyEcho
	t.Cleanup(func() { stdin, sttyEcho = old, oldStty })
	stdin = devnull
	var calls []bool
	sttyEcho = func(_ *os.File, on bool) error { calls = append(calls, on); return fmt.Errorf("stty: not a tty") }
	if _, err := readSecretValue(stdin); err == nil || !strings.Contains(err.Error(), "can't turn off echo") {
		t.Fatalf("err = %v", err)
	}
	if len(calls) != 1 || calls[0] {
		t.Errorf("stty calls = %v", calls)
	}
	// With echo off working, an (empty) read still ends with echo restored.
	calls = nil
	sttyEcho = func(_ *os.File, on bool) error { calls = append(calls, on); return nil }
	if _, err := readSecretValue(stdin); err == nil {
		t.Fatal("empty value accepted")
	}
	if len(calls) != 2 || calls[0] || !calls[1] {
		t.Errorf("stty calls = %v, want off then on", calls)
	}
}
