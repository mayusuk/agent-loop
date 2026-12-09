package main

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	for _, step := range []string{"all", "prereqs", "accounts", "repos", "apps", "people", "claude", "verify", "actions", "run"} {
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
	names := slices.Clone(releasegate.SecretNames)
	for _, c := range releasegate.AgentCredentials {
		names = append(names, c.Secret)
	}
	for _, name := range names {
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
	names := slices.Clone(releasegate.SecretNames)
	for _, c := range releasegate.AgentCredentials {
		names = append(names, c.Secret)
	}
	for _, name := range names {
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

// fakeTools puts a fake gh and open on PATH. gh answers the manifest
// conversion with a fixed app (the line its --jq prints) and fails anything
// else; it logs its arguments, never stdin, so a secret can't leak into them.
func fakeTools(t *testing.T, pem string) (bin, log string) {
	t.Helper()
	bin = t.TempDir()
	log = filepath.Join(bin, "gh.log")
	row := "4242 agent-loop-gate-coder-me " + base64.StdEncoding.EncodeToString([]byte(pem))
	gh := "#!/bin/sh\necho \"$*\" >> " + log + "\ncase \"$*\" in\n*app-manifests/goodcode/conversions*) echo '" + row + "' ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func runStep(t *testing.T, dir, bin, snippet, stdin string) (string, error) {
	t.Helper()
	cmd := exec.Command(needBash(t), "-c", `. "$1"; set -euo pipefail; `+snippet, "release-gate-test", bootstrapScript)
	cmd.Env = append(os.Environ(), "AGENT_LOOP_GATE_CONF_DIR="+dir, "PATH="+bin+":"+os.Getenv("PATH"), "AGENT_LOOP_GATE_OWNER=me")
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// register_app converts the code GitHub hands back into the app's ID, key and
// slug, under set -euo pipefail as the script runs (review R1 of #299: the
// state line once died of SIGPIPE there).
func TestI297_RegisterAppStoresTheConvertedApp(t *testing.T) {
	dir := t.TempDir()
	pem := "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----"
	bin, log := fakeTools(t, pem)
	if out, err := runStep(t, dir, bin, "register_app coder", "goodcode\n"); err != nil {
		t.Fatalf("register_app: %v\n%s", err, out)
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	for name, want := range map[string]string{
		"github-app/coder/app_id": "4242", "github-app/coder/private_key": pem, "github-app/coder/slug": "agent-loop-gate-coder-me",
	} {
		if got, err := b.Get(context.Background(), name); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "PRIVATE KEY") {
		t.Fatalf("the key reached gh's arguments:\n%s", data)
	}
}

// A code GitHub refuses falls back to entering the app by hand (review R5).
func TestI297_RegisterAppFallsBackToAKeyFile(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "unused")
	keyFile := filepath.Join(t.TempDir(), "app.private-key.pem")
	key := "-----BEGIN RSA PRIVATE KEY-----\nABC\n-----END RSA PRIVATE KEY-----\n"
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin := "badcode\n77\nmy-slug\n" + keyFile + "\n"
	if out, err := runStep(t, dir, bin, "register_app reviewer", stdin); err != nil {
		t.Fatalf("register_app: %v\n%s", err, out)
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	if got, _ := b.Get(context.Background(), "github-app/reviewer/app_id"); got != "77" {
		t.Fatalf("app_id = %q", got)
	}
	if got, _ := b.Get(context.Background(), "github-app/reviewer/private_key"); got != strings.TrimRight(key, "\n") {
		t.Fatalf("private_key = %q", got)
	}
	// A non-numeric ID is refused.
	if out, err := runStep(t, t.TempDir(), bin, "register_app loop", "badcode\nabc\n"); err == nil {
		t.Fatalf("a non-numeric App ID was accepted:\n%s", out)
	}
}

// step_claude stores the credential read from a hidden prompt (here stdin,
// not a terminal): the subscription token by default, the API key when asked,
// and a step that ran is skipped when nothing is replaced. Neither value is
// ever printed.
func TestI300_ClaudeStepStoresTheSubscriptionTokenByDefault(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "")
	// A claude on the PATH (the host's, or this one) is asked about and declined.
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runStep(t, dir, bin, "step_claude", "\nn\nsk-ant-oat01-test\n")
	if err != nil {
		t.Fatalf("step_claude: %v\n%s", err, out)
	}
	if strings.Contains(out, "sk-ant-oat01-test") {
		t.Fatalf("the token was printed:\n%s", out)
	}
	if out, err := runStep(t, dir, bin, "step_claude", "n\n"); err != nil || !strings.Contains(out, "already") {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	if got, _ := b.Get(context.Background(), "claude_code_oauth_token"); got != "sk-ant-oat01-test" {
		t.Fatalf("claude_code_oauth_token = %q", got)
	}
	if _, err := b.Get(context.Background(), "anthropic_api_key"); err == nil {
		t.Fatal("the API key was stored too")
	}
}

func TestI300_ClaudeStepStoresAnAPIKeyWhenAsked(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "")
	// step_anthropic is the alias of the old name.
	out, err := runStep(t, dir, bin, "step_anthropic", "api\nsk-ant-test\n")
	if err != nil {
		t.Fatalf("step_anthropic: %v\n%s", err, out)
	}
	if strings.Contains(out, "sk-ant-test") {
		t.Fatalf("the key was printed:\n%s", out)
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	if got, _ := b.Get(context.Background(), "anthropic_api_key"); got != "sk-ant-test" {
		t.Fatalf("anthropic_api_key = %q", got)
	}
}

// With claude on the PATH the step offers to run `claude setup-token`; the
// token the owner pastes is stored, and never reaches argv.
func TestI300_ClaudeStepRunsSetupTokenWhenClaudeIsOnThePath(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "")
	fake := "#!/bin/sh\necho \"claude $*\" >> \"" + filepath.Join(dir, "claude.calls") + "\"\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runStep(t, dir, bin, "step_claude", "\ny\nsk-ant-oat01-pasted\n")
	if err != nil {
		t.Fatalf("step_claude: %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "claude.calls"))
	if strings.TrimSpace(string(calls)) != "claude setup-token" {
		t.Fatalf("claude calls = %q", calls)
	}
	if strings.Contains(string(calls), "sk-ant") || strings.Contains(out, "sk-ant-oat01-pasted") {
		t.Fatal("the token reached argv or the output")
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	if got, _ := b.Get(context.Background(), "claude_code_oauth_token"); got != "sk-ant-oat01-pasted" {
		t.Fatalf("claude_code_oauth_token = %q", got)
	}
}

// The app step skips an install the owner confirmed before (review R3), and
// --reinstall opens it again.
func TestI297_AppsStepRemembersInstalls(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "")
	for _, role := range []string{"coder", "reviewer", "loop"} {
		for _, n := range []string{"app_id", "private_key", "slug"} {
			if out, err := runStep(t, dir, bin, "printf x | put_secret github-app/"+role+"/"+n, ""); err != nil {
				t.Fatalf("put_secret: %v\n%s", err, out)
			}
		}
	}
	// conf with the three logins
	if err := os.WriteFile(filepath.Join(dir, "release-gate.conf"), []byte("AGENT_LOOP_GATE_OWNER=me\nAGENT_LOOP_GATE_HUMAN=h\nAGENT_LOOP_GATE_BOT=b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runStep(t, dir, bin, "step_apps", "\n\n\n"); err != nil || strings.Count(out, "Installing the") != 3 {
		t.Fatalf("first run: %v\n%s", err, out)
	}
	if out, err := runStep(t, dir, bin, "step_apps", ""); err != nil || strings.Contains(out, "Installing the") {
		t.Fatalf("second run reopened an install page: %v\n%s", err, out)
	}
	if out, err := runStep(t, dir, bin, "step_apps --reinstall", "\n\n\n"); err != nil || strings.Count(out, "Installing the") != 3 {
		t.Fatalf("--reinstall: %v\n%s", err, out)
	}
}
