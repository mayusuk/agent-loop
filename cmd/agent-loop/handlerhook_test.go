package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeHook makes the starter handler on PATH a fake whose `init --check`
// exits check (printing "needs the widget cache") and whose `init` exits
// 0. Each call appends its arguments to the returned log; the check also
// writes its environment and working directory beside it.
func fakeHook(t *testing.T, e *initEnv, check int) (log, envFile string) {
	t.Helper()
	log, envFile = filepath.Join(e.dir, "hook.log"), filepath.Join(e.dir, "hook.env")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> '" + log + "'\n" +
		"if [ \"$1 $2\" = 'init --check' ]; then env > '" + envFile + "'; pwd >> '" + envFile + "'; echo 'needs the widget cache'; exit " + strconv.Itoa(check) + "; fi\n" +
		"exit 0\n"
	writeHandler(t, e, script)
	_ = os.Remove(log)
	return log, envFile
}

func writeHandler(t *testing.T, e *initEnv, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, "bin", "agent-loop-claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func hookCalls(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// setUp runs init --yes once with a handler that needs no setup, so later
// runs have nothing else to ask.
func setUp(t *testing.T, e *initEnv) {
	t.Helper()
	writeHandler(t, e, "#!/bin/sh\nexit 64\n")
	if code, out, errOut := e.run(t, "", "--yes"); code != 0 {
		t.Fatalf("init: code %d\n%s\n%s", code, out, errOut)
	}
}

// TestFR1AC5_HookCheckOncePerProgramAndSetupWithYes: the three stages
// share one program, so its check runs once; a check that exits 1 shows
// its output and, with --yes, init runs the setup.
func TestFR1AC5_HookCheckOncePerProgramAndSetupWithYes(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	log, _ := fakeHook(t, e, 1)
	code, out, errOut := e.run(t, "", "--yes")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
	if got := hookCalls(t, log); !slices.Equal(got, []string{"init --check", "init"}) {
		t.Errorf("hook calls %q", got)
	}
	for _, s := range []string{"agent-loop-claude: the repository needs setup (init --check exited 1)", "needs the widget cache", "+ run agent-loop-claude init in " + e.repo} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in\n%s", s, out)
		}
	}
}

// TestFR1AC5_HookSetupOnlyAfterOwnerAgrees: without --yes, a declined
// setup isn't run and counts as a skipped step; "y" runs it.
func TestFR1AC5_HookSetupOnlyAfterOwnerAgrees(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	log, _ := fakeHook(t, e, 1)
	code, out, _ := e.run(t, "n\n")
	if code != 1 || !strings.Contains(out, "Run it? [y/N]") || !strings.Contains(out, "0 step(s) failed and 1 were skipped") {
		t.Errorf("declined: code %d\n%s", code, out)
	}
	if got := hookCalls(t, log); !slices.Equal(got, []string{"init --check"}) {
		t.Errorf("declined: hook calls %q", got)
	}
	_ = os.Remove(log)
	if code, out, _ = e.run(t, "y\n"); code != 0 {
		t.Errorf("agreed: code %d\n%s", code, out)
	}
	if got := hookCalls(t, log); !slices.Equal(got, []string{"init --check", "init"}) {
		t.Errorf("agreed: hook calls %q", got)
	}
}

// TestFR1AC5_HookFailedSetupCountsAsFailedStep: a setup that exits
// non-zero is reported and init exits 1.
func TestFR1AC5_HookFailedSetupCountsAsFailedStep(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	writeHandler(t, e, "#!/bin/sh\n[ \"$2\" = --check ] && exit 3\nexit 5\n")
	code, out, _ := e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init exited 5") || !strings.Contains(out, "1 step(s) failed") {
		t.Errorf("code %d\n%s", code, out)
	}
}

// TestFR1AC5_HookCheckDriftAndNoSetup: --check runs only the check form; a
// failing check is drift (exit 1), 64 is "no setup" and 0 is ready, neither
// of them drift.
func TestFR1AC5_HookCheckDriftAndNoSetup(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	for _, tc := range []struct {
		check, code int
		want        string
	}{
		{1, 1, "1 change(s) to make"},
		{64, 0, "agent-loop-claude: no setup"},
		{0, 0, "agent-loop-claude: the repository is ready"},
	} {
		log, _ := fakeHook(t, e, tc.check)
		code, out, _ := e.run(t, "", "--check")
		if code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("check exit %d: code %d, want %d and %q\n%s", tc.check, code, tc.code, tc.want, out)
		}
		if tc.check != 1 && !strings.Contains(out, "nothing to change") {
			t.Errorf("check exit %d counted as drift:\n%s", tc.check, out)
		}
		if got := hookCalls(t, log); !slices.Equal(got, []string{"init --check"}) {
			t.Errorf("check exit %d: hook calls %q", tc.check, got)
		}
	}
}

// TestNFR4_HookEnvironmentHasNoAgentLoopSecrets: the hook gets the
// owner's environment without agent-loop's secrets (AGENT_LOOP_SECRET_*)
// or the stage-contract variables, keeps agent-loop's non-secret settings
// and the owner's own GH_TOKEN (plan D12, work plan D1), and runs in the
// repository's root.
func TestNFR4_HookEnvironmentHasNoAgentLoopSecrets(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	_, envFile := fakeHook(t, e, 0)
	t.Setenv("AGENT_LOOP_SECRET_SLACK_WEBHOOK", "webhook-value")
	t.Setenv("AGENT_LOOP_INPUT", "/tmp/input.json")
	t.Setenv("AGENT_LOOP_CLAUDE_SETTINGS", "/tmp/settings.json")
	t.Setenv("AGENT_LOOP_CLAUDE_BIN", "/opt/claude/bin/claude")
	t.Setenv("GH_TOKEN", ownerSecret)
	t.Setenv("OWNER_OWN_VAR", "kept")
	if code, out, _ := e.run(t, "", "--yes"); code != 0 {
		t.Fatalf("code %d\n%s", code, out)
	}
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	env := string(data)
	repo, err := filepath.EvalSymlinks(e.repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"AGENT_LOOP_SECRET_", "webhook-value", "AGENT_LOOP_INPUT", "AGENT_LOOP_CLAUDE_SETTINGS"} {
		if strings.Contains(env, bad) {
			t.Errorf("hook environment holds %q:\n%s", bad, env)
		}
	}
	for _, s := range []string{"\nOWNER_OWN_VAR=kept\n", "\nAGENT_LOOP_CLAUDE_BIN=/opt/claude/bin/claude\n", "\nGH_TOKEN=" + ownerSecret + "\n", "\n" + repo + "\n"} {
		if !strings.Contains("\n"+env, s) {
			t.Errorf("hook environment lacks %q:\n%s", s, env)
		}
	}
}

// TestFR1AC5_HookTimeLimitStopsProcessGroup: a check that runs past the
// time limit is stopped with its process group, reported, and init goes
// on to the next step.
func TestFR1AC5_HookTimeLimitStopsProcessGroup(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	old, oldGrace := hookTimeout, hookGrace
	t.Cleanup(func() { hookTimeout, hookGrace = old, oldGrace })
	hookTimeout, hookGrace = 300*time.Millisecond, 200*time.Millisecond
	pidFile := filepath.Join(e.dir, "child.pid")
	writeHandler(t, e, "#!/bin/sh\nsleep 30 &\necho $! > '"+pidFile+"'\nwait\n")
	code, out, _ := e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init --check ran past 300ms and was stopped") {
		t.Errorf("code %d\n%s", code, out)
	}
	if i, j := strings.Index(out, "was stopped"), strings.Index(out, "7. Gates"); j < i {
		t.Errorf("init didn't go on to step 7:\n%s", out)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the hook's child %d outlived the time limit", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestFR1AC5_HookMissingProgramIsReported: a program that can't start is
// a warning and, with --check, drift.
func TestFR1AC5_HookMissingProgramIsReported(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	if err := os.Remove(filepath.Join(e.dir, "bin", "agent-loop-claude")); err != nil {
		t.Fatal(err)
	}
	code, out, _ := e.run(t, "", "--check")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init --check couldn't run") {
		t.Errorf("code %d\n%s", code, out)
	}
}

// TestFR1AC5_HandlerProgramsDistinctInStageOrder: each program once, in
// the order implement, review, address, then the other stages by name.
func TestFR1AC5_HandlerProgramsDistinctInStageOrder(t *testing.T) {
	got := handlerPrograms(map[string][]string{
		"address":   {"b", "address"},
		"review":    {"b", "review"},
		"implement": {"a", "implement"},
		"mint":      {"c", "mint"},
		"merge":     nil,
	})
	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("programs %q", got)
	}
}

// TestNFR4_HookEnvDropsSecrets: hookEnv drops the env-file secrets and
// the stage-contract variables, and keeps the rest, including non-secret
// AGENT_LOOP_* settings and GH_TOKEN.
func TestNFR4_HookEnvDropsSecrets(t *testing.T) {
	got := hookEnv([]string{
		"PATH=/bin", "AGENT_LOOP_SECRET_X=1", "AGENT_LOOP_RESULT=/r", "AGENT_LOOP_INPUT=/i",
		"AGENT_LOOP_OUT=/o", "AGENT_LOOP_CONTRACT=1.0", "AGENT_LOOP_CLAUDE_SETTINGS=/s",
		"AGENT_LOOP_CLAUDE_BIN=/c", "GH_TOKEN=tok", "EMPTY=",
	})
	if want := []string{"PATH=/bin", "AGENT_LOOP_CLAUDE_BIN=/c", "GH_TOKEN=tok", "EMPTY="}; !slices.Equal(got, want) {
		t.Errorf("env %q, want %q", got, want)
	}
}
