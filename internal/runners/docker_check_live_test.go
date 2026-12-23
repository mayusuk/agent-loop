package runners

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestLiveD53_EnvironmentCheck runs environment checks in real containers:
// the command starts at the repository's root with no credential, its exit
// code comes back, and a check that is stopped leaves no container.
func TestLiveD53_EnvironmentCheck(t *testing.T) {
	d, spec := liveDocker(t, `exit 0`)
	const image = "agent-loop-env/live-test:518" // the live image with a base label, removed at the end
	cmd := exec.Command("docker", "build", "--quiet", "--tag", image, "-")
	cmd.Stdin = strings.NewReader("FROM " + spec.Image + "\nLABEL " + BaseLabel + "=0.0.518\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v\n%s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "image", "rm", "--force", image).Run() })
	spec.Image = image
	t.Setenv("AGENT_LOOP_SECRET_X", "s3cret-value")
	check := func(ctx context.Context, limit time.Duration, script string) (ports.RunOutcome, string, error) {
		t.Helper()
		os.Remove(spec.LogPath)
		out, err := d.Run(ctx, ports.RunSpec{Check: true, RunID: spec.RunID, Command: []string{"sh", "-c", script}, Dir: spec.Dir,
			LogPath: spec.LogPath, TimeLimit: limit, Runner: "docker", Image: spec.Image, Egress: spec.Egress})
		log, _ := os.ReadFile(spec.LogPath)
		return out, string(log), err
	}
	ctx := context.Background()
	out, log, err := check(ctx, time.Minute, `test -e .git || exit 3; env | grep -i 's3cret\|^AGENT_LOOP_\|TOKEN' && exit 4; echo checked; exit 0`)
	if err != nil || out.ExitCode != 0 || out.TimedOut || !strings.Contains(log, "checked") {
		t.Errorf("a passing check: %+v, %v\n%s", out, err, log)
	}
	for _, code := range []string{"1", "125", "127"} {
		if out, log, err := check(ctx, time.Minute, "exit "+code); err != nil || out.TimedOut || code != strconv.Itoa(out.ExitCode) {
			t.Errorf("exit %s: %+v, %v\n%s", code, out, err, log)
		}
	}
	if out, log, err := check(ctx, 5*time.Second, "sleep 299"); err != nil || !out.TimedOut {
		t.Errorf("a slow check: %+v, %v\n%s", out, err, log)
	}
	if left := leftovers(t, spec.RunID); left != "" {
		t.Errorf("containers or networks left: %s", left)
	}
}
