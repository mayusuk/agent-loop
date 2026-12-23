package runners

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// checkFixture is a docker fixture whose spec is an environment check.
func checkFixture(t *testing.T) *dockerFixture {
	f := newDockerFixture(t)
	s := f.spec
	f.spec = ports.RunSpec{Check: true, RunID: s.RunID, Command: []string{"make", "test"}, Dir: s.Dir, LogPath: s.LogPath,
		TimeLimit: s.TimeLimit, Runner: profile.RunnerDocker, Image: s.Image, Egress: s.Egress}
	return f
}

// TestTECH72_TheCheckContainerGetsNoCredentials: the commit under check gets
// its tree and the filtered network, and nothing of the worker's.
func TestTECH72_TheCheckContainerGetsNoCredentials(t *testing.T) {
	f := checkFixture(t)
	f.env["ANTHROPIC_API_KEY"] = "sk-worker"
	f.d.PassEnv = []string{"ANTHROPIC_API_KEY"}
	if _, err := f.d.Run(context.Background(), f.spec); err != nil {
		t.Fatal(err)
	}
	args := f.createArgs(fakeContainer)
	if m := flagValues(args, "--mount"); len(m) != 1 || !strings.Contains(m[0], "source="+f.spec.Dir.Path+",") {
		t.Errorf("mounts = %q, want the tree only", m)
	}
	if n := flagValues(args, "--network"); !slices.Equal(n, []string{"none"}) {
		t.Errorf("network = %q", n)
	}
	env := strings.Join(flagValues(args, "--env"), "\n")
	for _, bad := range []string{"AGENT_LOOP_", "GH_TOKEN", "ANTHROPIC"} {
		if strings.Contains(env, bad) {
			t.Errorf("%s in the container's environment:\n%s", bad, env)
		}
	}
	for _, want := range []string{"HOME=", "TMPDIR=", "HTTPS_PROXY=", "NO_PROXY="} {
		if !strings.Contains(env, want) {
			t.Errorf("no %s in the container's environment:\n%s", want, env)
		}
	}
	if tail := args[len(args)-3:]; !slices.Equal(tail, []string{ContainerDir + "/check.sh", "make", "test"}) {
		t.Errorf("command = %q", tail)
	}
	files := f.tarFiles(fakeContainer)
	for _, bad := range []string{"env", "relay.js", "credential.js", "entry.sh", "gitconfig"} {
		if files["agent-loop/"+bad] != nil {
			t.Errorf("%s copied into the container", bad)
		}
	}
	for _, c := range f.calls() {
		if slices.Contains(c.Args, ContainerDir+"/relay.js") {
			t.Error("a credential relay was started")
		}
	}
	helper, err := gitIn(context.Background(), f.spec.Dir.Path, "config", "--local", "--get-all", "credential.helper")
	if err != nil || strings.TrimSpace(helper) != "" {
		t.Errorf("credential.helper = %q, %v", helper, err)
	}
	if f.index("rm", "--force", fakeContainer) < 0 {
		t.Error("the container isn't removed")
	}
}

func TestTECH85_ACheckTellsAFailedCommandFromAHostFault(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*dockerFixture)
		code  int
		fault bool
	}{
		{"passed", func(f *dockerFixture) { f.mode("exit 0") }, 0, false},
		{"failed", func(f *dockerFixture) { f.mode("exit 2") }, 2, false},
		{"can't be started", func(f *dockerFixture) { f.mode("exit 127") }, 127, false},
		{"the command's own 125", func(f *dockerFixture) { f.mode("exit 125") }, 125, false},
		{"no tunnel", func(f *dockerFixture) { f.mode("exit 125"); f.file("not-started", "") }, 0, true},
		{"container never ran", func(f *dockerFixture) { f.mode("exit 1"); f.file("state", "created 0") }, 0, true},
		{"daemon died", func(f *dockerFixture) { f.mode("exit 1"); f.file("fail", "inspect --format {{.State.Status}}") }, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := checkFixture(t)
			c.setup(f)
			out, err := f.d.Run(context.Background(), f.spec)
			if (err != nil) != c.fault || (!c.fault && out.ExitCode != c.code) {
				t.Errorf("outcome %+v, %v", out, err)
			}
		})
	}
}

func (f *dockerFixture) file(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.fake, name), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func TestTECH85_ACheckStopsAtItsTimeLimitAndIsRemoved(t *testing.T) {
	f := checkFixture(t)
	f.mode("hang")
	f.spec.TimeLimit = 300 * time.Millisecond
	out, err := f.d.Run(context.Background(), f.spec)
	if err != nil || !out.TimedOut {
		t.Fatalf("outcome %+v, %v", out, err)
	}
	if f.lastIndex("rm", "--force", fakeContainer) < f.index("start", "--attach") {
		t.Error("the container isn't removed after the stop")
	}
}

// TestINT36_ARunsInputFilesAreBesideItsInput: a docker run finds the check's
// log in input.json's directory, read-only.
func TestINT36_ARunsInputFilesAreBesideItsInput(t *testing.T) {
	f := newDockerFixture(t)
	log := filepath.Join(filepath.Dir(f.spec.InputPath), "environment-check.log")
	if err := os.WriteFile(log, []byte("boom\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	f.spec.InputFiles = []string{log}
	p, err := f.d.ioDir(f.spec)
	if err != nil {
		t.Fatal(err)
	}
	defer removeRunDir(p.ioDir)
	got := filepath.Join(filepath.Dir(p.input), "environment-check.log")
	b, err := os.ReadFile(got)
	if err != nil || string(b) != "boom\n" {
		t.Fatalf("log = %q, %v", b, err)
	}
	if fi, _ := os.Stat(got); fi.Mode().Perm() != 0o400 {
		t.Errorf("mode = %v", fi.Mode())
	}
}

func TestINT36_AFailedBuildNamesItsExitCode(t *testing.T) {
	if e := new(ports.EnvironmentError); !errors.As(envErr("x"), &e) || e.ExitCode != contract.NoExitCode {
		t.Errorf("code = %d, want %d when docker build didn't fail", e.ExitCode, contract.NoExitCode)
	}
}
