package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// output is a writer that a running command fills while the test reads it.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// liveVersionedServer starts a Temporal dev server with worker versioning, as
// the Compose stack sets it up, and returns a client and its address.
func liveVersionedServer(t *testing.T) (client.Client, string) {
	t.Helper()
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("live Temporal tests run only with AGENT_LOOP_LIVE=1")
	}
	var args []string
	for _, v := range []string{"system.enableDeploymentVersions", "frontend.workerVersioningWorkflowAPIs", "frontend.workerVersioningDataAPIs", "frontend.enableUpdateWorkflowExecution"} {
		args = append(args, "--dynamic-config-value", v+"=true")
	}
	srv, err := testsuite.StartDevServer(context.Background(), testsuite.DevServerOptions{ExtraArgs: args, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop() })
	return srv.Client(), srv.FrontendHostPort()
}

// TestLiveFR15AC5_UpgradeWithAProjectThatNoWorkerServes (#680, TECHNICAL-SPEC
// §6.3 "Upgrades"): the old build's workers polled the queues of two projects,
// and work waits on b's. No worker of the new build can load b, and server
// start still makes its build current and serves both. b's work runs once a
// worker of the new build polls its queue, long after the server started.
func TestLiveFR15AC5_UpgradeWithAProjectThatNoWorkerServes(t *testing.T) {
	c, addr := liveVersionedServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := writeDeployment(t, map[string]string{"a": cleanProfile, "b": gadgets})
	sock, err := os.MkdirTemp("", "al")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sock) })
	body, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, fmt.Sprintf("[temporal]\naddress = %q\n[api]\nsocket = %q\n", addr, filepath.Join(sock, "api.sock"))...)
	if err := os.WriteFile(cfg, body, 0o600); err != nil {
		t.Fatal(err)
	}
	dep, err := profile.LoadDeployment(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// The project workflow's first activity, reported by project and build.
	ran := make(chan string, 16)
	serve := func(project, build string) func() {
		t.Helper()
		opts := workflows.ServeOnly(workflows.WorkerOptions(build), []string{project})
		opts.DisableWorkflowWorker = true
		w := worker.New(c, workflows.ProjectQueue(project, workflows.CoreQueue), opts)
		w.RegisterActivityWithOptions(func(context.Context, workflows.DailyRequest) (int, error) {
			ran <- project + " on " + build
			return 0, nil
		}, activity.RegisterOptions{Name: "DailyRuns"})
		if err := w.Start(); err != nil {
			t.Fatal(err)
		}
		return w.Stop
	}

	// The old build polls both queues, then goes away with work waiting.
	opts := workflows.WorkerOptions("old")
	opts.LocalActivityWorkerOnly = true
	old := worker.New(c, workflows.CoreQueue, opts)
	workflows.RegisterWorkflows(old)
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	stopA, stopB := serve("a", "old"), serve("b", "old")
	if err := setCurrentVersion(ctx, c, "old"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // both queues' pollers are known
	stopB()
	projects := loadServer(t, dep, 0)
	if err := startServerWorkflows(ctx, c, dep, projects); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ran:
		if got != "a on old" {
			t.Fatalf("%s ran, want a on old", got)
		}
	case <-time.After(time.Minute):
		t.Fatal("the old build ran nothing")
	}
	time.Sleep(3 * time.Second) // b's activity waits on its queue
	stopA()
	old.Stop()

	was := version
	version = "new"
	defer func() { version = was }()
	defer serve("a", "new")()
	var out, errOut output
	code := make(chan int, 1)
	go func() { code <- serveProjects(ctx, dep, 0, &out, &errOut) }()
	defer func() { cancel(); <-code }()
	for end := time.Now().Add(90 * time.Second); !strings.Contains(out.String(), "agent-loop server new: projects a, b"); time.Sleep(200 * time.Millisecond) {
		select {
		case got := <-code:
			code <- got
			t.Fatalf("server start: exit %d\n%s%s", got, out.String(), errOut.String())
		default:
		}
		if time.Now().After(end) {
			t.Fatalf("the server didn't start\n%s%s", out.String(), errOut.String())
		}
	}

	time.Sleep(40 * time.Second) // much later than any retry of server start
	for len(ran) > 0 {
		if got := <-ran; got != "a on new" {
			t.Fatalf("%s ran while no worker served b", got)
		}
	}
	defer serve("b", "new")()
	for end := time.After(2 * time.Minute); ; {
		select {
		case got := <-ran:
			if got == "b on new" {
				return
			}
		case <-end:
			t.Fatal("b's work didn't run on the new build's worker")
		}
	}
}
