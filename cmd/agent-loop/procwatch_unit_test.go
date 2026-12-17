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

// Issue #358 (R3): await fails, long before its deadline, once a watched
// worker has exited unasked, and the failure carries the worker's output.
func TestIssue358_AwaitFailsPromptlyWithTheOutputOfAWorkerThatDied(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	p, err := startWatched(exec.Command("sh", "-c", "echo 'instance lock: permission denied' >&2; exit 1"), f)
	if err != nil {
		t.Fatal(err)
	}
	lv := &live{procs: []*watchedProc{p}}
	start := time.Now()
	err = awaitUntil("the item to merge", time.Minute, 10*time.Millisecond, func() bool { return false }, lv.workerDied)
	if err == nil || !strings.Contains(err.Error(), "while waiting for the item to merge") || !strings.Contains(err.Error(), "instance lock: permission denied") {
		t.Fatalf("awaitUntil = %v", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatalf("took %s, want well before the deadline", time.Since(start))
	}
}

// A condition that holds ends the wait; a running worker does not; a
// condition that never holds times out.
func TestIssue358_AwaitPassesOnTheConditionAndTimesOutWithoutIt(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	p, err := startWatched(exec.Command("sleep", "30"), f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.stop(syscall.SIGTERM) })
	lv := &live{procs: []*watchedProc{p}}
	n := 0
	if err := awaitUntil("x", time.Minute, time.Millisecond, func() bool { n++; return n > 3 }, lv.workerDied); err != nil {
		t.Fatalf("a condition that holds: %v", err)
	}
	err = awaitUntil("y", 50*time.Millisecond, 5*time.Millisecond, func() bool { return false }, lv.workerDied)
	if err == nil || err.Error() != "timed out waiting for y" {
		t.Fatalf("no condition: %v", err)
	}
}
