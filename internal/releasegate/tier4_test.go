package releasegate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Issue #404: tier 4's docker run started on the main the local run had just
// changed, so every issue was already done. Each tier-4 run after the first
// starts from a fresh reset.
func TestIssue404_EachTier4RunStartsFromAFreshReset(t *testing.T) {
	f := passing(t)
	r := f.runner()
	var seq []string
	r.Reset = func(context.Context) ([]string, error) {
		seq = append(seq, "reset")
		return []string{"o/e2e: main reset true"}, nil
	}
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		seq = append(seq, run.Name)
		return inner(ctx, run, env)
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	want := "reset,real delivery, local runner,reset,real delivery, docker runner,reset,real mint, 11.2 step 10,reset,several projects, 11.3 step 12,reset"
	if got := strings.Join(seq, ","); got != want {
		t.Fatalf("sequence %q, want %q", got, want)
	}
	if res.Tiers[0].Status != Pass || len(res.Resets) != 5 || res.Resets[1] != "before tier 4 (real delivery, docker runner): o/e2e: main reset true" {
		t.Fatalf("resets %q, result %+v", res.Resets, res)
	}
}

// A sub-tier runs one runner: the run's own first reset is enough.
func TestIssue404_ASingleTier4RunIsResetOnce(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	n := 0
	r.Reset = func(context.Context) ([]string, error) { n++; return nil, nil }
	if res := r.Execute(context.Background(), []int{4}, "c", nil); n != 1 || res.Tiers[0].Status != Pass {
		t.Fatalf("resets %d, %+v", n, res)
	}
}

// Work plan #430: a sub-tier subset resets before each of its runs after
// the first; a run left out neither runs nor counts as the first.
func TestIssue430_ATier4SubsetResetsBeforeEachRunAfterItsFirst(t *testing.T) {
	for _, c := range []struct {
		subs   []string
		want   string
		resets int
	}{
		{[]string{DeliveryDocker, SubMint}, "reset,real delivery, docker runner,reset,real mint, 11.2 step 10", 2},
		{[]string{SubMint}, "reset,real mint, 11.2 step 10", 1},
		{[]string{DeliveryLocal, SubMint}, "reset,real delivery, local runner,reset,real mint, 11.2 step 10", 2},
	} {
		f := passing(t)
		r := f.runner()
		r.Subs = c.subs
		var seq []string
		r.Reset = func(context.Context) ([]string, error) {
			seq = append(seq, "reset")
			return []string{"o/e2e: main reset true"}, nil
		}
		inner := r.GoTest
		r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
			seq = append(seq, run.Name)
			return inner(ctx, run, env)
		}
		res := r.Execute(context.Background(), []int{4}, "c", nil)
		if got := strings.Join(seq, ","); got != c.want || len(res.Resets) != c.resets || res.Tiers[0].Status != Pass {
			t.Errorf("subs %v: sequence %q, want %q; resets %q, want %d", c.subs, got, c.want, res.Resets, c.resets)
		}
	}
}

// Work plan #430 D7: tier 4's step-10 run is a §11.2 run, so a failure is
// reset and run once more, as tier 3's are (TECHNICAL-SPEC §14).
func TestIssue430_AFailedMintRunIsResetAndRetriedOnce(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{SubMint}
	resets := 0
	r.Reset = func(context.Context) ([]string, error) { resets++; return []string{"o/e2e: main reset true"}, nil }
	failFirst(r, "^TestScenario11_2_Live_Step10$", [][2]string{{"TestScenario11_2_Live_Step10", "fail"}})
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	tier := res.Tiers[0]
	if tier.Status != Pass || res.FirstFailure != "" {
		t.Fatalf("tier %+v, first failure %q", tier, res.FirstFailure)
	}
	if !slices.Equal(f.ran, []string{"real mint, 11.2 step 10", "real mint, 11.2 step 10"}) || resets != 2 {
		t.Fatalf("ran %v, resets %d", f.ran, resets)
	}
	if len(tier.Retried) != 1 || tier.Retried[0].Run != "real mint, 11.2 step 10" || len(tier.Retried[0].Resets) != 1 {
		t.Fatalf("retried %+v", tier.Retried)
	}
	if !strings.Contains(f.started[1], "tier4-2-retry") {
		t.Fatalf("server configs %v: the retry needs its own run directory", f.started)
	}
}

func TestIssue430_AMintRunThatFailsTwiceFailsTheTier(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_2_Live_Step10$"] = [][2]string{{"TestScenario11_2_Live_Step10", "fail"}}
	r := f.runner()
	r.Subs = []string{SubMint}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "TestScenario11_2_Live_Step10: fail") || len(f.ran) != 2 || len(res.Tiers[0].Retried) != 1 {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
}

func TestIssue430_ASkippedMintRunIsNotRetried(t *testing.T) {
	f := passing(t)
	f.results["^TestScenario11_2_Live_Step10$"] = [][2]string{{"TestScenario11_2_Live_Step10", "skip"}}
	r := f.runner()
	r.Subs = []string{SubMint}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || len(f.ran) != 1 || len(res.Tiers[0].Retried) != 0 {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
}

// The delivery runs retry per issue inside the test, not as a whole run.
func TestIssue430_AFailedDeliveryRunIsNotRetriedAsAWhole(t *testing.T) {
	f := passing(t)
	f.results["^TestRealDelivery_Live$/^LocalRunner$"] = [][2]string{{"TestRealDelivery_Live/LocalRunner", "fail"}}
	res := f.runner().Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !slices.Equal(f.ran, []string{"real delivery, local runner"}) || len(res.Tiers[0].Retried) != 0 {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
}

func TestIssue404_AFailedResetBetweenTier4RunsFailsTheTier(t *testing.T) {
	f := passing(t)
	r := f.runner()
	n := 0
	r.Reset = func(context.Context) ([]string, error) {
		if n++; n == 2 {
			return nil, errors.New("boom")
		}
		return nil, nil
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "reset before real delivery, docker runner: boom") || contains(f.ran, "real delivery, docker runner") {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
}

// Issue #404: implement runs failed with "no new commit" and nothing the gate
// kept said so. Every handler run of the project that did not end done keeps
// its result.json and run.log, redacted, beside the run's logs.
func TestIssue404_AFailedHandlerRunsOutputIsKeptRedacted(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	runs := t.TempDir()
	r.RunsDir = runs
	r.Scrub = []string{"s3cret-value"}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	write := func(dir, result, log string) { writeRunDir(t, runs, dir, result, log, time.Time{}) }
	// A failed run of an earlier gate run is not this run's.
	writeRunDir(t, runs, "item_agent-loop-sandbox_1_1_implement_1_1", `{"result":"failed"}`, "old\n", time.Now().Add(-time.Hour))
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		write("item_agent-loop-sandbox_30_1_implement_1_1", `{"result":"failed","failed":{"reason":"no new commit since d9ae555"}}`,
			"agent-loop-claude implement: token s3cret-value ghp_abcdefghijklmnopqrstuvwxyz0123\nresult: failed: no new commit\n")
		write("item_agent-loop-sandbox_31_1_implement_1_1", "", "killed before a result\n")
		write("item_agent-loop-sandbox_32_1_implement_1_1", `{"result":"done"}`, "fine\n")
		write("item_another-project_9_1_implement_1_1", `{"result":"failed"}`, "not ours\n")
		return inner(ctx, run, env)
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	logs := res.Tiers[0].Logs
	for _, want := range []string{
		"release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/result.json",
		"release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/run.log",
		"release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_31_1_implement_1_1/run.log",
	} {
		if !slices.Contains(logs, want) {
			t.Errorf("tier logs %v lack %s", logs, want)
		}
	}
	for _, l := range logs {
		for _, not := range []string{"_1_1_implement", "_32_1_", "another-project"} {
			if strings.Contains(l, not) {
				t.Errorf("kept %s", l)
			}
		}
	}
	b, err := os.ReadFile(filepath.Join(out, "release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/run.log"))
	if err != nil || strings.Contains(string(b), "s3cret-value") || strings.Contains(string(b), "ghp_") || !strings.Contains(string(b), "no new commit") {
		t.Errorf("run.log = %q, %v: want it kept and redacted", b, err)
	}
	b, err = os.ReadFile(filepath.Join(out, "release-gate-logs/tier4-1/runs/item_agent-loop-sandbox_30_1_implement_1_1/result.json"))
	if err != nil || !strings.Contains(string(b), "no new commit since d9ae555") {
		t.Errorf("result.json = %q, %v", b, err)
	}
	if !strings.Contains(Report(res), "runs/item_agent-loop-sandbox_30_1_implement_1_1/result.json") {
		t.Errorf("the report does not name the kept run:\n%s", Report(res))
	}
}

// writeRunDir writes a handler run's directory under runs. An empty result is
// not written, and a zero mtime leaves the directory's own.
func writeRunDir(t *testing.T, runs, dir, result, log string, mtime time.Time) {
	t.Helper()
	d := filepath.Join(runs, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if result != "" {
		mustWrite(t, filepath.Join(d, "result.json"), result, 0o600)
	}
	mustWrite(t, filepath.Join(d, "run.log"), log, 0o600)
	if !mtime.IsZero() {
		if err := os.Chtimes(d, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

// keepRunsRig is a tier-4 docker run whose test writes the given handler
// run directories (name to result.json and run.log; an empty result.json is
// not written) into a runs directory. It returns the result and the gate's
// log directory.
func keepRunsRig(t *testing.T, dirs map[string][2]string) (Result, string) {
	t.Helper()
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	runs := t.TempDir()
	r.RunsDir = runs
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		for dir, files := range dirs {
			writeRunDir(t, runs, dir, files[0], files[1], time.Time{})
		}
		return inner(ctx, run, env)
	}
	return r.Execute(context.Background(), []int{4}, "c", nil), r.LogDir
}

// Issue #404 R4: a run that answered needs_owner (#32 and #33 in the live
// failure) is kept like a failed one.
func TestIssue404_ANeedsOwnerHandlerRunIsKept(t *testing.T) {
	dir := "item_agent-loop-sandbox_32_1_implement_1_1"
	res, logDir := keepRunsRig(t, map[string][2]string{dir: {`{"result":"needs_owner","needs_owner":{"question":"already on main?"}}`, "asked the owner\n"}})
	for _, f := range []string{"result.json", "run.log"} {
		if want := "release-gate-logs/tier4-1/runs/" + dir + "/" + f; !slices.Contains(res.Tiers[0].Logs, want) {
			t.Errorf("tier logs %v lack %s", res.Tiers[0].Logs, want)
		}
	}
	b, err := os.ReadFile(filepath.Join(logDir, "tier4-1", "runs", dir, "result.json"))
	if err != nil || !strings.Contains(string(b), "needs_owner") {
		t.Errorf("result.json = %q, %v", b, err)
	}
}

// Issue #571: the file system's clock can run behind the process's (Linux
// stamps files with the time of the last kernel tick), so a run written right
// after the start can carry a time in the second before it. It is still this
// run's.
func TestIssue571_ARunStampedJustBeforeTheStartIsKept(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	r.RunsDir = t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(t.TempDir(), "release-gate-logs"), "release-gate-logs"
	second := time.Now().Truncate(time.Second)
	r.Now = func() time.Time { return second.Add(time.Millisecond) }
	added, reused := "item_agent-loop-sandbox_32_1_implement_1_1", "item_agent-loop-sandbox_33_1_implement_1_1"
	// One directory is there before the start and written to again after it.
	writeRunDir(t, r.RunsDir, reused, "", "started\n", second.Add(-time.Hour))
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		for _, dir := range []string{added, reused} {
			writeRunDir(t, r.RunsDir, dir, `{"result":"needs_owner"}`, "asked the owner\n", second.Add(-time.Millisecond))
		}
		return inner(ctx, run, env)
	}
	logs := r.Execute(context.Background(), []int{4}, "c", nil).Tiers[0].Logs
	for _, dir := range []string{added, reused} {
		for _, file := range []string{"result.json", "run.log"} {
			if want := "release-gate-logs/tier4-1/runs/" + dir + "/" + file; !slices.Contains(logs, want) {
				t.Errorf("tier logs %v lack %s", logs, want)
			}
		}
	}
}

// Issue #571: a run that failed just before the start, in the same second,
// is an earlier run's.
func TestIssue571_ARunFinishedJustBeforeTheStartIsNotKept(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	r.RunsDir = t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(t.TempDir(), "release-gate-logs"), "release-gate-logs"
	second := time.Now().Truncate(time.Second)
	r.Now = func() time.Time { return second.Add(900 * time.Millisecond) }
	writeRunDir(t, r.RunsDir, "item_agent-loop-sandbox_32_1_implement_1_1", `{"result":"failed"}`, "an earlier run\n", second.Add(100*time.Millisecond))
	for _, l := range r.Execute(context.Background(), []int{4}, "c", nil).Tiers[0].Logs {
		if strings.Contains(l, "/runs/") {
			t.Errorf("kept %s", l)
		}
	}
}

// Work plan #571 D1: when the results directory can't be listed at the start,
// a failed run is still kept, and the gate says why earlier ones may be too.
func TestIssue571_AnUnlistableResultsDirAtTheStartLosesNoRun(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	var said strings.Builder
	r.Out = &said
	r.RunsDir = filepath.Join(t.TempDir(), "results")
	mustWrite(t, r.RunsDir, "not a directory", 0o600)
	r.LogDir, r.LogRel = filepath.Join(t.TempDir(), "release-gate-logs"), "release-gate-logs"
	dir := "item_agent-loop-sandbox_32_1_implement_1_1"
	inner := r.GoTest
	r.GoTest = func(ctx context.Context, run Run, env []string) ([]byte, error) {
		if err := os.Remove(r.RunsDir); err != nil {
			t.Fatal(err)
		}
		writeRunDir(t, r.RunsDir, dir, `{"result":"failed"}`, "failed\n", time.Time{})
		return inner(ctx, run, env)
	}
	logs := r.Execute(context.Background(), []int{4}, "c", nil).Tiers[0].Logs
	if want := "release-gate-logs/tier4-1/runs/" + dir + "/result.json"; !slices.Contains(logs, want) {
		t.Errorf("tier logs %v lack %s", logs, want)
	}
	if !strings.Contains(said.String(), "listing the handler runs before tier4-1") {
		t.Errorf("the gate said %q", said.String())
	}
}

// Review of #589, R4: a run directory that can't be read is named, before and
// after the run, instead of being skipped in silence.
func TestIssue571_AnUnreadableRunDirIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	var said strings.Builder
	r := &Runner{Out: &said, RunsDir: t.TempDir(), LogDir: t.TempDir()}
	dir := "item_agent-loop-sandbox_32_1_implement_1_1"
	writeRunDir(t, r.RunsDir, dir, `{"result":"failed"}`, "failed\n", time.Time{})
	// Listable but not searchable: ReadDir works and every Info fails.
	if err := os.Chmod(r.RunsDir, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r.RunsDir, 0o700) })
	r.runDirTimes("tier4-1")
	if want := "reading the handler run " + dir + " before tier4-1"; !strings.Contains(said.String(), want) {
		t.Errorf("before the run the gate said %q, want %q", said.String(), want)
	}
	said.Reset()
	r.keepRunOutputs("tier4-1", "agent-loop-sandbox", nil)
	if want := "keeping the handler run " + dir + ": "; !strings.Contains(said.String(), want) {
		t.Errorf("after the run the gate said %q, want %q", said.String(), want)
	}
}

// Issue #595: a kept run's result.json or run.log that can't be read is
// named, and the other file is still kept. One that is simply missing isn't
// worth a message.
func TestIssue595_AnUnreadableKeptFileIsReported(t *testing.T) {
	const dir = "item_agent-loop-sandbox_32_1_implement_1_1"
	for _, bad := range keptRunFiles {
		for _, missing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s missing=%v", bad, missing), func(t *testing.T) {
				var said strings.Builder
				r := &Runner{Out: &said, RunsDir: t.TempDir(), LogDir: t.TempDir()}
				writeRunDir(t, r.RunsDir, dir, `{"result":"failed"}`, "failed\n", time.Time{})
				p := filepath.Join(r.RunsDir, dir, bad)
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if !missing { // a directory can't be read as a file, even by root
					if err := os.Mkdir(p, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				r.keepRunOutputs("tier4-1", "agent-loop-sandbox", nil)
				want := "keeping " + bad + " of the handler run " + dir + ": "
				if got := strings.Contains(said.String(), want); got == missing {
					t.Errorf("the gate said %q; want %q in it: %v", said.String(), want, !missing)
				}
				if len(r.logs) != 1 || strings.HasSuffix(r.logs[0], bad) {
					t.Errorf("kept %q, want only the other file", r.logs)
				}
			})
		}
	}
}

// Issue #404 R3: a kept run.log over the cap keeps its last keptLogCap bytes,
// like the other kept logs (issue #365): the head goes, the final result line
// stays.
func TestIssue404_AKeptRunLogOverTheCapKeepsItsTail(t *testing.T) {
	defer func(c int) { keptLogCap = c }(keptLogCap)
	keptLogCap = 100
	dir := "item_agent-loop-sandbox_30_1_implement_1_1"
	log := "first line\n" + strings.Repeat("early line\n", 2*(keptLogCap+tailMargin)/len("early line\n")) + "result: failed: no new commit\n"
	_, logDir := keepRunsRig(t, map[string][2]string{dir: {`{"result":"failed"}`, log}})
	b, err := os.ReadFile(filepath.Join(logDir, "tier4-1", "runs", dir, "run.log"))
	if err != nil || len(b) > keptLogCap || strings.Contains(string(b), "first line") || !strings.HasSuffix(string(b), "result: failed: no new commit\n") {
		t.Errorf("run.log = %q (%d bytes), %v: want at most %d bytes ending in the result line", b, len(b), err, keptLogCap)
	}
}

// Without a runs directory or a log directory nothing is read or kept.
func TestIssue404_NoRunsDirKeepsNoHandlerRuns(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	out := t.TempDir()
	r.LogDir, r.LogRel = filepath.Join(out, "release-gate-logs"), "release-gate-logs"
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	for _, l := range res.Tiers[0].Logs {
		if strings.Contains(l, "/runs/") {
			t.Errorf("kept %s", l)
		}
	}
}

// Issue #404: the docker run's image had no Go. The gate builds the project's
// image from the base image once, and the docker stages name it.
func TestIssue404_TheDockerRunUsesTheProjectImageBuiltFromTheBase(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.DockerImage = "agent-loop-base:dev"
	var bases []string
	r.ProjectImage = func(ctx context.Context, base string) (string, error) {
		bases = append(bases, base)
		return "agent-loop-e2e-project:gate", nil
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Pass || len(bases) != 1 || bases[0] != "agent-loop-base:dev" {
		t.Fatalf("bases %v, %+v", bases, res)
	}
	local, docker := readProfile(t, f.specs[0]), readProfile(t, f.specs[1])
	if !strings.Contains(docker, `image = "agent-loop-e2e-project:gate"`) || strings.Contains(docker, "agent-loop-base:dev") {
		t.Errorf("docker profile:\n%s", docker)
	}
	if strings.Contains(local, "image") {
		t.Errorf("local profile names an image:\n%s", local)
	}
}

func TestIssue404_AFailedProjectImageBuildFailsTheDockerRun(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Subs = []string{DeliveryDocker}
	r.ProjectImage = func(ctx context.Context, base string) (string, error) {
		if base != DefaultDockerImage {
			t.Errorf("base %q, want the default %q", base, DefaultDockerImage)
		}
		return "", errors.New("no space left")
	}
	res := r.Execute(context.Background(), []int{4}, "c", nil)
	if res.Tiers[0].Status != Fail || !strings.Contains(res.FirstFailure, "building the project image: no space left") || len(f.ran) != 0 {
		t.Fatalf("ran %v, %+v", f.ran, res)
	}
}

// The seed's project image extends the base image with Go (TECHNICAL-SPEC T10).
func TestIssue404_TheSeedHasAProjectImageWithGo(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(seedDir, ProjectDockerfile))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"ARG BASE", "FROM ${BASE}", "COPY --from=go /usr/local/go /usr/local/go", "ENV PATH=/usr/local/go/bin:$PATH", "GOTOOLCHAIN=local", "FROM golang@sha256:"} {
		if !strings.Contains(s, want) {
			t.Errorf("%s lacks %q", ProjectDockerfile, want)
		}
	}
	// Go comes from the same pinned golang image the base image builds with.
	base, err := os.ReadFile("../../images/base/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	digest := regexp.MustCompile(`golang@sha256:[0-9a-f]{64}`)
	if d := digest.FindString(string(base)); d == "" || digest.FindString(s) != d {
		t.Errorf("%s pins %q, the base image %q", ProjectDockerfile, digest.FindString(s), d)
	}
}

func readProfile(t *testing.T, s ServerSpec) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(s.Config), "profile.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
