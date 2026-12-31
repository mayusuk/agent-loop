package releasegate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/profile"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const minimalProfile = `[tracker]
repo = "o/agent-loop-sandbox"
[code_host]
repo = "o/agent-loop-sandbox"
[identities]
coder    = "secret://github-app/coder"
reviewer = "secret://github-app/reviewer"
loop     = "secret://github-app/loop"
owners   = [{ login = "o", id = 1 }]
[stages.implement]
command  = ["agent-loop-claude", "implement"]
contract = "1.0"
[stages.review]
command  = ["agent-loop-claude", "review"]
contract = "1.0"
[stages.address]
command  = ["agent-loop-claude", "address"]
contract = "1.0"
`

// jsonLines builds `go test -json` output: each test's status in order.
func jsonLines(pkg string, tests ...[2]string) []byte {
	var b strings.Builder
	for _, t := range tests {
		ev := func(action, out string) {
			e := map[string]any{"Action": action, "Package": pkg, "Test": t[0]}
			if out != "" {
				e["Output"] = out
			}
			if action != "output" && action != "run" {
				e["Elapsed"] = 1.5
			}
			j, _ := json.Marshal(e)
			b.Write(j)
			b.WriteByte('\n')
		}
		ev("run", "")
		ev("output", "some output for "+t[0]+"\n")
		if t[1] == "skip" {
			ev("output", "    skipped because reasons\n")
		}
		ev(t[1], "")
	}
	return []byte(b.String())
}

// mustWrite writes a fixture file and fails the test when it can't.
func mustWrite(t *testing.T, name, data string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), perm); err != nil {
		t.Fatal(err)
	}
}

type fakeGate struct {
	t        *testing.T
	results  map[string][][2]string // by pattern
	goErr    map[string]error
	started  []string
	stopped  int
	startErr error
	ran      []string
	temporal []string // addresses handed out, one per server
	tempStop int
	envs     map[string][]string // GoTest env by run name
	specs    []ServerSpec
	events   []string
	delivery map[string]string // the report the test writes, by run name
	projects string            // the record that step 12's test writes
}

func (f *fakeGate) runner() *Runner {
	dir := f.t.TempDir()
	base := filepath.Join(dir, "base.toml")
	if err := os.WriteFile(base, []byte(minimalProfile), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return &Runner{
		Dir: filepath.Join(dir, "w"), Base: base, E2EBase: base, ClaudeHandler: "/bin/agent-loop-claude", AgentVar: "ANTHROPIC_API_KEY",
		StartTemporal: func(ctx context.Context, d string) (string, func() error, error) {
			addr := fmt.Sprintf("127.0.0.1:%d", 20000+len(f.temporal))
			f.temporal = append(f.temporal, addr)
			f.events = append(f.events, "temporal")
			return addr, func() error { f.tempStop++; return nil }, nil
		},
		Secrets: SecretsSource{Backend: "keychain"},
		GoTest: func(ctx context.Context, r Run, env []string) ([]byte, error) {
			f.ran = append(f.ran, r.Name)
			if f.envs == nil {
				f.envs = map[string][]string{}
			}
			f.envs[r.Name] = env
			if !contains(env, "AGENT_LOOP_LIVE=1") {
				f.t.Errorf("run %s without AGENT_LOOP_LIVE=1", r.Name)
			}
			for _, kv := range env {
				if p, ok := strings.CutPrefix(kv, "AGENT_LOOP_LIVE_DELIVERY_REPORT="); ok {
					if rep := f.delivery[r.Name]; rep != "" {
						mustWrite(f.t, p, rep, 0o600)
					}
				}
				if p, ok := strings.CutPrefix(kv, "AGENT_LOOP_LIVE_PROJECTS_REPORT="); ok && f.projects != "" {
					mustWrite(f.t, p, f.projects, 0o600)
				}
			}
			return jsonLines(r.Pkg, f.results[r.Pattern]...), f.goErr[r.Pattern]
		},
		StartServer: func(ctx context.Context, s ServerSpec) (func() error, error) {
			if f.startErr != nil {
				return nil, f.startErr
			}
			f.started = append(f.started, s.Config)
			f.specs = append(f.specs, s)
			f.events = append(f.events, "server")
			s.Started(4242)
			return func() error { f.stopped++; return nil }, nil
		},
		Env: func(ctx context.Context, tier int) ([]string, error) {
			return []string{"AGENT_LOOP_GITHUB_REPO=o/x"}, nil
		},
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func passing(t *testing.T) *fakeGate {
	return &fakeGate{t: t, results: map[string][][2]string{
		"^TestLiveTemporal_(DevServer|ComposeStack|CapableHostWait|Upgrade|FR12AC5_MovedItemRunsOnTheNewBuild)$": {{"TestLiveTemporal_DevServer", "pass"}, {"TestLiveTemporal_ComposeStack", "pass"}, {"TestLiveTemporal_CapableHostWait", "pass"}, {"TestLiveTemporal_Upgrade", "pass"}, {"TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild", "pass"}},
		"^TestLiveConformance$":                  {{"TestLiveConformance", "pass"}, {"TestLiveConformance/C1", "pass"}},
		"^TestScenario11_1_Live$":                {{"TestScenario11_1_Live", "pass"}},
		"^TestScenario11_1_Live_Step9$":          {{"TestScenario11_1_Live_Step9", "pass"}},
		"^TestScenario11_2_Live$":                {{"TestScenario11_2_Live", "pass"}, {"TestScenario11_2_Live/Step11_CapabilityHosts", "pass"}},
		"^TestScenario_GateFix_Live$":            {{"TestScenario_GateFix_Live", "pass"}, {"TestScenario_GateFix_Live/GateFixBeforeReview", "pass"}},
		"^TestScenario11_2_Live_Step10$":         {{"TestScenario11_2_Live_Step10", "pass"}},
		"^TestScenario11_3_Live_Step12$":         {{"TestScenario11_3_Live_Step12", "pass"}},
		"^TestRealDelivery_Live$/^LocalRunner$":  {{"TestRealDelivery_Live", "pass"}, {"TestRealDelivery_Live/LocalRunner", "pass"}},
		"^TestRealDelivery_Live$/^DockerRunner$": {{"TestRealDelivery_Live", "pass"}, {"TestRealDelivery_Live/DockerRunner", "pass"}},
	}, projects: passingProjects, delivery: map[string]string{
		"real delivery, local runner":  `[{"runner":"local","issues":[{"title":"Add a --version flag","passed":true,"attempts":[{"item":"7","merged":true,"rounds":2,"duration_ns":90000000000}]}]}]`,
		"real delivery, docker runner": `[{"runner":"docker","issues":[{"title":"Fix the wordcount off-by-one","passed":true,"attempts":[{"item":"8","merged":false,"rounds":1,"duration_ns":1000000000,"failures":["not merged"]},{"item":"9","merged":true,"rounds":3,"duration_ns":120000000000}]}]}]`,
	}}
}

func TestT4_AllTiersPass(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { return nil }}}
	res := r.Execute(context.Background(), nil, "abc123", map[string]string{"go": "go1.25"})
	if res.FirstFailure != "" || len(res.Tiers) != 5 {
		t.Fatalf("result %+v", res)
	}
	// Tier 4 completes the set: only a full run with it can be a pass.
	if !res.Complete || !res.Passed {
		t.Fatalf("a full run must pass: %+v", res)
	}
	// One server for tier 0, four for tier 3, four for tier 4, all stopped, each on its own Temporal.
	if len(f.started) != 9 || f.stopped != 9 || len(f.temporal) != 9 || f.tempStop != 9 {
		t.Fatalf("servers started %d, stopped %d, want 9 each", len(f.started), f.stopped)
	}
}

func TestT4_AFailureStopsLaterTiers(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "fail"}}
	res := f.runner().Execute(context.Background(), nil, "c", nil)
	if len(res.Tiers) != 3 || res.Tiers[2].Status != Fail || !strings.Contains(res.FirstFailure, "tier 2") {
		t.Fatalf("result %+v", res)
	}
	for _, name := range f.ran {
		if strings.HasPrefix(name, "11.") {
			t.Fatalf("tier 3 ran after tier 2 failed: %v", f.ran)
		}
	}
}

func TestT4_AnUnexpectedSkipFailsTheTier(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "pass"}, {"TestLiveConformance/C10", "skip"}}
	res := f.runner().Execute(context.Background(), []int{2}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "skip") {
		t.Fatalf("result %+v", res)
	}
	// A skipped required test fails too.
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "skip"}}
	if res := f.runner().Execute(context.Background(), []int{2}, "c", nil); res.Tiers[0].Status != Fail {
		t.Fatalf("a skipped required test passed: %+v", res)
	}
}

func TestT4_AMissingExpectedTestFails(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$"] = nil
	res := f.runner().Execute(context.Background(), []int{2}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "did not run") {
		t.Fatalf("result %+v", res)
	}
}

func TestT4_ABuildFailureOrExitWithoutATestFails(t *testing.T) {
	f := passing(t)
	f.goErr = map[string]error{"^TestLiveConformance$": errors.New("exit status 1")}
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "pass"}}
	res := f.runner().Execute(context.Background(), []int{2}, "c", nil)
	if res.Tiers[0].Status != Fail {
		t.Fatalf("a go test failure with every test passing counted as a pass: %+v", res)
	}
}

func TestT4_AServerThatWontStartFailsTier0AndStopsTheRun(t *testing.T) {
	f := passing(t)
	f.startErr = errors.New("connecting to Temporal: refused")
	res := f.runner().Execute(context.Background(), nil, "c", nil)
	if len(res.Tiers) != 1 || res.Tiers[0].N != 0 || res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "the server starts") {
		t.Fatalf("result %+v", res)
	}
	if len(f.ran) != 0 {
		t.Fatalf("tests ran after tier 0 failed: %v", f.ran)
	}
}

func TestT4_APreflightFailureDoesNotHideTheOthers(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{
		{Name: "a", Do: func(context.Context) error { return errors.New("no a") }},
		{Name: "b", Do: func(context.Context) error { return errors.New("no b") }},
	}
	res := r.Execute(context.Background(), []int{0}, "c", nil)
	n := 0
	for _, tt := range res.Tiers[0].Tests {
		if tt.Status == Fail {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("failed checks %d, want both listed: %+v", n, res.Tiers[0].Tests)
	}
}

func TestT4_ASubsetIsNeverAPass(t *testing.T) {
	f := passing(t)
	res := f.runner().Execute(context.Background(), []int{1, 2}, "c", nil)
	if res.FirstFailure != "" || res.Complete || res.Passed {
		t.Fatalf("subset result %+v", res)
	}
	if !strings.Contains(Report(res), "INCOMPLETE") {
		t.Fatal("the report of a subset doesn't say so")
	}
}

func TestT4_Tier3WritesEachRunsProfile(t *testing.T) {
	f := passing(t)
	r := f.runner()
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	if res.Tiers[0].Status != Pass {
		t.Fatalf("%+v", res)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(r.Dir, name, "profile.toml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if p := read("tier3-0"); !strings.Contains(p, "local-unsandboxed") || !strings.Contains(p, "daily_agent_runs = 1000") {
		t.Fatalf("steps 1-8 profile: %s", p)
	}
	if p := read("tier3-1"); !strings.Contains(p, "daily_agent_runs = 4") || !strings.Contains(p, "timezone") {
		t.Fatalf("step 9 profile: %s", p)
	}
	if p := read("tier3-2"); !strings.Contains(p, `"x"`) || !strings.Contains(p, `"agent"`) {
		t.Fatalf("11.2 profile: %s", p)
	}
}

// Issue #392 (replacing release-gate plan D8's zone and wait): the step 9
// test clock puts 00:00 of the project's day Step9Lead after the config is
// written, at any time of day, and Step9Lead is a few minutes (D10).
func TestIssue392_Step9ClockOffsetPutsMidnightAFewMinutesAhead(t *testing.T) {
	if Step9Lead > 10*time.Minute || Step9Lead < 7*time.Minute {
		t.Fatalf("Step9Lead %s: step 9 must cross 00:00 within a few minutes, and the test needs 7", Step9Lead)
	}
	for _, base := range []time.Time{
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC),
	} {
		for m := 0; m < 24*60; m += 7 {
			start := base.Add(time.Duration(m)*time.Minute + 13*time.Second + 400*time.Millisecond)
			off := Step9ClockOffset(start)
			if off <= -Step9Lead || off >= 24*time.Hour-Step9Lead || off != off.Truncate(time.Second) {
				t.Fatalf("start %s: offset %s", start.Format("15:04:05"), off)
			}
			utc, _ := time.LoadLocation(Step9Zone)
			loc := core.DayLocation(utc, off, start)
			if d := core.NextDayBoundary(start, loc).Sub(start); d < Step9Lead-time.Second || d > Step9Lead {
				t.Fatalf("start %s, offset %s: 00:00 is %s after the start", start.Format("15:04:05"), off, d)
			}
		}
	}
}

func TestT4_ReportAndResultHoldNoSecrets(t *testing.T) {
	f := passing(t)
	tok := "ghs_" + strings.Repeat("a1B2", 8)
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "fail"}}
	r := f.runner()
	r.Scrub = []string{"hunter2-secret-value"}
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		out := string(jsonLines(run.Pkg, f.results[run.Pattern]...))
		if run.Name == "conformance" {
			leak, _ := json.Marshal(map[string]any{"Action": "output", "Package": run.Pkg, "Test": "TestLiveConformance",
				"Output": fmt.Sprintf("token %s and hunter2-secret-value and -----BEGIN RSA PRIVATE KEY-----\n", tok)})
			out = string(leak) + "\n" + out
		}
		return []byte(out), nil
	}
	res := r.Execute(context.Background(), []int{1, 2}, "c", map[string]string{"go": "go1.25"})
	dir := t.TempDir()
	if err := WriteReport(dir, res, r.Scrub); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"release-gate-report.md", "release-gate-result.json"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if TokenShape.Match(b) || strings.Contains(string(b), "hunter2") {
			t.Fatalf("%s holds a secret:\n%s", name, b)
		}
	}
	// A result that does hold one is refused, not written.
	res.Tiers[0].Tests[0].Detail = tok
	if err := WriteReport(t.TempDir(), res, nil); err == nil {
		t.Fatal("a report with a token was written")
	}
}

func TestT4_ReportNamesTheCommitToolsAndFirstFailure(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "fail"}}
	res := f.runner().Execute(context.Background(), []int{2}, "deadbeef", map[string]string{"go": "go1.25"})
	md := Report(res)
	for _, want := range []string{"deadbeef", "go: go1.25", "First failure", "FAILED", "TestLiveConformance"} {
		if !strings.Contains(md, want) {
			t.Errorf("report lacks %q:\n%s", want, md)
		}
	}
}

func TestT4_ExecServerWaitsForTheSocketAndStopsTheProcess(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "api.sock")
	script := filepath.Join(dir, "fake-server.sh")
	mustWrite(t, script, "#!/bin/sh\nsleep 1; : > \"$FAKE_SOCKET\"\nexec sleep 60\n", 0o755)
	stop, err := ExecServer{Cmd: []string{script}, Wait: 20 * time.Second}.Start(context.Background(),
		ServerSpec{Config: "c.toml", Log: filepath.Join(dir, "log"), Socket: sock, Env: []string{"FAKE_SOCKET=" + sock}})
	if err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestT4_ExecServerReportsAServerThatExits(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-server.sh")
	mustWrite(t, script, "#!/bin/sh\necho 'connecting to Temporal: refused' >&2\nexit 1\n", 0o755)
	_, err := ExecServer{Cmd: []string{script}, Wait: 20 * time.Second}.Start(context.Background(),
		ServerSpec{Config: "c.toml", Log: filepath.Join(dir, "log"), Socket: filepath.Join(dir, "none.sock")})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err %v", err)
	}
}

func TestT4_ParseTestJSONReportsAPackageFailure(t *testing.T) {
	out := []byte(`{"Action":"output","Package":"p","Output":"build failed\n"}` + "\n" + `{"Action":"fail","Package":"p","Elapsed":0.1}` + "\n")
	ts, err := ParseTestJSON(out, nil)
	if err != nil || len(ts) != 1 || ts[0].Status != Fail || !strings.Contains(ts[0].Detail, "build failed") {
		t.Fatalf("%+v %v", ts, err)
	}
}

func TestT4_CheckSecretsListsTheMissingNamesNotValues(t *testing.T) {
	err := CheckSecrets(context.Background(), func(_ context.Context, n string) (string, error) {
		if n == "gate/bot_token" {
			return "", errors.New("nope")
		}
		return "value-" + n, nil
	})
	if err == nil || !strings.Contains(err.Error(), "gate/bot_token") || strings.Contains(err.Error(), "value-") {
		t.Fatalf("err %v", err)
	}
}

// getter returns a secrets lookup holding exactly the named secrets.
func getter(stored ...string) func(context.Context, string) (string, error) {
	return func(_ context.Context, n string) (string, error) {
		if slices.Contains(stored, n) {
			return "value-" + n, nil
		}
		return "", errors.New("missing")
	}
}

// With both agent credentials stored the OAuth token wins; with one, that
// one; with none, "" (work plan #300 D1, issue #300).
func TestI300_ChooseAgentCredentialPrefersTheSubscriptionToken(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		stored []string
		want   string
	}{
		{[]string{"claude_code_oauth_token"}, "CLAUDE_CODE_OAUTH_TOKEN"},
		{[]string{"anthropic_api_key"}, "ANTHROPIC_API_KEY"},
		{[]string{"anthropic_api_key", "claude_code_oauth_token"}, "CLAUDE_CODE_OAUTH_TOKEN"},
		{nil, ""},
	} {
		if got := ChooseAgentCredential(ctx, getter(c.stored...)); got != c.want {
			t.Errorf("stored %v: got %q, want %q", c.stored, got, c.want)
		}
	}
}

// The preflight needs one credential, and names both when neither is stored.
func TestI300_CheckSecretsNeedsOneAgentCredentialAndNamesBoth(t *testing.T) {
	ctx := context.Background()
	base := slices.Clone(SecretNames)
	if err := CheckSecrets(ctx, getter(append(slices.Clone(base), "claude_code_oauth_token")...)); err != nil {
		t.Errorf("the OAuth token alone: %v", err)
	}
	if err := CheckSecrets(ctx, getter(append(slices.Clone(base), "anthropic_api_key")...)); err != nil {
		t.Errorf("the API key alone: %v", err)
	}
	err := CheckSecrets(ctx, getter(base...))
	if err == nil || !strings.Contains(err.Error(), "claude_code_oauth_token") || !strings.Contains(err.Error(), "anthropic_api_key") {
		t.Fatalf("neither stored: %v", err)
	}
	if strings.Contains(err.Error(), "value-") {
		t.Fatalf("the error holds a value: %v", err)
	}
}

// Both credentials are scrubbed, whichever is in use, and a subscription
// token shape is caught by Ensure.
func TestI300_TheAgentCredentialsAreScrubbed(t *testing.T) {
	vals := SecretValues(context.Background(), getter("claude_code_oauth_token", "anthropic_api_key"))
	text := "a value-claude_code_oauth_token b value-anthropic_api_key c"
	if got := Scrub(text, vals); strings.Contains(got, "value-") {
		t.Fatalf("scrubbed: %q", got)
	}
	if Ensure("token sk-ant-oat01-abcdefghijklmnop", nil) == nil {
		t.Fatal("Ensure passed a subscription token")
	}
	if Ensure(text, vals) == nil {
		t.Fatal("Ensure passed a known value")
	}
}

func TestT4_Tier1RequiresTheCapableHostWaitTest(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveTemporal_(DevServer|ComposeStack|CapableHostWait|Upgrade|FR12AC5_MovedItemRunsOnTheNewBuild)$"] = [][2]string{{"TestLiveTemporal_DevServer", "pass"}, {"TestLiveTemporal_ComposeStack", "pass"}}
	res := f.runner().Execute(context.Background(), []int{1}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "TestLiveTemporal_CapableHostWait did not run") {
		t.Fatalf("result %+v", res)
	}
	if got := Tiers()[1].Runs[0].Pattern; !strings.Contains(got, "CapableHostWait") {
		t.Fatalf("tier 1 pattern %q", got)
	}
}

// TestFR12AC5_Tier1RequiresTheUpgradeTests: tier 1 runs and requires the
// upgrade from the previous release and the move of a pinned item
// (TECHNICAL-SPEC §14, work plan #531 D8); one that doesn't run fails it.
func TestFR12AC5_Tier1RequiresTheUpgradeTests(t *testing.T) {
	run := Tiers()[1].Runs[0]
	for _, name := range []string{"TestLiveTemporal_Upgrade", "TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild"} {
		if !regexp.MustCompile(run.Pattern).MatchString(name) || !slices.Contains(run.Expect, name) {
			t.Errorf("tier 1 (pattern %q, expect %v) doesn't require %s", run.Pattern, run.Expect, name)
		}
		f := passing(t)
		var rest [][2]string
		for _, r := range f.results[run.Pattern] {
			if r[0] != name {
				rest = append(rest, r)
			}
		}
		f.results[run.Pattern] = rest
		res := f.runner().Execute(context.Background(), []int{1}, "c", nil)
		if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, name+" did not run") {
			t.Errorf("without %s: result %+v", name, res)
		}
	}
}

func TestT4_EveryServerRunGetsItsOwnTemporalAndConfig(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if res := r.Execute(context.Background(), []int{3}, "c", nil); res.Tiers[0].Status != Pass {
		t.Fatalf("%+v", res)
	}
	seen := map[string]bool{}
	for i, s := range f.specs {
		if s.Temporal != f.temporal[i] || seen[s.Temporal] {
			t.Fatalf("server %d on %q, Temporal servers %v", i, s.Temporal, f.temporal)
		}
		seen[s.Temporal] = true
		b, err := os.ReadFile(s.Config)
		if err != nil || !strings.Contains(string(b), fmt.Sprintf("address = %q", s.Temporal)) {
			t.Fatalf("deployment %d does not point at %s: %s %v", i, s.Temporal, b, err)
		}
	}
	dbs := map[string]bool{}
	for _, s := range f.specs {
		b, _ := os.ReadFile(s.Config)
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "path = ") && strings.Contains(l, "projection.db") {
				if dbs[l] {
					t.Fatalf("two runs share %s", l)
				}
				dbs[l] = true
			}
		}
	}
	if len(dbs) != 4 || f.tempStop != 4 {
		t.Fatalf("projection DBs %v, Temporal stopped %d", dbs, f.tempStop)
	}
}

// Issue #392: step 9 no longer waits; its server and test get the live
// test clock, and its profile uses Etc/UTC.
func TestIssue392_Step9GetsTheTestClockAndDoesNotWait(t *testing.T) {
	f := passing(t)
	r := f.runner()
	now := time.Date(2026, 12, 8, 12, 45, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	if res := r.Execute(context.Background(), []int{3}, "c", nil); res.Tiers[0].Status != Pass {
		t.Fatalf("%+v", res)
	}
	want := []string{"temporal", "server", "temporal", "server", "temporal", "server", "temporal", "server"}
	if strings.Join(f.events, ",") != strings.Join(want, ",") {
		t.Fatalf("events %v, want %v", f.events, want)
	}
	// 12:45 UTC: 00:00 is 11h15m away, so the day is counted 11h5m ahead (Step9Lead 10m).
	if got := envValue(f.envs["11.1 step 9"], profile.LiveClockEnv); got != "11h5m0s" {
		t.Fatalf("step 9 test env %s = %q", profile.LiveClockEnv, got)
	}
	if got := envValue(f.specs[1].Env, profile.LiveClockEnv); got != "11h5m0s" {
		t.Fatalf("step 9 server env %s = %q", profile.LiveClockEnv, got)
	}
	if envValue(f.specs[1].Env, "AGENT_LOOP_LIVE") != "1" {
		t.Fatal("the server would refuse the clock without AGENT_LOOP_LIVE=1")
	}
	for _, i := range []int{0, 2} {
		if envValue(f.specs[i].Env, profile.LiveClockEnv) != "" {
			t.Fatalf("server %d has the test clock", i)
		}
	}
	for _, name := range []string{"11.1 steps 1-8", "11.2"} {
		if envValue(f.envs[name], profile.LiveClockEnv) != "" {
			t.Fatalf("%s has the test clock", name)
		}
	}
	b, _ := os.ReadFile(filepath.Join(r.Dir, "tier3-1", "profile.toml"))
	if !strings.Contains(string(b), `timezone = "Etc/UTC"`) {
		t.Fatalf("step 9 profile %s", b)
	}
}

func envValue(env []string, key string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, key+"="); ok {
			return v
		}
	}
	return ""
}

func TestT4_EachTierPassesItsEnvironment(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if res := r.Execute(context.Background(), []int{1, 2, 3}, "c", nil); res.Tiers[len(res.Tiers)-1].Status != Pass {
		t.Fatalf("%+v", res)
	}
	if envValue(f.envs["temporal"], "AGENT_LOOP_COMPOSE") != "1" {
		t.Fatalf("tier 1 env %v", f.envs["temporal"])
	}
	if envValue(f.envs["conformance"], "AGENT_LOOP_COMPOSE") != "" || envValue(f.envs["conformance"], "AGENT_LOOP_LIVE_CONFIG") != "" {
		t.Fatalf("tier 2 env %v", f.envs["conformance"])
	}
	for i, name := range []string{"11.1 steps 1-8", "11.1 step 9", "11.2"} {
		env := f.envs[name]
		dir := filepath.Join(r.Dir, fmt.Sprintf("tier3-%d", i))
		if got := envValue(env, "AGENT_LOOP_LIVE_CONFIG"); got != filepath.Join(dir, "deployment.toml") {
			t.Errorf("%s: config %q", name, got)
		}
		if envValue(env, "AGENT_LOOP_COMPOSE") != "" || envValue(env, "AGENT_LOOP_LIVE_SERVER_LOG") != filepath.Join(dir, "server.log") {
			t.Errorf("%s: env %v", name, env)
		}
		if got := envValue(env, "AGENT_LOOP_LIVE_LOG_DIR"); got != dir {
			t.Errorf("%s: log dir %q, want the run directory %q", name, got, dir)
		}
		handler := envValue(env, "AGENT_LOOP_LIVE_HANDLER")
		prof, _ := os.ReadFile(filepath.Join(dir, "profile.toml"))
		if handler == "" || !strings.Contains(string(prof), handler) || envValue(env, "AGENT_LOOP_LIVE_HANDLER_SOCKET") != handler+".sock" && !strings.HasSuffix(envValue(env, "AGENT_LOOP_LIVE_HANDLER_SOCKET"), "h.sock") {
			t.Errorf("%s: handler %q socket %q not in profile %s", name, handler, envValue(env, "AGENT_LOOP_LIVE_HANDLER_SOCKET"), prof)
		}
	}
}

func TestT4_ADirtyTreeIsNeverAPass(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Dirty = true
	res := r.Execute(context.Background(), nil, "c", nil)
	if !res.Complete || res.FirstFailure != "" || !res.Dirty || res.Passed {
		t.Fatalf("dirty run: %+v", res)
	}
	if res := passing(t).runner().Execute(context.Background(), nil, "c", nil); res.Dirty || !res.Passed {
		t.Fatalf("a clean complete run must pass: %+v", res)
	}
}

func TestT4_TheChildEnvironmentDropsTheCallersTemporal(t *testing.T) {
	base := []string{"PATH=/bin", "AGENT_LOOP_TEMPORAL_ADDRESS=outside:7233", "AGENT_LOOP_TEMPORAL_NAMESPACE=prod", "AGENT_LOOP_TEMPORAL_ADDRESS_X=keep"}
	got := ChildEnv(base, []string{"AGENT_LOOP_LIVE=1"})
	want := []string{"PATH=/bin", "AGENT_LOOP_TEMPORAL_ADDRESS_X=keep", "AGENT_LOOP_LIVE=1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestT4_APrivateKeyIsScrubbedInFullAndBlocksTheReport(t *testing.T) {
	body := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC"
	pem := "-----BEGIN PRIVATE KEY-----\n" + body + "\nabcdef0123456789abcdef\n-----END PRIVATE KEY-----"
	got := Scrub("server said:\n"+pem+"\nafter", nil)
	if strings.Contains(got, body) || strings.Contains(got, "END PRIVATE") || !strings.Contains(got, "after") {
		t.Fatalf("scrubbed: %q", got)
	}
	if Ensure(pem, nil) == nil || Ensure(body, []string{body}) == nil {
		t.Fatal("Ensure passed a key")
	}
	// SecretValues adds the key and each of its lines, so a body line with
	// no header is scrubbed (tier 0 runs before any credentials are read).
	vals := SecretValues(context.Background(), func(_ context.Context, n string) (string, error) {
		if n == "github-app/coder/private_key" {
			return pem, nil
		}
		return "", errors.New("none")
	})
	if got := Scrub("tail: "+body+" end", vals); strings.Contains(got, body) {
		t.Fatalf("body line not scrubbed: %q", got)
	}
}

// The tier-4 profile's agent_secrets lists the chosen credential only.
func TestI300_Tier4ProfileListsTheChosenCredential(t *testing.T) {
	for _, v := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"} {
		f := passing(t)
		r := f.runner()
		r.AgentVar = v
		if res := r.Execute(context.Background(), []int{4}, "c", nil); res.Tiers[0].Status != Pass {
			t.Fatalf("%s: %+v", v, res)
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(f.specs[0].Config), "profile.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `agent_secrets = ["`+v+`"]`) {
			t.Errorf("%s: profile lacks it:\n%s", v, b)
		}
	}
	r := passing(t).runner()
	r.AgentVar = ""
	if err := r.claudeStages(map[string]any{}, DeliveryLocal); err == nil || !strings.Contains(err.Error(), "anthropic_api_key") {
		t.Errorf("no credential: %v", err)
	}
}

// A full run without tier 4 is not a pass (release-gate plan D3).
func TestT5_ARunWithoutTier4IsNotAPass(t *testing.T) {
	res := passing(t).runner().Execute(context.Background(), []int{0, 1, 2, 3}, "c", nil)
	if res.Complete || res.Passed || res.FirstFailure != "" {
		t.Fatalf("%+v", res)
	}
}

// Tier 4's two runs read the e2e profile, put agent-loop-claude on the three
// stages with the agent secret, and record each issue's attempts, rounds and
// duration (work plan #274 D6 to D8).
func TestT5_Tier4RecordsDeliveryPerIssueAndConfiguresClaude(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.DockerImage = "agent-loop-base:dev"
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if len(res.Tiers) != 1 || res.Tiers[0].Status != Pass || len(res.Tiers[0].Delivery) != 2 {
		t.Fatalf("%+v", res)
	}
	d := res.Tiers[0].Delivery[1]
	if d.Runner != "docker" || len(d.Issues[0].Attempts) != 2 || d.Issues[0].Attempts[1].Rounds != 3 {
		t.Fatalf("delivery %+v", d)
	}
	md := Report(res)
	for _, want := range []string{"Real delivery, local runner", "| Add a --version flag | pass | 1 | 2 | 1m30s |", "| Fix the wordcount off-by-one | pass | 2 | 3 | 2m1s |", "attempt 1 (item 8): not merged"} {
		if !strings.Contains(md, want) {
			t.Errorf("report lacks %q:\n%s", want, md)
		}
	}
	for i, runner := range []string{"local", "docker"} {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(f.specs[i].Config), "profile.toml"))
		if err != nil {
			t.Fatal(err)
		}
		p := string(b)
		for _, want := range []string{`runner = "` + runner + `"`, `agent_secrets = ["ANTHROPIC_API_KEY"]`, "daily_agent_runs = 60"} {
			if !strings.Contains(p, want) {
				t.Errorf("%s profile lacks %q:\n%s", runner, want, p)
			}
		}
		if runner == "docker" && !strings.Contains(p, `image = "agent-loop-base:dev"`) {
			t.Errorf("docker profile lacks the image:\n%s", p)
		}
		if runner == "local" && !strings.Contains(p, "/bin/agent-loop-claude") {
			t.Errorf("local profile lacks the handler:\n%s", p)
		}
	}
}

func TestT5_Tier4FailsWithoutAReportOrWithASecret(t *testing.T) {
	f := passing(t)
	f.delivery = map[string]string{}
	res := f.runner().Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "delivery report") {
		t.Fatalf("no report: %+v", res)
	}
	f = passing(t)
	f.delivery["real delivery, local runner"] = `[{"runner":"local","issues":[{"title":"x","attempts":[{"item":"1","failures":["leaked sk-ant-api03-abcdefghijkl"]}]}]}]`
	res = f.runner().Execute(context.Background(), []int{4}, "c", nil)
	if strings.Contains(Report(res), "sk-ant-api03") {
		t.Fatalf("the report holds a key: %s", Report(res))
	}
}

// Work plan #274 D12: a sub-tier runs one runner, is never Complete, and the
// worst case of one run fits the 6-hour Actions job limit.
func TestT5_Tier4SubTierRunsOneRunnerAndFitsAJob(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{"docker"}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if len(res.Tiers) != 1 || res.Tiers[0].Status != Pass || len(res.Tiers[0].Delivery) != 1 || res.Tiers[0].Delivery[0].Runner != "docker" {
		t.Fatalf("%+v", res)
	}
	if res.Complete || res.Passed {
		t.Fatalf("a sub-tier is never a pass: %+v", res)
	}
	const deadline, settle, issues, attempts = 40 * time.Minute, 10 * time.Minute, 3, 2
	worst := issues * attempts * (deadline + settle)
	if worst > 330*time.Minute || deliveryTimeout < worst || deliveryTimeout > 6*time.Hour {
		t.Fatalf("worst case %s, timeout %s", worst, deliveryTimeout)
	}
}

// A tier 0 check now carries a failing command's output (issue #307): a
// secret value anywhere in it, on any line, never reaches the result or the
// report.
func TestI307_PreflightCheckOutputIsScrubbed(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Scrub = []string{"hunter2-secret-value"}
	out := "agent-loop init --check: exit status 1\n"
	for i := range 30 {
		out += fmt.Sprintf("line %d\n", i)
	}
	out += "error   something: hunter2-secret-value\n"
	r.Checks = []Check{{Name: "agent-loop init --check on o/r", Do: func(context.Context) error { return errors.New(out) }}}
	res := r.Execute(context.Background(), []int{0}, "c", map[string]string{"go": "go1.25"})
	dir := t.TempDir()
	if err := WriteReport(dir, res, r.Scrub); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, name := range []string{"release-gate-report.md", "release-gate-result.json"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "hunter2-secret-value") {
			t.Fatalf("%s holds the secret:\n%s", name, b)
		}
		found = found || strings.Contains(string(b), "line 29")
	}
	if !found {
		t.Fatal("the check's output isn't in the report at all")
	}
}

// Issue #317: the scenario server never starts on the owner's default
// deployment, so its command gets --config.
func TestI317_ExecServerPassesConfig(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "api.sock")
	args := filepath.Join(dir, "args")
	script := filepath.Join(dir, "fake-server.sh")
	mustWrite(t, script, "#!/bin/sh\necho \"$@\" > \""+args+"\"\n: > \"$FAKE_SOCKET\"\nexec sleep 60\n", 0o755)
	stop, err := ExecServer{Cmd: []string{script, "server", "start"}, Wait: 20 * time.Second}.Start(context.Background(),
		ServerSpec{Config: "c.toml", Log: filepath.Join(dir, "log"), Socket: sock, Env: []string{"FAKE_SOCKET=" + sock}})
	if err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(args)
	if strings.TrimSpace(string(got)) != "server start --config c.toml" {
		t.Errorf("server args = %q", got)
	}
}

// Issue #330: every run starts from reset repositories, recorded in the report.
func TestT3_RunResetsTheRepositoriesBeforeTier0WhenAnyLiveTierRuns(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { f.events = append(f.events, "tier0"); return nil }}}
	resets, ranAtReset := 0, -1
	r.Reset = func(context.Context) ([]string, error) {
		resets++
		if resets == 1 {
			ranAtReset = len(f.ran)
		}
		f.events = append(f.events, "reset")
		return []string{"o/a: closed 2", "o/b: closed 0"}, nil
	}
	res := r.Execute(context.Background(), nil, "c", nil)
	// The first reset, one before each of tiers 2, 3 and 4 (#380), and one
	// before each of tier 4's docker run (#404), real mint (#430) and several
	// projects, which is also followed by one (#671).
	if resets != 8 || ranAtReset != 0 || !res.Passed {
		t.Fatalf("resets %d, tests run before it %d, result %+v", resets, ranAtReset, res)
	}
	if i, j := slices.Index(f.events, "tier0"), slices.Index(f.events, "reset"); j < 0 || i < j {
		t.Fatalf("reset must run before tier 0: %v", f.events)
	}
	if !strings.Contains(Report(res), "Reset before the live tiers") || !strings.Contains(Report(res), "o/a: closed 2") {
		t.Fatalf("the report does not record the reset:\n%s", Report(res))
	}
}

func TestT3_RunDoesNotResetForTier0Alone(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { return nil }}}
	r.Reset = func(context.Context) ([]string, error) { t.Error("reset ran for a tier 0 only run"); return nil, nil }
	r.Execute(context.Background(), []int{0}, "c", nil)
}

func TestT3_AFailedResetStopsTheRunBeforeAnyLiveTier(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Reset = func(context.Context) ([]string, error) { return nil, errors.New("boom") }
	tier0 := false
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { tier0 = true; return nil }}}
	res := r.Execute(context.Background(), nil, "c", nil)
	if res.Passed || !strings.Contains(res.FirstFailure, "reset before the run: boom") || len(f.ran) != 0 || tier0 {
		t.Fatalf("result %+v, ran %v, tier 0 ran %v", res, f.ran, tier0)
	}
}

// A subset with a live tier resets too; a failed tier 0 comes after the reset,
// so a missing ruleset that fails init --check is repaired first.
func TestT3_RunResetsForALiveSubsetAndAFailedTier0StillFollowsTheReset(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { f.events = append(f.events, "tier0"); return errors.New("drift") }}}
	r.Reset = func(context.Context) ([]string, error) {
		f.events = append(f.events, "reset")
		return []string{"o/a"}, nil
	}
	res := r.Execute(context.Background(), []int{0, 2}, "c", nil)
	if res.Passed || !strings.Contains(res.FirstFailure, "drift") || len(res.Resets) != 1 || len(f.ran) != 0 {
		t.Fatalf("result %+v, ran %v", res, f.ran)
	}
	if got := strings.Join(f.events, ","); !strings.HasPrefix(got, "reset,tier0") {
		t.Fatalf("events %s", got)
	}
}

// Work plan #339 D5: --run narrows tier 2's go test -run to the matching
// conformance cases, leaves other tiers alone, and is never a pass.
func TestT4_RunFilterNarrowsTier2AndIsNeverAPass(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$/^TestC(7|14)_"] = [][2]string{{"TestLiveConformance", "pass"}, {"TestLiveConformance/C7_x", "pass"}}
	var patterns []string
	r := f.runner()
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		patterns = append(patterns, run.Pattern)
		return inner(ctx, run, env)
	}
	r.Filter = "^TestC(7|14)_"
	res := r.Execute(context.Background(), []int{1, 2}, "c", nil)
	if res.FirstFailure != "" || res.Complete || res.Passed {
		t.Fatalf("filtered result %+v", res)
	}
	want := []string{"^TestLiveTemporal_(DevServer|ComposeStack|CapableHostWait|Upgrade|FR12AC5_MovedItemRunsOnTheNewBuild)$", "^TestLiveConformance$/^TestC(7|14)_"}
	if strings.Join(patterns, "|") != strings.Join(want, "|") {
		t.Fatalf("patterns %q, want %q", patterns, want)
	}
	// A full run with the filter set is still not complete.
	r2 := passing(t).runner()
	r2.Filter = "C1_"
	if res := r2.Execute(context.Background(), nil, "c", nil); res.Complete || res.Passed {
		t.Fatalf("filtered full run must not pass: %+v", res)
	}
}

// initDefaultProfile is what `agent-loop init` leaves in a clone: a daily
// limit of 20, a bigger WIP, and no gates (they come from the base branch).
const initDefaultProfile = `wip = 5
[tracker]
repo = "o/agent-loop-sandbox"
[code_host]
repo = "o/agent-loop-sandbox"
[identities]
coder = "secret://github-app/coder"
reviewer = "secret://github-app/reviewer"
loop = "secret://github-app/loop"
owners = [{ login = "o", id = "1" }]
[limits]
daily_agent_runs = 20
[stages.implement]
command = ["agent-loop-claude", "implement"]
contract = "1.0"
[stages.review]
command = ["agent-loop-claude", "review"]
contract = "1.0"
[stages.address]
command = ["agent-loop-claude", "address"]
contract = "1.0"
`

func TestI351_EveryTier3ProfilePassesTheScenarioCheck(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, v := range []Variant{{Scripted: true}, {Scripted: true, Step9: true}, {Scripted: true, ReviewCapabilities: ScenarioReviewCapabilities()}} {
		cfg, err := r.writeConfig(context.Background(), fmt.Sprintf("v%d", i), r.Base, v)
		if err != nil {
			t.Fatalf("variant %d: %v", i, err)
		}
		d, _ := profile.LoadDeployment(cfg.Deployment)
		prof, err := profile.LoadProfile(filepath.Join(filepath.Dir(cfg.Deployment), "profile.toml"), d)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckScenarioProfile(prof, v, cfg.Handler, cfg.HandlerSocket); err != nil {
			t.Errorf("variant %d: %v", i, err)
		}
		if len(prof.Gates) != 1 || prof.Gates[0] != "ci" {
			t.Errorf("variant %d: gates %v", i, prof.Gates)
		}
		// The init-written 1.0 is raised, so gate fixes run (work plan #489 D2).
		for _, st := range []string{"implement", "review", "address"} {
			if c := prof.Stages[st].Contract; c != contract.Version {
				t.Errorf("variant %d: %s contract %q, want %s", i, st, c, contract.Version)
			}
		}
	}
	// The check itself refuses the init defaults.
	d, _ := profile.LoadDeployment(mustPlain(t, r))
	prof, _ := profile.LoadProfile(r.Base, d)
	if err := CheckScenarioProfile(prof, Variant{Scripted: true}, "h", "s"); err == nil {
		t.Fatal("the init-default profile passed the scenario check")
	}
}

func mustPlain(t *testing.T, r *Runner) string {
	dep, _, err := r.PlainConfig(context.Background(), "plain", r.Base)
	if err != nil {
		t.Fatal(err)
	}
	return dep
}

func TestI351_AStep9ProfileThatFailsTheCheckDoesNotWait(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 45, 0, 0, time.UTC) }
	old := scenarioProfileCheck
	t.Cleanup(func() { scenarioProfileCheck = old })
	step9Checked := 0
	scenarioProfileCheck = func(p *profile.Profile, v Variant, h, s string) error {
		if v.Step9 {
			step9Checked++
			return fmt.Errorf("bad profile")
		}
		return old(p, v, h, s)
	}
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	if step9Checked == 0 {
		t.Fatalf("the step 9 config was never checked: %+v", res)
	}
	if res.Tiers[0].Status == Pass {
		t.Fatalf("result %+v", res)
	}
	if len(f.started) == 0 {
		t.Fatal("steps 1-8 should have run before step 9's config failed")
	}
}

func TestI351_TheScenarioCheckRefusesEachWrongValue(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func(name string, v Variant) (*profile.Profile, runConfig) {
		cfg, err := r.writeConfig(context.Background(), name, r.Base, v)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := profile.LoadDeployment(cfg.Deployment)
		prof, err := profile.LoadProfile(filepath.Join(filepath.Dir(cfg.Deployment), "profile.toml"), d)
		if err != nil {
			t.Fatal(err)
		}
		return prof, cfg
	}
	caps := Variant{Scripted: true, ReviewCapabilities: ScenarioReviewCapabilities()}
	cases := []struct {
		name string
		v    Variant
		mut  func(*profile.Profile)
		want string
	}{
		{"no gates", Variant{Scripted: true}, func(p *profile.Profile) { p.Gates = nil }, "gates"},
		{"two gates", Variant{Scripted: true}, func(p *profile.Profile) { p.Gates = []string{"ci", "lint"} }, "gates"},
		{"other gate", Variant{Scripted: true}, func(p *profile.Profile) { p.Gates = []string{"lint"} }, "gates"},
		{"wip", Variant{Scripted: true}, func(p *profile.Profile) { p.WIP = 5 }, "wip"},
		{"max rounds", Variant{Scripted: true}, func(p *profile.Profile) { p.MaxRounds = 4 }, "max_rounds"},
		{"resume rounds", Variant{Scripted: true}, func(p *profile.Profile) { p.ResumeRounds = 2 }, "resume_rounds"},
		{"threshold", Variant{Scripted: true}, func(p *profile.Profile) { p.BlockingThreshold = 3 }, "blocking_threshold"},
		{"address threshold", Variant{Scripted: true}, func(p *profile.Profile) { p.AddressThreshold = 4 }, "address_threshold"},
		{"daily limit 99", Variant{Scripted: true}, func(p *profile.Profile) { p.Limits.DailyAgentRuns = 99 }, "at least 100"},
		{"step 9 limit 5", Variant{Scripted: true, Step9: true}, func(p *profile.Profile) { p.Limits.DailyAgentRuns = 5 }, "step 9 needs"},
		{"step 9 limit 1000", Variant{Scripted: true, Step9: true}, func(p *profile.Profile) { p.Limits.DailyAgentRuns = 1000 }, "step 9 needs"},
		{"capability missing", caps, func(p *profile.Profile) {
			sc := p.Stages["review"]
			sc.Capabilities = nil
			p.Stages["review"] = sc
		}, "[stages.review] capabilities"},
		{"capability present but not wanted", Variant{Scripted: true}, func(p *profile.Profile) {
			sc := p.Stages["review"]
			sc.Capabilities = []string{"x"}
			p.Stages["review"] = sc
		}, "[stages.review] capabilities"},
		{"wrong runner", Variant{Scripted: true}, func(p *profile.Profile) {
			sc := p.Stages["address"]
			sc.Runner = ""
			p.Stages["address"] = sc
		}, "stage address"},
	}
	for i, c := range cases {
		prof, cfg := load(fmt.Sprintf("neg%d", i), c.v)
		if err := CheckScenarioProfile(prof, c.v, cfg.Handler, cfg.HandlerSocket); err != nil {
			t.Fatalf("%s: the unmodified profile fails: %v", c.name, err)
		}
		c.mut(prof)
		err := CheckScenarioProfile(prof, c.v, cfg.Handler, cfg.HandlerSocket)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one naming %q", c.name, err, c.want)
		}
	}
	// Edges that pass: 100 and an unset daily limit for steps 1 to 8, 4 for step 9.
	prof, cfg := load("edge", Variant{Scripted: true})
	for _, n := range []int{0, 100, 1000} {
		prof.Limits.DailyAgentRuns = n
		if err := CheckScenarioProfile(prof, Variant{Scripted: true}, cfg.Handler, cfg.HandlerSocket); err != nil {
			t.Errorf("daily_agent_runs %d refused: %v", n, err)
		}
	}
}

// Issue #380: tier 2's conformance items stayed open and took tier 3's WIP
// slots, so each live tier after the first runs after a fresh reset.
func TestIssue380_EveryLiveTierAfterTheFirstStartsFromAFreshReset(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { f.events = append(f.events, "tier0"); return nil }}}
	var seq []string // one shared sequence: resets and go test runs in order
	n := 0
	r.Reset = func(context.Context) ([]string, error) {
		n++
		f.events = append(f.events, "reset")
		seq = append(seq, "reset")
		return []string{"o/a"}, nil
	}
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		seq = append(seq, run.Name)
		return inner(ctx, run, env)
	}
	res := r.Execute(context.Background(), []int{0, 2, 3}, "c", nil)
	if n != 2 || len(res.Resets) != 2 || !strings.HasPrefix(res.Resets[1], "before tier 3: ") {
		t.Fatalf("resets %d, %q", n, res.Resets)
	}
	if got := strings.Join(f.events, ","); !strings.HasPrefix(got, "reset,tier0") {
		t.Fatalf("events %s", got)
	}
	// Order: tier 2's runs, then the reset, then tier 3's runs.
	second := -1
	for i, e := range seq[1:] {
		if e == "reset" {
			second = i + 1
		}
	}
	if second < 0 {
		t.Fatalf("no second reset: %v", seq)
	}
	tierOf := func(name string) int {
		for _, tr := range Tiers() {
			for _, run := range tr.Runs {
				if run.Name == name {
					return tr.N
				}
			}
		}
		return -1
	}
	if second < 2 {
		t.Fatalf("reset ran before any tier 2 run: %v", seq)
	}
	for i, e := range seq {
		switch {
		case i == 0 && e != "reset":
			t.Fatalf("first event %q, want reset: %v", e, seq)
		case i > 0 && i < second && tierOf(e) != 2:
			t.Fatalf("before the second reset only tier 2 runs: %v", seq)
		case i > second && tierOf(e) != 3:
			t.Fatalf("after the second reset only tier 3 runs: %v", seq)
		}
	}
	if second == len(seq)-1 {
		t.Fatalf("no tier 3 run after the reset: %v", seq)
	}
}

func TestIssue380_NoExtraResetForASingleLiveTier(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { return nil }}}
	n := 0
	r.Reset = func(context.Context) ([]string, error) { n++; return nil, nil }
	r.Execute(context.Background(), []int{0, 3}, "c", nil)
	if n != 1 {
		t.Fatalf("resets %d", n)
	}
}

func TestIssue380_AFailedResetBetweenTiersStopsTheRun(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { return nil }}}
	n := 0
	r.Reset = func(context.Context) ([]string, error) {
		n++
		if n == 2 {
			return nil, errors.New("boom")
		}
		return nil, nil
	}
	res := r.Execute(context.Background(), []int{0, 2, 3}, "c", nil)
	if res.Passed || !strings.Contains(res.FirstFailure, "reset before tier 3: boom") || len(res.Tiers) != 2 {
		t.Fatalf("result %+v", res)
	}
}

// Issue #386: the real-delivery profile names the gate even though the
// init-written profile has none, for both runners.
func TestI386_ClaudeVariantsGateOnCI(t *testing.T) {
	r := passing(t).runner()
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, runner := range []string{DeliveryLocal, DeliveryDocker} {
		cfg, err := r.writeConfig(context.Background(), fmt.Sprintf("d%d", i), r.Base, Variant{Claude: runner, E2E: true})
		if err != nil {
			t.Fatal(err)
		}
		d, _ := profile.LoadDeployment(cfg.Deployment)
		prof, err := profile.LoadProfile(filepath.Join(filepath.Dir(cfg.Deployment), "profile.toml"), d)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(prof.Gates, []string{CIStatus}) {
			t.Errorf("%s: gates %v, want [%s]", runner, prof.Gates, CIStatus)
		}
		for _, st := range []string{"implement", "review", "address"} {
			if c := prof.Stages[st].Contract; c != contract.Version {
				t.Errorf("%s: %s contract %q, want %s (work plan #489 D2)", runner, st, c, contract.Version)
			}
		}
		if prof.BaseBranch != "main" {
			t.Errorf("%s: base_branch %q, want main", runner, prof.BaseBranch)
		}
	}
}

func TestI386_ClaudeVariantKeepsBaseBranch(t *testing.T) {
	r := passing(t).runner()
	base := "base_branch = \"trunk\"\n" + initDefaultProfile
	if err := os.WriteFile(r.Base, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := r.writeConfig(context.Background(), "keep", r.Base, Variant{Claude: DeliveryLocal, E2E: true})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := profile.LoadDeployment(cfg.Deployment)
	prof, err := profile.LoadProfile(filepath.Join(filepath.Dir(cfg.Deployment), "profile.toml"), d)
	if err != nil {
		t.Fatal(err)
	}
	if prof.BaseBranch != "trunk" {
		t.Errorf("base_branch %q, want trunk", prof.BaseBranch)
	}
	if !slices.Equal(prof.Gates, []string{CIStatus}) {
		t.Errorf("gates %v, want [%s]", prof.Gates, CIStatus)
	}
}

// Issue #357: the scenario check reads the review capabilities from the
// Variant, not a hardcoded "x".
func TestI357_TheScenarioCheckReadsTheVariantsCapabilities(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	v := Variant{Scripted: true, ReviewCapabilities: []string{"gpu", "agent"}}
	cfg, err := r.writeConfig(context.Background(), "caps", r.Base, v)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := profile.LoadDeployment(cfg.Deployment)
	prof, err := profile.LoadProfile(filepath.Join(filepath.Dir(cfg.Deployment), "profile.toml"), d)
	if err != nil {
		t.Fatal(err)
	}
	set := func(caps ...string) {
		sc := prof.Stages["review"]
		sc.Capabilities = caps
		prof.Stages["review"] = sc
	}
	cases := []struct {
		name string
		caps []string
		v    Variant
		ok   bool
	}{
		{"the variant's own", []string{"gpu", "agent"}, v, true},
		{"another order, a duplicate", []string{"agent", "gpu", "agent"}, v, true},
		{"the default scenario capabilities", ScenarioReviewCapabilities(), v, false},
		{"one missing", []string{"gpu"}, v, false},
		{"one extra", []string{"gpu", "agent", "x"}, v, false},
		{"the default for a variant with none", []string{"agent"}, Variant{Scripted: true}, true},
		{"x for a variant with none", []string{"x", "agent"}, Variant{Scripted: true}, false},
		{"docker for a variant with none", []string{"docker", "agent"}, Variant{Scripted: true}, false},
	}
	for _, c := range cases {
		set(c.caps...)
		err := CheckScenarioProfile(prof, c.v, cfg.Handler, cfg.HandlerSocket)
		if c.ok && err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
		}
		if !c.ok && (err == nil || !strings.Contains(err.Error(), "[stages.review] capabilities")) {
			t.Errorf("%s: error %v, want one naming the review capabilities", c.name, err)
		}
	}
}

// Issue #357: the gate's tier 3 runs and the profiles it writes use the
// exported scenario values, the ones the live test reads.
func TestI357_TheGateUsesTheExportedScenarioValues(t *testing.T) {
	if Step9Limit != 4 || ScenarioCapability != "x" {
		t.Fatalf("Step9Limit %d, ScenarioCapability %q: docs/LIVE-SCENARIO.md §3 names 4 and x", Step9Limit, ScenarioCapability)
	}
	caps := ScenarioReviewCapabilities()
	if !slices.Equal(caps, []string{"x", "agent"}) {
		t.Fatalf("ScenarioReviewCapabilities %v", caps)
	}
	caps[0] = "changed"
	if ScenarioReviewCapabilities()[0] != ScenarioCapability {
		t.Fatal("a caller changed the shared capabilities")
	}
	var found bool
	for _, tier := range Tiers() {
		for _, run := range tier.Runs {
			if run.Variant != nil && len(run.Variant.ReviewCapabilities) > 0 {
				found = true
				if !slices.Equal(run.Variant.ReviewCapabilities, ScenarioReviewCapabilities()) {
					t.Errorf("run %s review capabilities %v", run.Name, run.Variant.ReviewCapabilities)
				}
			}
		}
	}
	if !found {
		t.Fatal("no tier 3 run has review capabilities")
	}
}

// Work plan #430: tier 4's mint run writes the step-10 profile, the real
// handler on [stages.mint], and runs alone under --tiers 4mint.
func TestIssue430_TheMintRunWritesTheStep10Profile(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{SubMint}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if len(res.Tiers) != 1 || res.Tiers[0].Status != Pass || len(f.ran) != 1 || f.ran[0] != "real mint, 11.2 step 10" {
		t.Fatalf("ran %v, result %+v", f.ran, res)
	}
	if res.Complete || res.Passed {
		t.Fatalf("a sub-tier is never a pass: %+v", res)
	}
	if len(res.Tiers[0].Delivery) != 0 {
		t.Fatalf("the mint run has no delivery report: %+v", res.Tiers[0].Delivery)
	}
	path := filepath.Join(filepath.Dir(f.specs[0].Config), "profile.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`source_of_truth = ["MINT-SPEC.md"]`, `"mint"]`, "/bin/agent-loop-claude", `agent_secrets = ["ANTHROPIC_API_KEY"]`, `capabilities = ["mint-hold", "agent"]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("profile lacks %q:\n%s", want, b)
		}
	}
	d, _ := profile.LoadDeployment(f.specs[0].Config)
	prof, err := profile.LoadProfile(path, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckMintProfile(prof); err != nil {
		t.Fatalf("the written profile fails the step-10 check: %v", err)
	}
}

// CheckMintProfile, shared by the gate and the live test, refuses every
// profile that would not run the real mint or would let the items run.
func TestIssue430_CheckMintProfileRefusesAWrongProfile(t *testing.T) {
	r := passing(t).runner()
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := r.writeConfig(context.Background(), "m", r.Base, Variant{Mint: true, E2E: true})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := profile.LoadDeployment(cfg.Deployment)
	load := func() *profile.Profile {
		p, err := profile.LoadProfile(filepath.Join(filepath.Dir(cfg.Deployment), "profile.toml"), d)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := CheckMintProfile(load()); err != nil {
		t.Fatalf("the written profile: %v", err)
	}
	stage := func(p *profile.Profile, name string, f func(*profile.Stage)) {
		sc := p.Stages[name]
		f(&sc)
		p.Stages[name] = sc
	}
	cases := map[string]func(p *profile.Profile){
		"no mint stage": func(p *profile.Profile) { delete(p.Stages, "mint") },
		"another handler": func(p *profile.Profile) {
			stage(p, "mint", func(s *profile.Stage) { s.Command = []string{"h", "mint"} })
		},
		"the docker runner":   func(p *profile.Profile) { stage(p, "mint", func(s *profile.Stage) { s.Runner = profile.RunnerDocker }) },
		"no agent credential": func(p *profile.Profile) { stage(p, "mint", func(s *profile.Stage) { s.AgentSecrets = nil }) },
		"another spec":        func(p *profile.Profile) { p.SourceOfTruth = []string{"specs/x.md"} },
		"implement not held": func(p *profile.Profile) {
			stage(p, "implement", func(s *profile.Stage) { s.Capabilities = []string{"agent"} })
		},
		"address not held": func(p *profile.Profile) {
			stage(p, "address", func(s *profile.Stage) { s.Capabilities = []string{"agent"} })
		},
		"review not held": func(p *profile.Profile) {
			stage(p, "review", func(s *profile.Stage) { s.Capabilities = []string{"agent"} })
		},
		"the right binary, another stage": func(p *profile.Profile) {
			stage(p, "mint", func(s *profile.Stage) { s.Command = []string{s.Command[0], "implement"} })
		},
		"the right binary, no stage": func(p *profile.Profile) {
			stage(p, "mint", func(s *profile.Stage) { s.Command = s.Command[:1] })
		},
		"gates from the branch": func(p *profile.Profile) { p.Gates = nil },
	}
	want := map[string]string{
		"review not held":                 "[stages.review] capabilities",
		"the right binary, another stage": "step 10 needs agent-loop-claude mint",
		"the right binary, no stage":      "step 10 needs agent-loop-claude mint",
	}
	for name, mut := range cases {
		p := load()
		mut(p)
		err := CheckMintProfile(p)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if w := want[name]; w != "" && !strings.Contains(err.Error(), w) {
			t.Errorf("%s: %v, want it to name %q", name, err, w)
		}
	}
	// mintStages refuses a base profile that lacks a stage it must hold.
	for _, st := range []string{"implement", "review", "address"} {
		base := strings.Replace(initDefaultProfile, "[stages."+st+"]\ncommand = [\"agent-loop-claude\", \""+st+"\"]\ncontract = \"1.0\"\n", "", 1)
		if base == initDefaultProfile {
			t.Fatalf("the test profile has no [stages.%s] to drop", st)
		}
		if err := os.WriteFile(r.Base, []byte(base), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := r.writeConfig(context.Background(), "s-"+st, r.Base, Variant{Mint: true, E2E: true})
		if err == nil || !strings.Contains(err.Error(), "has no [stages."+st+"] to hold") {
			t.Errorf("no [stages.%s]: %v", st, err)
		}
	}
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	r.AgentVar = ""
	if _, err := r.writeConfig(context.Background(), "n", r.Base, Variant{Mint: true, E2E: true}); err == nil || !strings.Contains(err.Error(), "agent credential") {
		t.Errorf("no agent credential: %v", err)
	}
}

// Work plan #489 D4, D5: tier 3's gate fix run uses the scripted profile and
// runs alone under --tiers 3gatefix, while tier 4 still runs in full.
func TestI489_TheGateFixRunRunsAlone(t *testing.T) {
	f := passing(t)
	r := f.runner()
	if err := os.WriteFile(r.Base, []byte(initDefaultProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Subs = []string{SubGateFix}
	res := r.Execute(context.Background(), []int{3}, "c", nil)
	if len(res.Tiers) != 1 || res.Tiers[0].Status != Pass || !slices.Equal(f.ran, []string{"gate fix"}) {
		t.Fatalf("ran %v, result %+v", f.ran, res)
	}
	if res.Complete || res.Passed {
		t.Fatalf("a sub-tier is never a pass: %+v", res)
	}
	d, _ := profile.LoadDeployment(f.specs[0].Config)
	prof, err := profile.LoadProfile(filepath.Join(filepath.Dir(f.specs[0].Config), "profile.toml"), d)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prof.Gates, []string{CIStatus}) || prof.Stages["address"].Contract != contract.Version ||
		strings.Contains(strings.Join(prof.Stages["address"].Command, " "), "agent-loop-claude") {
		t.Fatalf("the gate fix profile: gates %v, address %+v; want the scripted handler on contract %s", prof.Gates, prof.Stages["address"], contract.Version)
	}
	if !narrowed(Tiers()[3], []string{SubGateFix}) || narrowed(Tiers()[4], []string{SubGateFix}) || !narrowed(Tiers()[4], []string{SubMint}) {
		t.Fatal("narrowed must apply a sub-tier to its own tier only")
	}
}
