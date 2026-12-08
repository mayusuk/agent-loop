package releasegate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

type fakeGate struct {
	t        *testing.T
	results  map[string][][2]string // by pattern
	goErr    map[string]error
	started  []string
	stopped  int
	startErr error
	ran      []string
}

func (f *fakeGate) runner() *Runner {
	dir := f.t.TempDir()
	base := filepath.Join(dir, "base.toml")
	if err := os.WriteFile(base, []byte(minimalProfile), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return &Runner{
		Dir: filepath.Join(dir, "w"), Base: base, Temporal: "127.0.0.1:7234",
		Secrets: SecretsSource{Backend: "keychain"},
		GoTest: func(ctx context.Context, r Run, env []string) ([]byte, error) {
			f.ran = append(f.ran, r.Name)
			if !contains(env, "AGENT_LOOP_LIVE=1") {
				f.t.Errorf("run %s without AGENT_LOOP_LIVE=1", r.Name)
			}
			return jsonLines(r.Pkg, f.results[r.Pattern]...), f.goErr[r.Pattern]
		},
		StartServer: func(ctx context.Context, s ServerSpec) (func() error, error) {
			if f.startErr != nil {
				return nil, f.startErr
			}
			f.started = append(f.started, s.Config)
			return func() error { f.stopped++; return nil }, nil
		},
		Env: func(ctx context.Context, tier int) ([]string, error) {
			return []string{"AGENT_LOOP_GITHUB_REPO=o/x"}, nil
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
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
		"^(TestLiveTemporal_DevServer|TestLiveTemporal_ComposeStack)$": {{"TestLiveTemporal_DevServer", "pass"}, {"TestLiveTemporal_ComposeStack", "pass"}},
		"^TestLiveConformance$":         {{"TestLiveConformance", "pass"}, {"TestLiveConformance/C1", "pass"}},
		"^TestScenario11_1_Live$":       {{"TestScenario11_1_Live", "pass"}},
		"^TestScenario11_1_Live_Step9$": {{"TestScenario11_1_Live_Step9", "pass"}},
		"^TestScenario11_2_Live$":       {{"TestScenario11_2_Live", "pass"}, {AllowedSkip, "skip"}, {"TestScenario11_2_Live/Step11_CapabilityHosts", "pass"}},
	}}
}

func TestR20_AllTiersPassWithTheAllowedStep10Skip(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Checks = []Check{{Name: "docker", Do: func(context.Context) error { return nil }}}
	res := r.Execute(context.Background(), nil, "abc123", map[string]string{"go": "go1.25"})
	if res.FirstFailure != "" || len(res.Tiers) != 4 {
		t.Fatalf("result %+v", res)
	}
	// Tier 4 is T5's: until then a full 0-3 run is complete only without it.
	if res.Complete || res.Passed {
		t.Fatalf("a run without tier 4 must not count as a pass: %+v", res)
	}
	// One server for tier 0, three for tier 3, all stopped.
	if len(f.started) != 4 || f.stopped != 4 {
		t.Fatalf("servers started %d, stopped %d, want 4 each", len(f.started), f.stopped)
	}
}

func TestR20_AFailureStopsLaterTiers(t *testing.T) {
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

func TestR20_AnUnexpectedSkipFailsTheTier(t *testing.T) {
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

func TestR20_AMissingExpectedTestFails(t *testing.T) {
	f := passing(t)
	f.results["^TestLiveConformance$"] = nil
	res := f.runner().Execute(context.Background(), []int{2}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "did not run") {
		t.Fatalf("result %+v", res)
	}
}

func TestR20_ABuildFailureOrExitWithoutATestFails(t *testing.T) {
	f := passing(t)
	f.goErr = map[string]error{"^TestLiveConformance$": errors.New("exit status 1")}
	f.results["^TestLiveConformance$"] = [][2]string{{"TestLiveConformance", "pass"}}
	res := f.runner().Execute(context.Background(), []int{2}, "c", nil)
	if res.Tiers[0].Status != Fail {
		t.Fatalf("a go test failure with every test passing counted as a pass: %+v", res)
	}
}

func TestR20_AServerThatWontStartFailsTier0AndStopsTheRun(t *testing.T) {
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

func TestR20_APreflightFailureDoesNotHideTheOthers(t *testing.T) {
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

func TestR20_ASubsetIsNeverAPass(t *testing.T) {
	f := passing(t)
	res := f.runner().Execute(context.Background(), []int{1, 2}, "c", nil)
	if res.FirstFailure != "" || res.Complete || res.Passed {
		t.Fatalf("subset result %+v", res)
	}
	if !strings.Contains(Report(res), "INCOMPLETE") {
		t.Fatal("the report of a subset doesn't say so")
	}
}

func TestR20_Tier3WritesEachRunsProfile(t *testing.T) {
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
	if p := read("tier3-0"); !strings.Contains(p, "local-unsandboxed") || strings.Contains(p, "daily_agent_runs") {
		t.Fatalf("steps 1-8 profile: %s", p)
	}
	if p := read("tier3-1"); !strings.Contains(p, "daily_agent_runs = 4") || !strings.Contains(p, "timezone") {
		t.Fatalf("step 9 profile: %s", p)
	}
	if p := read("tier3-2"); !strings.Contains(p, `"x"`) || !strings.Contains(p, `"agent"`) {
		t.Fatalf("11.2 profile: %s", p)
	}
}

func TestR21_Step9ZonePutsMidnightTwentyFiveToFortyMinutesAfterTheStart(t *testing.T) {
	for _, base := range []time.Time{
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC),
	} {
		for m := 0; m < 24*60; m += 7 {
			start := base.Add(time.Duration(m) * time.Minute)
			zone, wait := Step9Zone(start)
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatalf("zone %q: %v", zone, err)
			}
			if wait < 0 || wait > 49*time.Minute {
				t.Fatalf("start %s: wait %s", start.Format("15:04"), wait)
			}
			at := start.Truncate(time.Minute).Add(wait)
			if d := untilMidnight(at, loc); d < 25*time.Minute || d > 40*time.Minute {
				t.Fatalf("start %s, zone %s, wait %s: 00:00 is %s after the start", start.Format("15:04"), zone, wait, d)
			}
		}
	}
}

func TestR22_ReportAndResultHoldNoSecrets(t *testing.T) {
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

func TestR22_ReportNamesTheCommitToolsAndFirstFailure(t *testing.T) {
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

func TestR23_ExecServerWaitsForTheSocketAndStopsTheProcess(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "api.sock")
	script := filepath.Join(dir, "fake-server.sh")
	os.WriteFile(script, []byte("#!/bin/sh\nsleep 1; : > \"$FAKE_SOCKET\"\nexec sleep 60\n"), 0o755)
	stop, err := ExecServer{Cmd: []string{script}, Wait: 20 * time.Second}.Start(context.Background(),
		ServerSpec{Config: "c.toml", Log: filepath.Join(dir, "log"), Socket: sock, Env: []string{"FAKE_SOCKET=" + sock}})
	if err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestR23_ExecServerReportsAServerThatExits(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-server.sh")
	os.WriteFile(script, []byte("#!/bin/sh\necho 'connecting to Temporal: refused' >&2\nexit 1\n"), 0o755)
	_, err := ExecServer{Cmd: []string{script}, Wait: 20 * time.Second}.Start(context.Background(),
		ServerSpec{Config: "c.toml", Log: filepath.Join(dir, "log"), Socket: filepath.Join(dir, "none.sock")})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err %v", err)
	}
}

func TestR23_ParseTestJSONReportsAPackageFailure(t *testing.T) {
	out := []byte(`{"Action":"output","Package":"p","Output":"build failed\n"}` + "\n" + `{"Action":"fail","Package":"p","Elapsed":0.1}` + "\n")
	ts, err := ParseTestJSON(out, nil)
	if err != nil || len(ts) != 1 || ts[0].Status != Fail || !strings.Contains(ts[0].Detail, "build failed") {
		t.Fatalf("%+v %v", ts, err)
	}
}

func TestR23_CheckSecretsListsTheMissingNamesNotValues(t *testing.T) {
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
