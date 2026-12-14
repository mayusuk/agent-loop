package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Issue #354: a worker that exits at start fails the run promptly, with
// its output in the failure.
func TestIssue354_AWorkerThatExitsAtStartIsReportedWithItsOutput(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	p, err := startWatched(exec.Command("sh", "-c", "echo 'instance lock: permission denied' >&2; exit 1"), f)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the process did not exit")
	}
	err = p.diedEarly()
	if err == nil || !strings.Contains(err.Error(), "instance lock: permission denied") {
		t.Fatalf("diedEarly = %v", err)
	}
}

func TestIssue354_AWorkerWeStopAndARunningOneAreNotEarlyExits(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	p, err := startWatched(exec.Command("sleep", "30"), f)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.diedEarly(); err != nil {
		t.Fatalf("running: %v", err)
	}
	p.stop(syscall.SIGTERM)
	if err := p.diedEarly(); err != nil {
		t.Fatalf("stopped on purpose: %v", err)
	}
}
