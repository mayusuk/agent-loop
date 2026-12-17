package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// Issue #404: the gate builds the e2e project's image from the seed's
// Dockerfile.agent-loop on the --docker-image base, without the layer cache
// (#451).
func TestIssue404_ProjectImageBuildsTheSeedsDockerfileOnTheBase(t *testing.T) {
	var got []string
	build := projectImage("seed", func(ctx context.Context, args ...string) error { got = args; return nil })
	img, err := build(context.Background(), "agent-loop-base:dev")
	want := []string{"build", "--no-cache", "-f", "seed/Dockerfile.agent-loop", "--build-arg", "BASE=agent-loop-base:dev", "-t", ProjectImageTag, "seed"}
	if err != nil || img != ProjectImageTag || !slices.Equal(got, want) {
		t.Fatalf("image %q, %v, args %q, want %q", img, err, got, want)
	}
	build = projectImage("seed", func(context.Context, ...string) error { return errors.New("docker build: exit status 1") })
	if img, err := build(context.Background(), "b"); err == nil || img != "" {
		t.Fatalf("a failed build: %q, %v", img, err)
	}
}

// Issue #451: the bootstrap script's run step builds tier 4's base image
// without the layer cache, so a pinned download that no longer exists fails
// the gate as it fails the base-image workflow (D3).
func TestIssue451_GateBuildsTheBaseImageWithoutTheLayerCache(t *testing.T) {
	src, err := os.ReadFile(bootstrapScript)
	if err != nil {
		t.Fatal(err)
	}
	var builds []string
	for _, l := range strings.Split(string(src), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "docker build") {
			builds = append(builds, l)
		}
	}
	if len(builds) == 0 {
		t.Fatal("the bootstrap script builds no image")
	}
	for _, b := range builds {
		if !freshBaseBuild(b) {
			t.Errorf("%q: want a --pull --no-cache build of images/base/Dockerfile", b)
		}
	}
}

// freshBaseBuild reports whether a docker build line builds
// images/base/Dockerfile with --pull and --no-cache (D3).
func freshBaseBuild(line string) bool {
	f := strings.Fields(line)
	return slices.Contains(f, "--pull") && slices.Contains(f, "--no-cache") &&
		slices.Contains(f, "images/base/Dockerfile")
}

func TestIssue451_FreshBaseBuildNeedsPullAndNoCache(t *testing.T) {
	for line, want := range map[string]bool{
		`docker build --pull --no-cache -t "$IMAGE" -f images/base/Dockerfile .`: true,
		`docker build --no-cache --pull -t "$IMAGE" -f images/base/Dockerfile .`: true,
		`docker build --no-cache -t "$IMAGE" -f images/base/Dockerfile .`:        false,
		`docker build --pull -t "$IMAGE" -f images/base/Dockerfile .`:            false,
		`docker build -t "$IMAGE" -f images/base/Dockerfile .`:                   false,
		`docker build --pull --no-cache -t "$IMAGE" -f other/Dockerfile .`:       false,
		`docker build --pull=false --no-cache -f images/base/Dockerfile .`:       false,
	} {
		if got := freshBaseBuild(line); got != want {
			t.Errorf("%q: fresh = %v, want %v", line, got, want)
		}
	}
}
