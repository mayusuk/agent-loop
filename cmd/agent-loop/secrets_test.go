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
