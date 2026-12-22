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

// A step_claude answer that is neither choice is asked again, never taken as
// the subscription token (review R1 of #302).
func TestI300_ClaudeStepAsksAgainOnAnUnrecognisedAnswer(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runStep(t, dir, bin, "step_claude", "API-ish\napi\nsk-ant-key\n")
	if err != nil {
		t.Fatalf("step_claude: %v\n%s", err, out)
	}
	if !strings.Contains(out, "answer 'subscription' or 'api'") {
		t.Fatalf("no re-ask:\n%s", out)
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	if got, _ := b.Get(context.Background(), "anthropic_api_key"); got != "sk-ant-key" {
		t.Fatalf("anthropic_api_key = %q", got)
	}
	if _, err := b.Get(context.Background(), "claude_code_oauth_token"); err == nil {
		t.Fatal("a token was stored for the unrecognised answer")
	}
}

// Storing one credential removes the other, in both directions, so the stored
// one is the one the gate uses (review R2 of #302, work plan #300 D3).
func TestI300_ClaudeStepReplacesTheOtherCredential(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeTools(t, "")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &secrets.EnvFile{Path: filepath.Join(dir, "release-gate.secrets.env"), LookupEnv: func(string) (string, bool) { return "", false }}
	has := func(n string) bool { _, err := b.Get(context.Background(), n); return err == nil }
	if out, err := runStep(t, dir, bin, "step_claude", "subscription\nn\nsk-ant-oat01-old\n"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := runStep(t, dir, bin, "step_claude", "y\napi\nsk-ant-newkey\n"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if has("claude_code_oauth_token") || !has("anthropic_api_key") {
		t.Fatalf("after api: token=%v key=%v", has("claude_code_oauth_token"), has("anthropic_api_key"))
	}
	if out, err := runStep(t, dir, bin, "step_claude", "y\nsubscription\nn\nsk-ant-oat01-new\n"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if has("anthropic_api_key") || !has("claude_code_oauth_token") {
		t.Fatalf("after token: token=%v key=%v", has("claude_code_oauth_token"), has("anthropic_api_key"))
	}
}

// fakeActionsGH answers the calls step_actions makes. It logs each call's
// arguments to gh.log (never stdin) and writes what `secret set` reads on
// stdin to secret.<NAME>, so a test can see a value arrived by the pipe only.
func fakeActionsGH(t *testing.T) (bin, log string) {
	t.Helper()
	bin = t.TempDir()
	log = filepath.Join(bin, "gh.log")
	gh := `#!/bin/sh
echo "$*" >> ` + log + `
case "$*" in
"repo view"*) echo me/agent-loop ;;
"api user"*) echo 77 ;;
"api -X PUT"*) cat >/dev/null ;;
"api repos/"*deployment-branch-policies*)
  case "${FAKE_GH_POLICIES:-}" in
  fail) echo "HTTP 502: Bad Gateway" >&2; exit 1 ;;
  none) ;;
  *) echo main; seq 1 "${FAKE_GH_POLICIES:-0}" ;;
  esac ;;
"auth token") echo ghp_ownertoken ;;
"secret set"*) cat > "` + bin + `/secret.$3" ;;
"secret delete"*)
  case "${FAKE_GH_DELETE:-}" in
  404) echo "failed to delete secret $3: HTTP 404: Not Found (https://api.github.com/...)" >&2; exit 1 ;;
  fail) echo "failed to delete secret $3: HTTP 500: Server Error" >&2; exit 1 ;;
  esac ;;
*) ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// storeAll seeds every secret step_actions needs except the Claude credential.
const storeAll = `for r in coder reviewer loop; do printf 'id-%s' $r | put_secret github-app/$r/app_id; printf 'KEY-%s' $r | put_secret github-app/$r/private_key; done
printf 'humantok' | put_secret gate/human_token; printf 'bottok' | put_secret gate/bot_token
AGENT_LOOP_GATE_OWNER=me AGENT_LOOP_GATE_HUMAN=h AGENT_LOOP_GATE_BOT=b; export AGENT_LOOP_GATE_OWNER AGENT_LOOP_GATE_HUMAN AGENT_LOOP_GATE_BOT
printf 'AGENT_LOOP_GATE_OWNER=me\nAGENT_LOOP_GATE_HUMAN=h\nAGENT_LOOP_GATE_BOT=b\n' > "$CONF"
`

func uploaded(t *testing.T, log string) []string {
	t.Helper()
	b, _ := os.ReadFile(log)
	var names []string
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[0] == "secret" && f[1] == "set" {
			names = append(names, f[2])
		}
	}
	return names
}

// The actions step uploads the Claude credential that is stored, under its
// Actions name, through stdin, and no secret value appears in gh's arguments.
func TestI300_ActionsStepUploadsTheStoredClaudeCredential(t *testing.T) {
	for _, tc := range []struct{ secret, value, want, other string }{
		{"claude_code_oauth_token", "sk-ant-oat01-up", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"},
		{"anthropic_api_key", "sk-ant-keyup", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"},
	} {
		dir := t.TempDir()
		bin, log := fakeActionsGH(t)
		snippet := storeAll + "printf '" + tc.value + "' | put_secret " + tc.secret + "\nstep_actions"
		out, err := runStep(t, dir, bin, snippet, "y\n")
		if err != nil {
			t.Fatalf("%s: %v\n%s", tc.secret, err, out)
		}
		names := uploaded(t, log)
		if !slices.Contains(names, tc.want) || slices.Contains(names, tc.other) {
			t.Fatalf("%s: uploaded %v", tc.secret, names)
		}
		if !slices.Contains(names, "AGENT_LOOP_GATE_OWNER_TOKEN") || !slices.Contains(names, "AGENT_LOOP_GATE_GITHUB_APP_CODER_APP_ID") {
			t.Fatalf("%s: uploaded %v", tc.secret, names)
		}
		if got, _ := os.ReadFile(filepath.Join(bin, "secret."+tc.want)); string(got) != tc.value {
			t.Fatalf("%s: stdin carried %q", tc.want, got)
		}
		argv, _ := os.ReadFile(log)
		for _, v := range []string{tc.value, "humantok", "bottok", "KEY-coder", "id-coder", "ghp_ownertoken"} {
			if strings.Contains(string(argv), v) {
				t.Fatalf("%s: %q reached gh's argv:\n%s", tc.secret, v, argv)
			}
		}
	}
}

func deleted(t *testing.T, log string) []string {
	t.Helper()
	b, _ := os.ReadFile(log)
	var names []string
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[0] == "secret" && f[1] == "delete" {
			if !strings.Contains(l, "--env release-gate") || !strings.Contains(l, "--repo me/agent-loop") {
				t.Fatalf("delete outside the release-gate environment: %s", l)
			}
			names = append(names, f[2])
		}
	}
	return names
}

// The actions step mirrors the local choice: it deletes the environment secret
// of the Claude credential that isn't stored, in both directions, so a stale
// token can't win over a newly uploaded key (issue #303). "Not found" is
// tolerated (D1); both stored deletes nothing (D2).
func TestI303_ActionsStepDeletesTheOtherClaudeCredential(t *testing.T) {
	for _, tc := range []struct {
		name, store, ghDelete string
		wantUp, wantDel       []string
	}{
		{"token", "printf t | put_secret claude_code_oauth_token\n", "", []string{"CLAUDE_CODE_OAUTH_TOKEN"}, []string{"ANTHROPIC_API_KEY"}},
		{"key", "printf k | put_secret anthropic_api_key\n", "", []string{"ANTHROPIC_API_KEY"}, []string{"CLAUDE_CODE_OAUTH_TOKEN"}},
		{"key, token never uploaded", "printf k | put_secret anthropic_api_key\n", "404", []string{"ANTHROPIC_API_KEY"}, []string{"CLAUDE_CODE_OAUTH_TOKEN"}},
		{"both", "printf t | put_secret claude_code_oauth_token\nprintf k | put_secret anthropic_api_key\n", "", []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"}, nil},
	} {
		dir := t.TempDir()
		bin, log := fakeActionsGH(t)
		snippet := "FAKE_GH_DELETE=" + tc.ghDelete + "; export FAKE_GH_DELETE\n" + storeAll + tc.store + "step_actions"
		out, err := runStep(t, dir, bin, snippet, "y\n")
		if err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, out)
		}
		up := uploaded(t, log)
		for _, w := range tc.wantUp {
			if !slices.Contains(up, w) {
				t.Fatalf("%s: uploaded %v, want %s", tc.name, up, w)
			}
		}
		if del := deleted(t, log); !slices.Equal(del, tc.wantDel) {
			t.Fatalf("%s: deleted %v, want %v", tc.name, del, tc.wantDel)
		}
		for _, d := range tc.wantDel {
			if slices.Contains(up, d) {
				t.Fatalf("%s: %s both uploaded and deleted", tc.name, d)
			}
		}
	}
}

// A delete that fails for another reason than "not found" stops the step,
// naming the secret, so a stale credential isn't left behind unnoticed (D1).
func TestI303_ActionsStepStopsWhenTheDeleteFails(t *testing.T) {
	dir := t.TempDir()
	bin, _ := fakeActionsGH(t)
	snippet := "FAKE_GH_DELETE=fail; export FAKE_GH_DELETE\n" + storeAll + "printf k | put_secret anthropic_api_key\nstep_actions"
	out, err := runStep(t, dir, bin, snippet, "y\n")
	if err == nil || !strings.Contains(out, "CLAUDE_CODE_OAUTH_TOKEN") || !strings.Contains(out, "HTTP 500") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

// Declining the prompt uploads nothing; with no Claude credential stored the
// step stops and says which step to run, uploading no secret.
func TestI300_ActionsStepSkipsAndStops(t *testing.T) {
	dir := t.TempDir()
	bin, log := fakeActionsGH(t)
	if out, err := runStep(t, dir, bin, storeAll+"printf x | put_secret claude_code_oauth_token\nstep_actions", "n\n"); err != nil {
		t.Fatalf("skip: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "secret set") || strings.Contains(string(b), "api -X PUT") {
		t.Fatalf("declined, yet gh wrote:\n%s", b)
	}

	dir = t.TempDir()
	bin, log = fakeActionsGH(t)
	out, err := runStep(t, dir, bin, storeAll+"step_actions", "y\n")
	if err == nil || !strings.Contains(out, "no Claude credential") {
		t.Fatalf("no credential: err=%v\n%s", err, out)
	}
	if n := uploaded(t, log); len(n) != 0 {
		t.Fatalf("uploaded %v with no credential", n)
	}

	dir = t.TempDir()
	bin, log = fakeActionsGH(t)
	out, err = runStep(t, dir, bin, "printf x | put_secret claude_code_oauth_token\nAGENT_LOOP_GATE_OWNER=me AGENT_LOOP_GATE_HUMAN=h AGENT_LOOP_GATE_BOT=b; export AGENT_LOOP_GATE_OWNER AGENT_LOOP_GATE_HUMAN AGENT_LOOP_GATE_BOT; step_actions", "y\n")
	if err == nil || !strings.Contains(out, "isn't stored yet") {
		t.Fatalf("missing app secret: err=%v\n%s", err, out)
	}
	if n := uploaded(t, log); len(n) != 0 {
		t.Fatalf("uploaded %v with a secret missing", n)
	}
}

// invite_people asks for read access for BOT only on an organization's
// repositories: GitHub refuses permission=pull on a personal account's
// (issue #304), where every collaborator can write.
func TestI304_BotInviteFitsTheOwnerType(t *testing.T) {
	for _, tc := range []struct{ ownerType, wantBot string }{
		{"User", "repos/me/agent-loop-sandbox/collaborators/b\n"},
		{"Organization", "repos/me/agent-loop-sandbox/collaborators/b -f permission=pull\n"},
	} {
		t.Run(tc.ownerType, func(t *testing.T) {
			bin := t.TempDir()
			log := filepath.Join(bin, "gh.log")
			gh := "#!/bin/sh\necho \"$*\" >> " + log + "\ncase \"$*\" in\n\"api users/me --jq .type\") echo " + tc.ownerType + " ;;\nesac\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
				t.Fatal(err)
			}
			out, err := runStep(t, t.TempDir(), bin, "AGENT_LOOP_GATE_HUMAN=h AGENT_LOOP_GATE_BOT=b; invite_people", "")
			if err != nil {
				t.Fatalf("invite_people: %v\n%s", err, out)
			}
			data, _ := os.ReadFile(log)
			for _, repo := range []string{"agent-loop-sandbox", "agent-loop-e2e-project"} {
				want := strings.Replace(tc.wantBot, "agent-loop-sandbox", repo, 1)
				if !strings.Contains(string(data), "api -X PUT "+want) {
					t.Errorf("BOT's invite isn't %q:\n%s", want, data)
				}
			}
			if !strings.Contains(string(data), "api -X PUT repos/me/agent-loop-e2e-project/collaborators/h -f permission=push") {
				t.Errorf("HUMAN isn't invited with write:\n%s", data)
			}
		})
	}
}

// A failed owner-type lookup stops the step rather than inviting BOT with
// write on an organization (review R1 of #306).
func TestI304_BotInviteStopsWhenTheOwnerLookupFails(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "gh.log")
	gh := "#!/bin/sh\necho \"$*\" >> " + log + "\ncase \"$*\" in\n\"api users/me --jq .type\") exit 1 ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := runStep(t, t.TempDir(), bin, "AGENT_LOOP_GATE_HUMAN=h AGENT_LOOP_GATE_BOT=b; invite_people", ""); err == nil {
		t.Fatalf("invite_people went on after a failed lookup:\n%s", out)
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "-X PUT") {
		t.Fatalf("invited someone after a failed lookup:\n%s", data)
	}
}

// The check for the main policy reads the whole list (#585): a grep -q that
// stopped at main killed gh with SIGPIPE, and pipefail made that a missing
// policy. This list is longer than a pipe holds, so gh always outlives such a
// reader.
func TestI585_ActionsStepFindsTheMainPolicyInALongList(t *testing.T) {
	bin, log := fakeActionsGH(t)
	snippet := "FAKE_GH_POLICIES=50000; export FAKE_GH_POLICIES\n" + storeAll + "printf t | put_secret claude_code_oauth_token\nstep_actions"
	if out, err := runStep(t, t.TempDir(), bin, snippet, "y\n"); err != nil {
		t.Fatalf("step_actions: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(calls), "api -X POST") {
		t.Errorf("the main policy exists and was created again:\n%s", calls)
	}
}

// Only a list that was read and has no main policy leads to creating one.
func TestI585_ActionsStepCreatesTheMainPolicyOnlyWhenItIsMissing(t *testing.T) {
	for _, tc := range []struct {
		policies string
		wantErr  bool
		posts    int
	}{{"none", false, 1}, {"fail", true, 0}} {
		bin, log := fakeActionsGH(t)
		snippet := "FAKE_GH_POLICIES=" + tc.policies + "; export FAKE_GH_POLICIES\n" + storeAll + "printf t | put_secret claude_code_oauth_token\nstep_actions"
		out, err := runStep(t, t.TempDir(), bin, snippet, "y\n")
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err %v\n%s", tc.policies, err, out)
		}
		if tc.wantErr && (!strings.Contains(out, "HTTP 502") || !strings.Contains(out, "can't read")) {
			t.Errorf("%s: the failed read isn't reported:\n%s", tc.policies, out)
		}
		calls, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(calls), "api -X POST"); n != tc.posts {
			t.Errorf("%s: %d policies created, want %d:\n%s", tc.policies, n, tc.posts, calls)
		}
	}
}
