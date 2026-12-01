package runners

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// fakeClaudeScript records claude's arguments and prints usage, like
// claude -p --output-format json; it writes no draft.
const fakeClaudeScript = `#!/bin/sh
printf '%s\n' "$@" > "$AGENT_LOOP_OUT/claude-args.txt"
echo '{"total_cost_usd":0}'
`

// TestT8_LiveDockerClaudeSkipsPermissions: in a real docker run with the
// base image, agent-loop-claude (built from this tree) sees
// AGENT_LOOP_SANDBOX=docker, passes its container check, and runs claude
// with --dangerously-skip-permissions and no --settings (TECHNICAL-SPEC
// §7.2, work plan #206 D1–D3). claude is a fake that writes no draft, so
// the run ends failed after claude ran.
func TestT8_LiveDockerClaudeSkipsPermissions(t *testing.T) {
	d, s := liveDocker(t, "")
	wt := s.Dir.Path
	bin := filepath.Join(wt, ".git", "al-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	arch, err := exec.Command("docker", "version", "-f", "{{.Server.Arch}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "agent-loop-claude"), "../../handlers/cmd/agent-loop-claude")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+strings.TrimSpace(string(arch)))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gitC := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", wt, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitC("commit", "-q", "--allow-empty", "-m", "base")
	gitC("update-ref", "refs/remotes/origin/main", "HEAD")
	gitC("checkout", "-q", "-b", "agent/1")
	head := gitC("rev-parse", "HEAD")

	in, err := json.Marshal(contract.Input{
		ContractVersion: contract.Version, RunID: s.RunID, Stage: contract.StageImplement, Attempt: 1,
		Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), Identity: "coder",
		Project:   contract.InputProject{Name: "p", Tracker: "github", CodeHost: "github"},
		Repo:      contract.InputRepo{URL: s.RepoURL, BaseBranch: "main"},
		Workspace: contract.Workspace{Path: wt, Branch: "agent/1", Head: head},
		Item:      contract.ItemRef{Ref: "1", URL: "https://github.com/mayusuk/agent-loop/issues/1", Type: "feature"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.InputPath, in, 0o600); err != nil {
		t.Fatal(err)
	}
	s.Command = []string{filepath.Join(bin, "agent-loop-claude"), "implement", "--claude", filepath.Join(bin, "claude")}
	if _, err := d.Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(s.LogPath)
	got := liveOut(t, s, "claude-args.txt")
	args := strings.Split(strings.TrimSpace(got), "\n")
	want := []string{"-p", "--output-format", "json", "--dangerously-skip-permissions", "--"}
	if len(args) < len(want) || strings.Join(args[:len(want)], " ") != strings.Join(want, " ") {
		t.Errorf("claude args = %q, want them to start %q\nrun log:\n%s", args, want, log)
	}
	if strings.Contains(got, "--settings") {
		t.Errorf("claude got --settings: %q", args)
	}
	if !strings.Contains(string(log), "the docker runner's container is the sandbox") {
		t.Errorf("run log lacks the container note:\n%s", log)
	}
	if l := leftovers(t, s.RunID); l != "" {
		t.Errorf("left behind: %s", l)
	}
}
