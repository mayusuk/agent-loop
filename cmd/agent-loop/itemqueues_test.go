package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// TestTECH64_AWorkerStartsTheQueuesOfWaitingRuns (#639): with every stage
// moved to Docker, a worker starts the queue that an item in progress still
// waits on, at its start or at a later heartbeat, once. A queue that doesn't
// start, or a read that fails, is reported and tried again.
func TestTECH64_AWorkerStartsTheQueuesOfWaitingRuns(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	stages := map[contract.Stage][]string{contract.StageReview: {"agent", "docker"}}
	var started []string
	var fail, outdated error
	var out, errOut strings.Builder
	q := &queueSet{
		caps: []string{"agent", "docker", "x"}, stages: stages, project: "p", runs: db,
		polled: workflows.WorkerQueues([]string{"agent", "docker", "x"}, stages, false),
		start: func(q string) error {
			if fail != nil {
				return fmt.Errorf("queue %s: %w", q, fail)
			}
			started = append(started, q)
			return nil
		},
		outdated: func() error { return outdated },
		stdout:   &out, stderr: &errOut,
	}
	q.poll(ctx)
	if len(started) != 0 {
		t.Fatalf("started %v with no waiting run", started)
	}
	for id, caps := range map[string][]string{"r1": {"agent"}, "r2": {"agent", "gpu"}, "r3": {"agent", "docker"}} {
		if err := db.StartRun(ctx, projection.StageRun{RunID: id, Project: "p", Item: id, Stage: contract.StageReview, Attempt: 1, Started: testNow, Caps: caps}); err != nil {
			t.Fatal(err)
		}
	}
	// The profile changed under the worker: the set may be a new one.
	outdated = errors.New("restart it")
	q.poll(ctx)
	q.poll(ctx)
	if n := strings.Count(errOut.String(), "not polling cap:agent, which a waiting run uses: restart it"); n != 1 || len(started) != 0 {
		t.Errorf("started %v, said %d times why not; want none and once", started, n)
	}
	outdated = nil
	fail = errors.New("no namespace")
	q.poll(ctx)
	if !strings.Contains(errOut.String(), "queue cap:agent: no namespace") || out.Len() != 0 {
		t.Errorf("stdout %q, stderr %q; want the failed queue", out.String(), errOut.String())
	}
	fail = nil
	q.poll(ctx)
	q.poll(ctx)
	if !slices.Equal(started, []string{"cap:agent"}) {
		t.Errorf("started %v, want cap:agent once", started)
	}
	if !strings.Contains(out.String(), "also polls cap:agent") {
		t.Errorf("stdout %q doesn't name the queue", out.String())
	}
	errOut.Reset()
	q.runs = failingRuns{}
	q.poll(ctx)
	if !strings.Contains(errOut.String(), "disk") {
		t.Errorf("stderr %q doesn't say why", errOut.String())
	}
}

type failingRuns struct{}

func (failingRuns) WaitingCaps(context.Context, string) ([][]string, error) {
	return nil, errors.New("disk")
}

// TestTECH64_AWorkerSeesThatItsStagesChanged (#639): the check reads the
// profile on disk; only a stage's runner or capabilities make the worker
// outdated.
func TestTECH64_AWorkerSeesThatItsStagesChanged(t *testing.T) {
	dir := t.TempDir()
	path, cfg := filepath.Join(dir, ".agent-loop.toml"), filepath.Join(dir, "deployment.toml")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(cfg, "[projects.widgets]\nprofile = \""+path+"\"\n")
	write(path, cleanProfile)
	dep, err := loadDeployment(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, loaded, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.BaseBranch = "main"; stagesChanged(cfg, loaded) != nil {
		t.Errorf("the same profile: %v", stagesChanged(cfg, loaded))
	}
	const review = "[stages.review]\n"
	for _, c := range []struct {
		name, text string
		changed    bool
	}{
		{"another setting", "wip = 2\n" + cleanProfile, false},
		{"runner", strings.Replace(cleanProfile, review, review+"runner = \"local-unsandboxed\"\n", 1), true},
		{"capabilities", strings.Replace(cleanProfile, review, review+"capabilities = [\"agent\", \"x\"]\n", 1), true},
		{"not readable", "[", true},
	} {
		write(path, c.text)
		if err := stagesChanged(cfg, loaded); (err != nil) != c.changed {
			t.Errorf("%s: %v, want changed %v", c.name, err, c.changed)
		}
	}
}
