package runners

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestLiveD53_EnvironmentBuild builds a real environment, runs a handler in
// it, and stops a build half-way. It tags the live image as a base release
// that doesn't exist, and removes every image it made.
func TestLiveD53_EnvironmentBuild(t *testing.T) {
	d, spec := liveDocker(t, `cat /opt/proof > "$AGENT_LOOP_OUT/proof"`)
	const base = "ghcr.io/mayusuk/agent-loop-base:0.0.516"
	docker := func(stdin string, args ...string) string {
		cmd := exec.Command("docker", args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("docker %q: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	docker("FROM "+spec.Image+"\nLABEL "+BaseLabel+"=0.0.516\n", "build", "--quiet", "--tag", base, "-")
	images := []string{base}
	t.Cleanup(func() { exec.Command("docker", append([]string{"image", "rm", "--force"}, images...)...).Run() })

	t.Setenv("AGENT_LOOP_SECRET_X", "s3cret-value")
	tree := t.TempDir()
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(tree, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("keep.txt", "keep")
	write("drop.log", "drop")
	write(".dockerignore", "*.log\n")
	// The time keeps the steps from coming out of the layer cache.
	write("Dockerfile", "FROM alpine AS early\nRUN echo early > /early\n\nFROM "+base+"\nENV NONCE="+time.Now().Format("150405.000")+`
USER root
COPY . /src
COPY --from=early /early /early
RUN --mount=type=cache,target=/cache echo cached > /cache/x
RUN test ! -e /src/drop.log && test -e /src/keep.txt && ! env | grep s3cret
RUN node -e 'require("http").get({host:new URL(process.env.http_proxy).hostname,port:3128,path:"http://169.254.169.254/"},r=>process.exit(r.statusCode===403?0:1)).on("error",()=>process.exit(2))'
RUN stat -c %a /src/keep.txt > /opt/proof
USER agent
`)
	b := ports.EnvironmentBuild{RunID: spec.RunID, Project: "Live_Test", Tree: tree, Dockerfile: "Dockerfile", Context: ".", LogPath: spec.LogPath}
	image, err := d.BuildEnvironment(context.Background(), b)
	log, _ := os.ReadFile(spec.LogPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	images = append(images, image)
	if !strings.Contains(string(log), "agent-loop: the build asked for 169.254.169.254") {
		t.Errorf("the proxy's log is missing:\n%s", log)
	}
	spec.Image = image
	if out, err := d.Run(context.Background(), spec); err != nil || out.ExitCode != 0 {
		t.Fatalf("run = %+v, %v", out, err)
	}
	if got := strings.TrimSpace(liveOut(t, spec, "proof")); got != "644" {
		t.Errorf("proof = %q", got)
	}

	// Stopped in a step: the CLI, its plugin and the step in the daemon end.
	// The numbers push the first line through the redactor's hold-back.
	write("Dockerfile", "FROM "+base+"\nUSER root\nRUN echo started-$((500+16)) && seq 2000 && sleep 299 && echo late\n")
	b.LogPath = filepath.Join(t.TempDir(), "stopped.log")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if l, _ := os.ReadFile(b.LogPath); strings.Contains(string(l), "started-516") {
				cancel()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	start := time.Now()
	if _, err := d.BuildEnvironment(ctx, b); !errors.Is(err, context.Canceled) {
		l, _ := os.ReadFile(b.LogPath)
		t.Fatalf("err = %v\n%s", err, l)
	}
	t.Logf("stopped after %s", time.Since(start))
	if out, _ := exec.Command("pgrep", "-f", b.RunID+"|al-build-").Output(); len(out) != 0 {
		t.Errorf("processes left: %s", out)
	}
	if out := docker("", "ps", "--all", "--quiet", "--filter", "label="+RunLabel+"="+b.RunID); out != "" {
		t.Errorf("containers left: %s", out)
	}
	if left, _ := filepath.Glob(filepath.Join(d.TempRoot, "al-build-*")); len(left) != 0 {
		t.Errorf("files left: %q", left)
	}
	// The daemon runs no more of the step.
	time.Sleep(time.Second)
	if out := docker("", "run", "--rm", "--pid", "host", "--pull", "never", "--entrypoint", "sh", image, "-c", "cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\\0' ' ' | grep -c '[s]leep 299' || true"); out != "0" {
		t.Errorf("the step still runs in the daemon: %s", out)
	}
}
