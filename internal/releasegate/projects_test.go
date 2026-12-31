package releasegate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/profile"
)

const step12 = "several projects, 11.3 step 12"

// passingProjects is a record that shows step 12.
const passingProjects = `{"first":"agent-loop-e2e-project","item":"7","run":"item/agent-loop-e2e-project/7#1:implement:1:1","run_result":"done","merged":true,"rounds":1,
"second":"agent-loop-sandbox","second_item":"9","added":"2026-12-31T10:00:00Z","paused":"2026-12-31T10:01:00Z","ended":"2026-12-31T10:20:00Z",
"processes":[{"name":"server","pid":11,"started":"Thu Dec 31 09:58:00 2026","pid_after":11,"started_after":"Thu Dec 31 09:58:00 2026"},
{"name":"worker","pid":12,"started":"Thu Dec 31 09:59:00 2026","pid_after":12,"started_after":"Thu Dec 31 09:59:00 2026"}]}`

// projectsOnly is a gate that runs step 12 alone, and notes its resets and runs.
func projectsOnly(t *testing.T) (f *fakeGate, r *Runner, seq *[]string) {
	f = passing(t)
	r = f.runner()
	r.Subs = []string{SubProjects}
	seq = &[]string{}
	r.Reset = func(context.Context) ([]string, error) {
		*seq = append(*seq, "reset")
		return []string{"o/agent-loop-sandbox: closed 1", "o/agent-loop-e2e-project: closed 1"}, nil
	}
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		*seq = append(*seq, "run")
		return inner(ctx, run, env)
	}
	return f, r, seq
}

// The step runs with the e2e project registered and the sandbox's profile ready
// to be added, both with the same handlers, and its test is told where that
// profile is and which process the server is (#671 D2, D4).
func TestScenario11_3_Step12_TheGatePreparesBothProjects(t *testing.T) {
	f, r, _ := projectsOnly(t)
	sandbox := filepath.Join(t.TempDir(), "sandbox.toml")
	mustWrite(t, sandbox, strings.ReplaceAll(minimalProfile, "agent-loop-sandbox", "agent-loop-other"), 0o600)
	r.Base = sandbox // the fake's e2e profile names agent-loop-sandbox
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.FirstFailure != "" || !slices.Equal(f.ran, []string{step12}) {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
	if res.Complete || res.Passed {
		t.Error("the step alone is recorded as a pass")
	}
	dep, err := profile.LoadDeployment(f.specs[0].Config)
	if err != nil {
		t.Fatal(err)
	}
	if got := dep.ProjectNames(); !slices.Equal(got, []string{"agent-loop-sandbox"}) {
		t.Errorf("registered %v, want the first project alone", got)
	}
	env := map[string]string{}
	for _, kv := range f.envs[step12] {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if env["AGENT_LOOP_LIVE_SERVER_PID"] != "4242" || env["AGENT_LOOP_LIVE_PROJECTS_REPORT"] == "" {
		t.Errorf("the test's environment has server %q, report %q", env["AGENT_LOOP_LIVE_SERVER_PID"], env["AGENT_LOOP_LIVE_PROJECTS_REPORT"])
	}
	first, err := profile.LoadProfile(dep.Projects["agent-loop-sandbox"].Profile, dep)
	if err != nil {
		t.Fatal(err)
	}
	second, err := profile.LoadProfile(filepath.Join(env["AGENT_LOOP_LIVE_SECOND_DIR"], profile.ProfileFileName), dep)
	if err != nil {
		t.Fatal(err)
	}
	if first.CodeHost.Repo == second.CodeHost.Repo || !strings.HasSuffix(second.CodeHost.Repo, "agent-loop-other") {
		t.Errorf("the repositories are %s and %s", first.CodeHost.Repo, second.CodeHost.Repo)
	}
	held := filepath.Join(filepath.Dir(f.specs[0].Config), "held")
	if env["AGENT_LOOP_LIVE_RELEASE"] != filepath.Join(held, "release") {
		t.Errorf("the run is released by %q", env["AGENT_LOOP_LIVE_RELEASE"])
	}
	if got := first.Stages["review"].Command; !slices.Equal(got, []string{"/bin/agent-loop-claude", "review"}) {
		t.Errorf("the first project reviews with %v", got)
	}
	for p, handler := range map[*profile.Profile]string{first: filepath.Join(held, "agent-loop-claude"), second: "/bin/agent-loop-claude"} {
		st := p.Stages["implement"]
		if !slices.Equal(st.Command, []string{handler, "implement"}) || st.Runner != profile.RunnerLocal || !slices.Equal(p.Gates, []string{CIStatus}) || p.BaseBranch != "main" {
			t.Errorf("%s implements with %v on %s, gates %v, base %q", p.CodeHost.Repo, st.Command, st.Runner, p.Gates, p.BaseBranch)
		}
	}
	// The other runs of tier 4 have no second project.
	r.Subs = []string{DeliveryLocal}
	r.Execute(context.Background(), []int{4}, "c", nil)
	for _, kv := range f.envs["real delivery, local runner"] {
		if strings.HasPrefix(kv, "AGENT_LOOP_LIVE_SECOND_DIR=") {
			t.Errorf("the delivery run got %s", kv)
		}
	}
}

// Without the sandbox's profile there is no second project to add: the run fails
// before its server starts.
func TestScenario11_3_Step12_TheGateNeedsTheSecondProfile(t *testing.T) {
	f, r, _ := projectsOnly(t)
	r.Base = filepath.Join(t.TempDir(), "none.toml")
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "the second project's profile: the sandbox profile") || len(f.started) != 0 {
		t.Fatalf("servers %v, %+v", f.started, res)
	}
}

// The gate resets the repositories after the step, also when it failed, and says
// so in the report (#671 D5).
func TestScenario11_3_Step12_TheGateResetsAfterIt(t *testing.T) {
	t.Run("passed", func(t *testing.T) {
		_, r, seq := projectsOnly(t)
		res := r.Execute(context.Background(), []int{4}, "c", nil)
		if !slices.Equal(*seq, []string{"reset", "run", "reset"}) || res.Tiers[0].Status != Pass {
			t.Fatalf("%v, %+v", *seq, res)
		}
		for _, repo := range []string{"agent-loop-sandbox", "agent-loop-e2e-project"} {
			if want := "- after tier 4 (" + step12 + "): o/" + repo + ": closed 1\n"; !strings.Contains(Report(res), want) {
				t.Errorf("the report lacks %q:\n%s", want, Report(res))
			}
		}
	})
	t.Run("failed twice", func(t *testing.T) {
		f, r, seq := projectsOnly(t)
		f.results["^TestScenario11_3_Live_Step12$"] = [][2]string{{"TestScenario11_3_Live_Step12", "fail"}}
		res := r.Execute(context.Background(), []int{4}, "c", nil)
		if !slices.Equal(*seq, []string{"reset", "run", "reset", "run", "reset"}) || res.Tiers[0].Status != Fail || len(res.Tiers[0].Retried) != 1 {
			t.Fatalf("%v, %+v", *seq, res)
		}
	})
	t.Run("skipped", func(t *testing.T) {
		f, r, seq := projectsOnly(t)
		f.results["^TestScenario11_3_Live_Step12$"] = [][2]string{{"TestScenario11_3_Live_Step12", "skip"}}
		res := r.Execute(context.Background(), []int{4}, "c", nil)
		if !slices.Equal(*seq, []string{"reset", "run", "reset"}) || res.Tiers[0].Status != Fail {
			t.Fatalf("%v, %+v", *seq, res)
		}
	})
	t.Run("the server didn't start", func(t *testing.T) {
		f, r, seq := projectsOnly(t)
		f.startErr = errors.New("no port")
		res := r.Execute(context.Background(), []int{4}, "c", nil)
		if !slices.Equal(*seq, []string{"reset", "reset", "reset"}) || res.Tiers[0].Status != Fail {
			t.Fatalf("%v, %+v", *seq, res)
		}
	})
	t.Run("the reset fails", func(t *testing.T) {
		_, r, _ := projectsOnly(t)
		n := 0
		r.Reset = func(context.Context) ([]string, error) {
			if n++; n == 2 {
				return []string{"o/agent-loop-sandbox: closed 1"}, errors.New("resetting o/agent-loop-e2e-project: boom")
			}
			return nil, nil
		}
		res := r.Execute(context.Background(), []int{4}, "c", nil)
		if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "reset after "+step12+": resetting o/agent-loop-e2e-project: boom") {
			t.Fatalf("%+v", res)
		}
		if got := res.Resets; len(got) != 2 || !strings.HasSuffix(got[0], "agent-loop-sandbox: closed 1") || !strings.HasSuffix(got[1], "failed: resetting o/agent-loop-e2e-project: boom") {
			t.Errorf("resets %q", got)
		}
	})
	t.Run("the gate is stopped", func(t *testing.T) {
		f, r, seq := projectsOnly(t)
		ctx, cancel := context.WithCancel(context.Background())
		inner := r.GoTest
		r.GoTest = func(c context.Context, run Run, env []string) ([]byte, error) {
			cancel()
			return inner(c, run, env)
		}
		f.results["^TestScenario11_3_Live_Step12$"] = [][2]string{{"TestScenario11_3_Live_Step12", "fail"}}
		if res := r.Execute(ctx, []int{4}, "c", nil); !slices.Equal(*seq, []string{"reset", "run"}) || res.Tiers[0].Status != Fail {
			t.Fatalf("%v, %+v", *seq, res)
		}
	})
}

// The step passes only on a record that shows it, and the report has what the
// record says of the processes (#671 D4).
func TestScenario11_3_Step12_TheReportShowsThatNothingRestarted(t *testing.T) {
	_, r, _ := projectsOnly(t)
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	rep := Report(res)
	for _, want := range []string{
		"### Several projects, 11.3 step 12",
		"- `agent-loop-sandbox` was added at 2026-12-31T10:00:00Z, while run `item/agent-loop-e2e-project/7#1:implement:1:1` of `agent-loop-e2e-project` was in progress. That run ended done.",
		"- `agent-loop-sandbox` was paused at 2026-12-31T10:01:00Z, and its ready item is #9. The step checked both at 2026-12-31T10:20:00Z, as the first project's item had merged.",
		"- Item #7 of `agent-loop-e2e-project` merged after 1 review rounds.",
		"| server | 11, started Thu Dec 31 09:58:00 2026 | 11, started Thu Dec 31 09:58:00 2026 | no |",
		"| worker | 12, started Thu Dec 31 09:59:00 2026 | 12, started Thu Dec 31 09:59:00 2026 | no |",
	} {
		if !strings.Contains(rep, want) {
			t.Errorf("the report lacks %q:\n%s", want, rep)
		}
	}
	js, _ := json.Marshal(res)
	var back Result
	if err := json.Unmarshal(js, &back); err != nil || back.Tiers[0].Projects == nil || len(back.Tiers[0].Projects.Problems()) != 0 {
		t.Errorf("the result's record %+v, %v", back.Tiers[0].Projects, err)
	}

	for name, c := range map[string]struct{ old, new, want string }{
		"no record":                    {passingProjects, "", "the record of step 12: open"},
		"not JSON":                     {`{"first"`, `"first"`, "the record of step 12 is not JSON"},
		"the server restarted":         {`"pid_after":11,"started_after":"Thu Dec 31 09:58:00 2026"`, `"pid_after":31,"started_after":"Thu Dec 31 10:05:00 2026"`, "the server restarted: process 11"},
		"the worker's ID was reused":   {`"pid_after":12,"started_after":"Thu Dec 31 09:59:00 2026"`, `"pid_after":12,"started_after":"Thu Dec 31 10:05:00 2026"`, "the worker restarted: process 12"},
		"the worker isn't in it":       {`"name":"worker"`, `"name":"handler"`, "the worker's process isn't in the record"},
		"the run was interrupted":      {`"run_result":"done"`, `"run_result":"worker_lost"`, `ended "worker_lost", not done`},
		"no merge":                     {`"merged":true`, `"merged":false`, "didn't merge"},
		"no second project":            {`"second":"agent-loop-sandbox"`, `"second":""`, "not two"},
		"paused before it was added":   {`"paused":"2026-12-31T10:01:00Z"`, `"paused":"2026-12-31T09:01:00Z"`, "in that order"},
		"the server's start is hidden": {`"started":"Thu Dec 31 09:58:00 2026","pid_after":11,"started_after":"Thu Dec 31 09:58:00 2026"`, `"started":"","pid_after":11,"started_after":""`, "the server restarted"},
	} {
		t.Run(name, func(t *testing.T) {
			f, r, _ := projectsOnly(t)
			f.projects = strings.Replace(passingProjects, c.old, c.new, 1)
			if f.projects == passingProjects {
				t.Fatal("the case changes nothing")
			}
			res := r.Execute(context.Background(), []int{4}, "c", nil)
			if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, c.want) {
				t.Errorf("status %s, failure %q, want %q", res.Tiers[0].Status, res.FirstFailure, c.want)
			}
		})
	}
}

// A minor release needs the step: a full run has it, and a merge without it is
// refused, so no result without it can be posted.
func TestScenario11_3_Step12_AMinorReleaseNeedsIt(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Release = ReleaseMinor
	if res := r.Execute(context.Background(), nil, "c", nil); !res.Passed || !slices.Contains(f.ran, step12) {
		t.Fatalf("a minor release ran %v: %+v", f.ran, res)
	}
	r.Subs = []string{DeliveryLocal, DeliveryDocker, SubMint}
	if res := r.Execute(context.Background(), []int{0, 1, 2, 4}, "c", nil); res.Complete || res.Passed {
		t.Error("a run without the step is recorded as a pass")
	}
	p := allParts("abc")
	if _, err := Merge(p[:len(p)-1], ReleaseMinor); err == nil || !strings.Contains(err.Error(), "tier 4 projects run") {
		t.Errorf("merge without 4projects: %v", err)
	}
	var rec ProjectsRun
	if err := json.Unmarshal([]byte(passingProjects), &rec); err != nil {
		t.Fatal(err)
	}
	p[len(p)-1].Tiers[0].Projects = &rec
	res, err := Merge(p, ReleaseMinor)
	if err != nil || !res.Passed {
		t.Fatalf("%v %+v", err, res)
	}
	if !strings.Contains(Report(res), "### Several projects, 11.3 step 12") {
		t.Error("the merged report lacks the step's record")
	}
}

// A merge keeps the failed first attempts, with their records, and the logs of
// every tier-4 part, the mint run's too, whichever part comes first.
func TestScenario11_3_Step12_TheMergeKeepsRetriedAttempts(t *testing.T) {
	rec := func(pid int) *ProjectsRun {
		return &ProjectsRun{First: "a", Second: "b", Processes: []ProcessSeen{{Name: "server", PID: 11, Started: "then", PIDAfter: pid, StartedAfter: "then"}}}
	}
	p := allParts("abc")
	mint, projects := &p[len(p)-2].Tiers[0], &p[len(p)-1].Tiers[0]
	mint.Retried, mint.Logs = []RunAttempt{{Run: "real mint", Failure: "no plan"}}, []string{"logs/mint"}
	projects.Projects = rec(11)
	projects.Retried, projects.Logs = []RunAttempt{{Run: step12, Failure: "the server restarted", Projects: rec(31)}}, []string{"logs/projects"}
	reversed := slices.Clone(p)
	slices.Reverse(reversed)
	for name, parts := range map[string][]Result{"in order": p, "reversed": reversed} {
		res, err := Merge(parts, ReleaseMajor)
		if err != nil || !res.Passed {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		tier := res.Tiers[4]
		if len(tier.Retried) != 2 || len(tier.Logs) != 2 || tier.Projects == nil {
			t.Errorf("%s: retried %+v, logs %v, record %+v", name, tier.Retried, tier.Logs, tier.Projects)
		}
		rep := Report(res)
		for _, want := range []string{"### Retried: real mint", "### Retried: " + step12, "(attempt 1)", "| server | 11, started then | 31, started then | YES |", "- `logs/mint`", "- `logs/projects`"} {
			if !strings.Contains(rep, want) {
				t.Errorf("%s: the merged report lacks %q:\n%s", name, want, rep)
			}
		}
	}
}

// A held run that nobody releases ends by itself at its limit, with the real
// handler's exit code (#671 D7).
func TestScenario11_3_Step12_TheHeldRunEndsWithoutItsRelease(t *testing.T) {
	dir := t.TempDir()
	real, script := filepath.Join(dir, "real"), filepath.Join(dir, "agent-loop-claude")
	mustWrite(t, real, "#!/bin/sh\nexit 3\n", 0o755)
	mustWrite(t, script, holdScript(real, filepath.Join(dir, "release"), time.Second), 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	err := exec.CommandContext(ctx, script, "implement").Run()
	var x *exec.ExitError
	if !errors.As(err, &x) || x.ExitCode() != 3 {
		t.Errorf("the run ended with %v, want the real handler's 3", err)
	}
	if d := time.Since(start); d < time.Second {
		t.Errorf("the run ended after %s, before its limit", d)
	}
}

// The gate's own hold ends after 15 minutes at most.
func TestScenario11_3_Step12_TheGatesHoldHasALimit(t *testing.T) {
	dir := t.TempDir()
	prof := map[string]any{"stages": map[string]any{"implement": map[string]any{"command": []string{"/bin/real", "implement"}}}}
	if _, err := holdImplement(prof, dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "held", "agent-loop-claude"))
	if err != nil || !strings.Contains(string(b), "-lt 900 ]") {
		t.Errorf("the script has no limit of 900 seconds (%v):\n%s", err, b)
	}
}

// ExecServer tells the server's process ID.
func TestScenario11_3_Step12_TheGateKnowsTheServersProcess(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "s")
	pid := 0
	stop, err := ExecServer{Cmd: []string{"/bin/sh", "-c", "echo $$ > '" + dir + "/pid'; touch '" + socket + "'; exec sleep 60"}, Wait: 10 * time.Second}.Start(
		context.Background(), ServerSpec{Config: "c", Log: filepath.Join(dir, "log"), Socket: socket, Started: func(p int) { pid = p }})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	want, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ps", "-o", "pid=", "-p", strings.TrimSpace(string(want))).Output(); err != nil || pid == 0 || strings.TrimSpace(string(out)) != strings.TrimSpace(string(want)) {
		t.Errorf("told %d, want the running %s (%v)", pid, want, err)
	}
	if got := strings.TrimSpace(string(want)); got != jsonInt(pid) {
		t.Errorf("told process %d, want %s", pid, got)
	}
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

// A step that stopped before the pause and the last look at the processes says
// so in the report, and doesn't claim a restart.
func TestScenario11_3_Step12_TheReportOfAStoppedStep(t *testing.T) {
	rep := ProjectsRun{First: "a", Second: "b", Item: "7", Run: "r", Processes: []ProcessSeen{{Name: "server", PID: 11, Started: "then"}}}.report("### Several projects")
	for _, want := range []string{"`b` was added never", "`b` was paused never, and its ready item is #none. The step checked both never", "| server | 11, started then | 0, started none | not known |"} {
		if !strings.Contains(rep, want) {
			t.Errorf("the report lacks %q:\n%s", want, rep)
		}
	}
}

// The held handler runs the real one with its arguments and exit code, and ends
// only once it is released. Only an implement run is held (#671 D7).
func TestScenario11_3_Step12_TheHeldRunWaitsForItsRelease(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "it's here")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, ran := filepath.Join(dir, "real"), filepath.Join(dir, "ran")
	mustWrite(t, real, "#!/bin/sh\necho \"$@\" > \"$(dirname \"$0\")/ran\"\nexit 3\n", 0o755)
	prof := map[string]any{"stages": map[string]any{"implement": map[string]any{"command": []string{real, "implement"}}}}
	release, err := holdImplement(prof, dir)
	if err != nil {
		t.Fatal(err)
	}
	script := prof["stages"].(map[string]any)["implement"].(map[string]any)["command"].([]string)[0]
	code := func(err error) int {
		var x *exec.ExitError
		if errors.As(err, &x) {
			return x.ExitCode()
		}
		return 0
	}
	if got := code(exec.Command(script, "check-args", "implement").Run()); got != 3 {
		t.Errorf("check-args exited %d, want the real handler's 3, without a wait", got)
	}
	os.Remove(ran)
	c := exec.Command(script, "implement", "--skill", "a b")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	defer c.Process.Kill()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(ran); string(b) == "implement --skill a b\n" {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the real handler got %q", b)
		}
	}
	select {
	case err := <-ended:
		t.Fatalf("the run ended before its release: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	mustWrite(t, release, "", 0o600)
	select {
	case err := <-ended:
		if code(err) != 3 {
			t.Errorf("the run ended with %v, want the real handler's 3", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the run didn't end after its release")
	}
	if _, err := holdImplement(map[string]any{}, dir); err == nil {
		t.Error("a profile without an implement stage was held")
	}
}

// A first attempt that failed keeps its record in the result and the report, so
// a restart that it saw isn't hidden by the second attempt's.
func TestScenario11_3_Step12_TheReportKeepsTheFirstAttemptsRecord(t *testing.T) {
	restarted := strings.Replace(passingProjects, `"pid_after":11,"started_after":"Thu Dec 31 09:58:00 2026"`, `"pid_after":31,"started_after":"Thu Dec 31 10:05:00 2026"`, 1)
	for name, first := range map[string][2]string{
		"its test failed":            {"fail", restarted},
		"only its record is refused": {"pass", restarted},
		"it wrote no record":         {"fail", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f, r, _ := projectsOnly(t)
			inner, calls := r.GoTest, 0
			r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
				calls++
				f.projects, f.results[run.Pattern] = passingProjects, [][2]string{{"TestScenario11_3_Live_Step12", "pass"}}
				if calls == 1 {
					f.projects, f.results[run.Pattern] = first[1], [][2]string{{"TestScenario11_3_Live_Step12", first[0]}}
				}
				return inner(ctx, run, env)
			}
			res := r.Execute(context.Background(), []int{4}, "c", nil)
			tier := res.Tiers[0]
			if calls != 2 || tier.Status != Pass || len(tier.Retried) != 1 || len(tier.Projects.Problems()) != 0 {
				t.Fatalf("%d attempts, %+v", calls, tier)
			}
			_, retried, _ := strings.Cut(Report(res), "### Retried: "+step12)
			const table = "| server | 11, started Thu Dec 31 09:58:00 2026 | 31, started Thu Dec 31 10:05:00 2026 | YES |"
			if first[1] == "" {
				if tier.Retried[0].Projects != nil || strings.Contains(retried, "| Process |") {
					t.Errorf("a record from nowhere: %+v\n%s", tier.Retried[0].Projects, retried)
				}
				return
			}
			if !strings.Contains(retried, "#### Several projects, 11.3 step 12 (attempt 1)") || !strings.Contains(retried, table) {
				t.Errorf("the retried section lacks the first attempt's record:\n%s", retried)
			}
			js, _ := json.Marshal(res)
			var back Result
			if err := json.Unmarshal(js, &back); err != nil || back.Tiers[0].Retried[0].Projects == nil || back.Tiers[0].Retried[0].Projects.Processes[0].PIDAfter != 31 {
				t.Errorf("the result lacks the first attempt's record (%v): %s", err, js)
			}
		})
	}
}
