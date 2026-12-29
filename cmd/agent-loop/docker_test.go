package main

import (
	"slices"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/runners"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// TestFR14AC2_WorkerAdvertisesDockerOnlyWhenTheDaemonAnswers: a worker
// polls a docker stage's queue only when its Docker daemon answers (work
// plan #164 D9).
func TestFR14AC2_WorkerAdvertisesDockerOnlyWhenTheDaemonAnswers(t *testing.T) {
	up := func() bool { return true }
	down := func() bool { return false }
	stages := map[contract.Stage][]string{contract.StageImplement: {"agent", "docker"}, contract.StageReview: {"agent"}}
	dockerQueue := workflows.ProjectQueue("p", workflows.CapabilityQueue([]string{"agent", "docker"}))

	caps, err := withDocker([]string{"agent"}, up)
	if err != nil || !slices.Equal(caps, []string{"agent", "docker"}) {
		t.Fatalf("with the daemon up: %q, %v", caps, err)
	}
	if !slices.Contains(workflows.WorkerQueues("p", caps, stages, false), dockerQueue) {
		t.Errorf("a worker with docker doesn't poll %s", dockerQueue)
	}

	caps, err = withDocker([]string{"agent"}, down)
	if err != nil || !slices.Equal(caps, []string{"agent"}) {
		t.Fatalf("with the daemon down: %q, %v", caps, err)
	}
	if slices.Contains(workflows.WorkerQueues("p", caps, stages, false), dockerQueue) {
		t.Errorf("a worker without docker polls %s", dockerQueue)
	}

	if _, err := withDocker([]string{"agent", "docker"}, down); err == nil {
		t.Errorf("a worker listing docker started with the daemon down")
	}
	if caps, err := withDocker([]string{"agent", "docker"}, up); err != nil || !slices.Equal(caps, []string{"agent", "docker"}) {
		t.Errorf("listed and up: %q, %v", caps, err)
	}
}

func TestNFR7AC1_DockerRunnerIsFoundOnlyOnAWorkerThatHasOne(t *testing.T) {
	d := &runners.Docker{Worker: "w"}
	if got, ok := dockerRunner(runners.ByRunner{Docker: d}); !ok || got != d {
		t.Errorf("dockerRunner = %v, %v", got, ok)
	}
	if _, ok := dockerRunner(runners.ByRunner{}); ok {
		t.Errorf("a worker with no docker runner has one")
	}
}
