package main

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Issue #404: the gate builds the e2e project's image from the seed's
// Dockerfile.agent-loop on the --docker-image base.
func TestIssue404_ProjectImageBuildsTheSeedsDockerfileOnTheBase(t *testing.T) {
	var got []string
	build := projectImage("seed", func(ctx context.Context, args ...string) error { got = args; return nil })
	img, err := build(context.Background(), "agent-loop-base:dev")
	want := []string{"build", "-f", "seed/Dockerfile.agent-loop", "--build-arg", "BASE=agent-loop-base:dev", "-t", ProjectImageTag, "seed"}
	if err != nil || img != ProjectImageTag || !slices.Equal(got, want) {
		t.Fatalf("image %q, %v, args %q, want %q", img, err, got, want)
	}
	build = projectImage("seed", func(context.Context, ...string) error { return errors.New("docker build: exit status 1") })
	if img, err := build(context.Background(), "b"); err == nil || img != "" {
		t.Fatalf("a failed build: %q, %v", img, err)
	}
}
