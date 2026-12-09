package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
)

// scripts/release-gate-bootstrap.sh (issue #297) wraps the gate's one-time
// setup. These tests never call GitHub: they check the script parses, that
// it covers every secret the gate reads, and that what it stores is what the
// env-file backend reads back.

const bootstrapScript = "../../scripts/release-gate-bootstrap.sh"

func needBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	return bash
}

func TestI297_BootstrapScriptParses(t *testing.T) {
	if out, err := exec.Command(needBash(t), "-n", bootstrapScript).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

func TestI297_HelpListsEveryStep(t *testing.T) {
	out, err := exec.Command(needBash(t), bootstrapScript, "help").CombinedOutput()
	if err != nil {
		t.Fatalf("help: %v\n%s", err, out)
	}
	for _, step := range []string{"all", "prereqs", "accounts", "repos", "apps", "people", "anthropic", "verify", "actions", "run"} {
		if !strings.Contains(string(out), "\n  "+step+" ") {
			t.Errorf("help doesn't list the step %q:\n%s", step, out)
		}
	}
	if out, err := exec.Command(needBash(t), bootstrapScript, "no-such-step").CombinedOutput(); err == nil {
		t.Fatalf("an unknown step exited 0:\n%s", out)
	}
}

// Every secret the gate reads is stored by a step, or (the owner token)
// supplied from gh at run time: the script can't drift from SecretNames.
func TestI297_ScriptCoversEverySecretTheGateReads(t *testing.T) {
	src, err := os.ReadFile(bootstrapScript)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range releasegate.SecretNames {
		switch {
		case strings.Contains(string(src), name):
		case strings.HasPrefix(name, "github-app/") && strings.Contains(string(src), `"github-app/$role/`+filepath.Base(name)+`"`):
		default:
			t.Errorf("the bootstrap script never stores or supplies %s", name)
		}
	}
}

// sourced runs a bash snippet with the script's functions defined and its
// config directory in a temporary directory.
func sourced(t *testing.T, dir, snippet string, stdin string) string {
	t.Helper()
	cmd := exec.Command(needBash(t), "-c", `. "$1"; `+snippet, "release-gate-test", bootstrapScript)
	cmd.Env = append(os.Environ(), "AGENT_LOOP_GATE_CONF_DIR="+dir)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", snippet, err, out)
	}
	return string(out)
}

func TestI297_EnvKeyMatchesTheEnvFileBackend(t *testing.T) {
	dir := t.TempDir()
	for _, name := range releasegate.SecretNames {
		got := sourced(t, dir, "env_key '"+name+"'", "")
		if want := secrets.EnvVar(name); got != want {
			t.Errorf("env_key %s = %q, want %q", name, got, want)
		}
	}
}

// What put_secret writes, the gate's env-file backend reads back unchanged,
// and get_secret returns it unchanged too: a PEM key over several lines and
// a value with quotes and backslashes.
func TestI297_StoredSecretsRoundTripThroughTheEnvFileBackend(t *testing.T) {
	dir := t.TempDir()
	values := map[string]string{
		"github-app/coder/private_key": "-----BEGIN RSA PRIVATE KEY-----\nMIIEow\nAbC+/=\n-----END RSA PRIVATE KEY-----\n",
		"gate/human_token":             `ghp_a"b\c\nd`,
		"anthropic_api_key":            "sk-ant-123",
	}
	for name, v := range values {
		sourced(t, dir, "put_secret '"+name+"'", v)
	}
	// Storing again replaces the value rather than adding a line.
	sourced(t, dir, "put_secret anthropic_api_key", "sk-ant-456")
	values["anthropic_api_key"] = "sk-ant-456"

	path := filepath.Join(dir, "release-gate.secrets.env")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("the secrets file is %v, want 0600", perm)
	}
	b := &secrets.EnvFile{Path: path, LookupEnv: func(string) (string, bool) { return "", false }}
	for name, want := range values {
		// The backend keeps the file's value as the script wrote it,
		// except the trailing newline a PEM file read via $(...) loses.
		got, err := b.Get(context.Background(), name)
		if err != nil {
			t.Fatalf("Get %s: %v", name, err)
		}
		if got != strings.TrimRight(want, "\n") {
			t.Errorf("backend %s = %q, want %q", name, got, strings.TrimRight(want, "\n"))
		}
		if back := sourced(t, dir, "get_secret '"+name+"'", ""); back != strings.TrimRight(want, "\n") {
			t.Errorf("get_secret %s = %q, want %q", name, back, strings.TrimRight(want, "\n"))
		}
	}
	data, _ := os.ReadFile(path)
	if n := strings.Count(string(data), secrets.EnvVar("anthropic_api_key")+"="); n != 1 {
		t.Fatalf("the key appears %d times after replacing it", n)
	}
	// An empty value is refused.
	cmd := exec.Command(needBash(t), "-c", `. "$1"; put_secret gate/bot_token`, "release-gate-test", bootstrapScript)
	cmd.Env = append(os.Environ(), "AGENT_LOOP_GATE_CONF_DIR="+dir)
	cmd.Stdin = strings.NewReader("")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("an empty secret was stored:\n%s", out)
	}
}
