package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/handlers/internal/run"
)

func inputFor(stage string) string {
	return `{"contract_version":"1.0","run_id":"r-1","stage":"` + stage + `","attempt":1,
"deadline":"2026-11-14T16:00:00Z","identity":"coder",
"project":{"name":"p","tracker":"github","code_host":"github"},
"repo":{"url":"https://github.com/o/r","base_branch":"main"},
"workspace":{"path":"/ws","branch":"agent/1","head":"9f2c"},
"item":{"ref":"1","url":"https://github.com/o/r/issues/1","type":"feature"},"change":null}`
}

// env writes an input for stage and returns the run's environment.
func env(t *testing.T, stage string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(dir, "input.json")
	if err := os.WriteFile(in, []byte(inputFor(stage)), 0o644); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		run.EnvInput:    in,
		run.EnvResult:   filepath.Join(dir, "result.json"),
		run.EnvOut:      out,
		run.EnvContract: "1.0",
	}
}

func readFailed(t *testing.T, e map[string]string, stage string) string {
	t.Helper()
	data, err := os.ReadFile(e[run.EnvResult])
	if err != nil {
		t.Fatalf("no result: %v", err)
	}
	in := contract.Input{RunID: "r-1", Stage: contract.Stage(stage)}
	r, err := contract.ValidateResult(in, data, e[run.EnvOut])
	if err != nil {
		t.Fatalf("result is invalid: %v\n%s", err, data)
	}
	if r.Result != contract.OutcomeFailed {
		t.Fatalf("result = %q, want failed", r.Result)
	}
	return r.Failed.Reason
}

// TestImplementIsRouted: implement runs the stage, which checks the
// workspace before anything else (work plan #6 D2).
func TestImplementIsRouted(t *testing.T) {
	e := env(t, "implement")
	var stdout, stderr bytes.Buffer
	realMain([]string{"implement"}, func(k string) string { return e[k] }, &stdout, &stderr)
	if reason := readFailed(t, e, "implement"); !strings.HasPrefix(reason, "the workspace is not usable: ") {
		t.Errorf("reason = %q", reason)
	}
}

// TestReviewIsRouted: review runs the stage, which checks its input
// before anything else.
func TestReviewIsRouted(t *testing.T) {
	e := env(t, "review")
	var stdout, stderr bytes.Buffer
	realMain([]string{"review"}, func(k string) string { return e[k] }, &stdout, &stderr)
	if reason := readFailed(t, e, "review"); reason != "the input has no review object" {
		t.Errorf("reason = %q", reason)
	}
}

// TestT3_MintIsRouted: mint runs the stage, which checks its input before
// anything else (real-mint plan T3).
func TestT3_MintIsRouted(t *testing.T) {
	e := env(t, "mint")
	var stdout, stderr bytes.Buffer
	if code := realMain([]string{"mint"}, func(k string) string { return e[k] }, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d; stderr:\n%s", code, stderr.String())
	}
	if reason := readFailed(t, e, "mint"); reason != "the input has no mint object" {
		t.Errorf("reason = %q", reason)
	}
	if stdout.Len() != 0 {
		t.Errorf("a stage wrote to stdout: %q", stdout.String())
	}
}

// TestT3_HelpAndVersionDoNotSayMintIsUnsupported: neither the usage text
// (help, mint --help) nor version says mint is unsupported (real-mint plan
// T3).
func TestT3_HelpAndVersionDoNotSayMintIsUnsupported(t *testing.T) {
	e := env(t, "mint")
	for _, args := range [][]string{{"help"}, {"mint", "--help"}, {"version"}, {"version", "--json"}} {
		var stdout, stderr bytes.Buffer
		realMain(args, func(k string) string { return e[k] }, &stdout, &stderr)
		text := stdout.String() + stderr.String()
		if data, err := os.ReadFile(e[run.EnvResult]); err == nil {
			text += string(data)
		}
		if strings.Contains(text, "not supported") {
			t.Errorf("%v says mint is not supported:\n%s", args, text)
		}
	}
	var stdout, stderr bytes.Buffer
	realMain([]string{"help"}, os.Getenv, &stdout, &stderr)
	if !strings.Contains(stdout.String(), "  mint        propose the next plan\n") {
		t.Errorf("help does not list mint:\n%s", stdout.String())
	}
}

// TestAddressIsRouted: address runs the stage, which checks its input
// before anything else.
func TestAddressIsRouted(t *testing.T) {
	e := env(t, "address")
	var stdout, stderr bytes.Buffer
	if code := realMain([]string{"address"}, func(k string) string { return e[k] }, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d; stderr:\n%s", code, stderr.String())
	}
	if reason := readFailed(t, e, "address"); reason != "the input has no address object" {
		t.Errorf("reason = %q", reason)
	}
}

func TestFR18AC3_StageMismatchThroughCLI(t *testing.T) {
	e := env(t, "review")
	var stdout, stderr bytes.Buffer
	realMain([]string{"implement"}, func(k string) string { return e[k] }, &stdout, &stderr)
	if reason := readFailed(t, e, "implement"); !strings.Contains(reason, `stage "review"`) {
		t.Errorf("reason = %q", reason)
	}
}

func TestStageArgumentsAreFailed(t *testing.T) {
	cases := map[string][]string{
		`implement: unknown argument "--model" (usage: implement [--skill <name>] [--claude <path>] [--deadline-margin <duration>] [--unsandboxed] [-- <claude flags>])`:      {"--model", "x"},
		`implement: --skill is given more than once (usage: implement [--skill <name>] [--claude <path>] [--deadline-margin <duration>] [--unsandboxed] [-- <claude flags>])`: {"--skill", "a", "--skill", "b"},
		`implement: --skill needs a skill name (usage: implement [--skill <name>] [--claude <path>] [--deadline-margin <duration>] [--unsandboxed] [-- <claude flags>])`:      {"--skill"},
		// A claude flag outside the allow list fails the run before claude
		// starts, naming it (TECHNICAL-SPEC §7.2).
		`implement: claude flag "--dangerously-skip-permissions" isn't allowed (allowed: --model, --fallback-model, --effort, --append-system-prompt) (usage: implement [--skill <name>] [--claude <path>] [--deadline-margin <duration>] [--unsandboxed] [-- <claude flags>])`: {"--", "--model", "opus", "--dangerously-skip-permissions"},
		`implement: claude flag --model needs a value (write --model=<value> for a value that starts with -) (usage: implement [--skill <name>] [--claude <path>] [--deadline-margin <duration>] [--unsandboxed] [-- <claude flags>])`:                                          {"--", "--model", "--settings=x"},
	}
	for want, args := range cases {
		e := env(t, "implement")
		var stdout, stderr bytes.Buffer
		if code := realMain(append([]string{"implement"}, args...), func(k string) string { return e[k] }, &stdout, &stderr); code != 0 {
			t.Fatalf("exit = %d", code)
		}
		if reason := readFailed(t, e, "implement"); reason != want {
			t.Errorf("args %q: reason = %q, want %q", args, reason, want)
		}
	}
}

// TestD7_SkillFlagIsAccepted: --skill, --claude and --deadline-margin pass
// the argument check, so the stage's own input check is the result (work
// plan #4 D7, plan D3, D13).
func TestD7_SkillFlagIsAccepted(t *testing.T) {
	for _, args := range [][]string{
		{"--skill", "work-issue"}, {"--skill=work-issue"},
		{"--claude", "/x/claude"}, {"--claude=/x/claude", "--deadline-margin=30s"},
		{"--deadline-margin", "1m", "--skill", "review-pr"},
		// Allowed claude flags after "--" (TECHNICAL-SPEC §7.2).
		{"--", "--model", "opus", "--effort=high"}, {"--skill", "review-pr", "--", "--append-system-prompt", "Be terse."},
	} {
		e := env(t, "address")
		var stdout, stderr bytes.Buffer
		realMain(append([]string{"address"}, args...), func(k string) string { return e[k] }, &stdout, &stderr)
		if reason := readFailed(t, e, "address"); reason != "the input has no address object" {
			t.Errorf("args %q: reason = %q", args, reason)
		}
	}
}

func TestD7_VersionJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := realMain([]string{"version", "--json"}, os.Getenv, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d; stderr:\n%s", code, stderr.String())
	}
	var v map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %v: %q", err, stdout.String())
	}
	if len(v) != 2 {
		t.Errorf("keys = %v, want version and contracts only", v)
	}
	if s, ok := v["version"].(string); !ok || s == "" {
		t.Errorf("version = %v", v["version"])
	}
	cs, ok := v["contracts"].([]any)
	if !ok || len(cs) != 1 || cs[0] != "1.1" {
		t.Errorf("contracts = %v, want [1.1]", v["contracts"])
	}
}

func TestD7_VersionText(t *testing.T) {
	old := version
	version = "v9.8.7"
	defer func() { version = old }()
	var stdout, stderr bytes.Buffer
	if code := realMain([]string{"version"}, os.Getenv, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if got, want := stdout.String(), "agent-loop-claude v9.8.7\ncontract versions: 1.1\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// TestI3_5_InitHasNoSetup: init and init --check exit 64, which agent-loop
// init reads as "no setup" (INTEGRATION-SPEC §3.5, work plan #167 D7).
func TestI3_5_InitHasNoSetup(t *testing.T) {
	for _, args := range [][]string{{"init", "--check"}, {"init"}} {
		var stdout, stderr bytes.Buffer
		if code := realMain(args, os.Getenv, &stdout, &stderr); code != 64 {
			t.Errorf("%q: exit = %d, want 64", args, code)
		}
		if !strings.Contains(stderr.String(), "no repository setup") || stdout.Len() != 0 {
			t.Errorf("%q: stdout %q, stderr %q", args, stdout.String(), stderr.String())
		}
	}
}

// TestI3_5_CheckArgsAcceptsWhatARunAccepts: check-args exits 0, printing
// nothing, for arguments a stage run accepts, agent flags included
// (INTEGRATION-SPEC §3.5, work plan #479 D4).
func TestI3_5_CheckArgsAcceptsWhatARunAccepts(t *testing.T) {
	for _, args := range [][]string{
		{"implement"},
		{"implement", "--", "--model", "opus", "--effort", "high"},
		{"review", "--skill", "review-pr", "--", "--fallback-model=sonnet"},
		{"address", "--deadline-margin", "1m", "--"},
		{"mint", "--unsandboxed", "--", "--append-system-prompt", "Be terse."},
	} {
		var stdout, stderr bytes.Buffer
		if code := realMain(append([]string{"check-args"}, args...), os.Getenv, &stdout, &stderr); code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}

// TestI3_5_CheckArgsRefuses: check-args exits 1 with the reason on stderr
// for a claude flag outside the allow list, a bad handler flag and a stage
// it doesn't run, and 2 without a stage (INTEGRATION-SPEC §3.5,
// TECHNICAL-SPEC §7.2, work plan #479 D4).
func TestI3_5_CheckArgsRefuses(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"implement", "--", "--model", "opus", "--dangerously-skip-permissions"}, ExitRefused,
			`agent-loop-claude check-args: implement: claude flag "--dangerously-skip-permissions" isn't allowed (allowed: --model, --fallback-model, --effort, --append-system-prompt) (usage: implement `},
		{[]string{"review", "--model", "opus"}, ExitRefused, `agent-loop-claude check-args: review: unknown argument "--model"`},
		{[]string{"address", "--skill", "a b"}, ExitRefused, `invalid skill name "a b"`},
		{[]string{"merge", "--", "--model", "opus"}, ExitRefused, `agent-loop-claude check-args: "merge" isn't a stage this handler runs`},
		{nil, ExitUsage, "usage: agent-loop-claude check-args <stage> [args...]"},
	} {
		var stdout, stderr bytes.Buffer
		code := realMain(append([]string{"check-args"}, c.args...), os.Getenv, &stdout, &stderr)
		if code != c.code || stdout.Len() != 0 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%q: exit %d (want %d), stdout %q, stderr %q, want %q", c.args, code, c.code, stdout.String(), stderr.String(), c.want)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no command":       nil,
		"unknown command":  {"materialise"},
		"bad version flag": {"version", "--yaml"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := realMain(args, os.Getenv, &stdout, &stderr); code != ExitUsage {
				t.Errorf("exit = %d, want %d", code, ExitUsage)
			}
			if !strings.Contains(stderr.String(), "usage:") {
				t.Errorf("stderr = %q", stderr.String())
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if code := realMain([]string{"help"}, os.Getenv, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "usage:") {
		t.Errorf("help: exit = %d, stdout = %q", code, stdout.String())
	}
}

// TestBinaryExitCodes runs the built program as the worker does: the
// exit code is 0 when a result was written and non-zero only when none
// could be (plan D2).
func TestBinaryExitCodes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "agent-loop-claude")
	build := exec.Command("go", "build", "-ldflags", "-X main.version=v0.0.0-test", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	runBin := func(e map[string]string, args ...string) (int, string) {
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		for k, v := range e {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), stdout.String()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, stdout.String()
	}

	e := env(t, "mint")
	if code, _ := runBin(e, "mint"); code != 0 {
		t.Errorf("mint: exit = %d, want 0", code)
	}
	readFailed(t, e, "mint")

	e = env(t, "implement")
	e[run.EnvContract] = "2.0"
	if code, _ := runBin(e, "implement"); code != 0 {
		t.Errorf("contract 2.0: exit = %d, want 0", code)
	}
	if reason := readFailed(t, e, "implement"); !strings.Contains(reason, "contract 2.0 is not supported") {
		t.Errorf("contract 2.0: reason = %q", reason)
	}

	e = env(t, "implement")
	delete(e, run.EnvResult)
	if code, _ := runBin(e, "implement"); code != run.ExitNoResult {
		t.Errorf("no result path: exit = %d, want %d", code, run.ExitNoResult)
	}

	if code, _ := runBin(nil, "bogus"); code != ExitUsage {
		t.Errorf("unknown command: exit = %d, want %d", code, ExitUsage)
	}
	code, out := runBin(nil, "version", "--json")
	if code != 0 || strings.TrimSpace(out) != `{"version":"v0.0.0-test","contracts":["1.1"]}` {
		t.Errorf("version --json: exit = %d, out = %q", code, out)
	}
}

// TestI12_4_VersionIsTheRelease: a plain build (no -ldflags), as `go
// install` from the clone makes, reports release 0.5.0 and contract 1.1
// (work plan #11 D1).
func TestI12_4_VersionIsTheRelease(t *testing.T) {
	if Release != "0.5.0" || version != Release {
		t.Fatalf("Release = %q, version = %q, want 0.5.0", Release, version)
	}
	var stdout, stderr bytes.Buffer
	if code := realMain([]string{"version"}, os.Getenv, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d; stderr:\n%s", code, stderr.String())
	}
	if got, want := stdout.String(), "agent-loop-claude 0.5.0\ncontract versions: 1.1\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	stdout.Reset()
	if code := realMain([]string{"version", "--json"}, os.Getenv, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d; stderr:\n%s", code, stderr.String())
	}
	if got, want := strings.TrimSpace(stdout.String()), `{"version":"0.5.0","contracts":["1.1"]}`; got != want {
		t.Errorf("version --json = %q, want %q", got, want)
	}
}
