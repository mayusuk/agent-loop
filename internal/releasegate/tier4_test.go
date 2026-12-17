package releasegate

import (
	"context"
	"errors"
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
	want := "reset,real delivery, local runner,reset,real delivery, docker runner,reset,real mint, 11.2 step 10"
	if got := strings.Join(seq, ","); got != want {
		t.Fatalf("sequence %q, want %q", got, want)
	}
	if res.Tiers[0].Status != Pass || len(res.Resets) != 3 || res.Resets[1] != "before tier 4 (real delivery, docker runner): o/e2e: main reset true" {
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
	write := func(dir, result, log string) {
		d := filepath.Join(runs, dir)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if result != "" {
			os.WriteFile(filepath.Join(d, "result.json"), []byte(result), 0o600)
		}
		os.WriteFile(filepath.Join(d, "run.log"), []byte(log), 0o600)
	}
	// A failed run of an earlier gate run is not this run's.
	write("item_agent-loop-sandbox_1_1_implement_1_1", `{"result":"failed"}`, "old\n")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(runs, "item_agent-loop-sandbox_1_1_implement_1_1"), old, old)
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
			d := filepath.Join(runs, dir)
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			if files[0] != "" {
				os.WriteFile(filepath.Join(d, "result.json"), []byte(files[0]), 0o600)
			}
			os.WriteFile(filepath.Join(d, "run.log"), []byte(files[1]), 0o600)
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
