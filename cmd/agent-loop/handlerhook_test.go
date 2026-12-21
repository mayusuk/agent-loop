package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

// hookCalls returns the setup hook's calls in log. Step 8's argument
// checks (check-args, through project validate) are left out; argsCalls
// returns them.
func hookCalls(t *testing.T, log string) []string {
	t.Helper()
	var out []string
	for _, c := range allCalls(t, log) {
		if !strings.HasPrefix(c, "check-args ") {
			out = append(out, c)
		}
	}
	return out
}

// argsCalls returns the argument checks' calls in log.
func argsCalls(t *testing.T, log string) []string {
	t.Helper()
	var out []string
	for _, c := range allCalls(t, log) {
		if strings.HasPrefix(c, "check-args ") {
			out = append(out, c)
		}
	}
	return out
}

func allCalls(t *testing.T, log string) []string {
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
	// Step 8 checks stage arguments through project validate, and these
	// stages pass none after the stage (INTEGRATION-SPEC §3.5, work plan
	// #479 D9).
	if got := argsCalls(t, log); len(got) != 0 {
		t.Errorf("argument checks %q, want none", got)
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
	shortHookLimits(t, 300*time.Millisecond, 200*time.Millisecond)
	pidFile := filepath.Join(e.dir, "child.pid")
	writeHandler(t, e, "#!/bin/sh\nsleep 30 &\necho $! > '"+pidFile+"'\nwait\n")
	code, out, _ := e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init --check ran past 300ms and was stopped") {
		t.Errorf("code %d\n%s", code, out)
	}
	if i, j := strings.Index(out, "was stopped"), strings.Index(out, "7. Gates"); j < i {
		t.Errorf("init didn't go on to step 7:\n%s", out)
	}
	waitGone(t, readPid(t, pidFile), 5*time.Second)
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

// TestFR1AC5_HookMissingProgramIgnoresInstalledHandler: init's tests run
// with a PATH of their own bin and the system directories only, so an
// agent-loop-claude the developer installed (for example in
// /opt/homebrew/bin) can't stand in for the fake a test removed (#470).
func TestFR1AC5_HookMissingProgramIgnoresInstalledHandler(t *testing.T) {
	installed := t.TempDir()
	if err := os.WriteFile(filepath.Join(installed, "agent-loop-claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", installed+string(os.PathListSeparator)+os.Getenv("PATH"))
	e := newInitEnv(t)
	if err := os.Remove(filepath.Join(e.dir, "bin", "agent-loop-claude")); err != nil {
		t.Fatal(err)
	}
	if p, err := exec.LookPath("agent-loop-claude"); err == nil {
		t.Fatalf("agent-loop-claude still found at %s after the test removed its fake", p)
	}
	for _, tool := range []string{"sh", "env", "rm", "sleep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Errorf("the hook scripts need %s on the test PATH: %v", tool, err)
		}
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
		"AGENT_LOOP_SANDBOX=docker", "AGENT_LOOP_CLAUDE_BIN=/c", "GH_TOKEN=tok", "EMPTY=",
	})
	if want := []string{"PATH=/bin", "AGENT_LOOP_CLAUDE_BIN=/c", "GH_TOKEN=tok", "EMPTY="}; !slices.Equal(got, want) {
		t.Errorf("env %q, want %q", got, want)
	}
}

// TestFR1AC5_HookReadyOrNoSetupSkipsSetup: without --check, a check that
// exits 0 (ready) or 64 (no setup) neither asks "Run it?" nor runs
// `<program> init`, with or without --yes.
func TestFR1AC5_HookReadyOrNoSetupSkipsSetup(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	for _, check := range []int{0, 64} {
		for _, args := range [][]string{nil, {"--yes"}} {
			log, _ := fakeHook(t, e, check)
			code, out, errOut := e.run(t, "", args...)
			if code != 0 || errOut != "" {
				t.Errorf("check exit %d %q: code %d\n%s\n%s", check, args, code, out, errOut)
			}
			for _, bad := range []string{"Run it?", "+ run agent-loop-claude init", "needs setup"} {
				if strings.Contains(out, bad) {
					t.Errorf("check exit %d %q: output holds %q:\n%s", check, args, bad, out)
				}
			}
			if got := hookCalls(t, log); !slices.Equal(got, []string{"init --check"}) {
				t.Errorf("check exit %d %q: hook calls %q", check, args, got)
			}
		}
	}
}

// shortHookLimits sets a short time limit and grace period for the test.
func shortHookLimits(t *testing.T, limit, grace time.Duration) {
	t.Helper()
	old, oldGrace := hookTimeout, hookGrace
	t.Cleanup(func() { hookTimeout, hookGrace = old, oldGrace })
	hookTimeout, hookGrace = limit, grace
}

// waitGone waits until pid has ended.
func waitGone(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the hook's child %d outlived the time limit", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestFR1AC5_HookSigkillAfterGrace: a hook whose group ignores SIGTERM is
// sent SIGKILL once the grace period after the time limit ends (work plan
// D5), and init goes on to step 7.
func TestFR1AC5_HookSigkillAfterGrace(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	shortHookLimits(t, 300*time.Millisecond, 700*time.Millisecond)
	pidFile := filepath.Join(e.dir, "child.pid")
	writeHandler(t, e, "#!/bin/sh\ntrap '' TERM\nsleep 30 &\necho $! > '"+pidFile+"'\nwait\nwait\n")
	start := time.Now()
	code, out, _ := e.run(t, "", "--yes")
	took := time.Since(start)
	if code != 1 || !strings.Contains(out, "agent-loop-claude init --check ran past 300ms and was stopped") {
		t.Errorf("code %d\n%s", code, out)
	}
	if i, j := strings.Index(out, "was stopped"), strings.Index(out, "7. Gates"); j < i {
		t.Errorf("init didn't go on to step 7:\n%s", out)
	}
	if took < time.Second || took > 10*time.Second {
		t.Errorf("init took %s: want the time limit plus the grace period, then SIGKILL", took)
	}
	waitGone(t, readPid(t, pidFile), 5*time.Second)
}

// TestFR1AC5_HookSetupTimeLimitAndStartFailure: `<program> init` that runs
// past the time limit is stopped and counts as a failed step, and so does
// one that can't be started.
func TestFR1AC5_HookSetupTimeLimitAndStartFailure(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	shortHookLimits(t, 300*time.Millisecond, 200*time.Millisecond)
	writeHandler(t, e, "#!/bin/sh\n[ \"$2\" = --check ] && exit 1\nexec sleep 30\n")
	code, out, _ := e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init ran past 300ms and was stopped") || !strings.Contains(out, "1 step(s) failed") {
		t.Errorf("timed out: code %d\n%s", code, out)
	}
	// The check removes the program, so the setup can't start.
	writeHandler(t, e, "#!/bin/sh\nrm -f \"$0\"\nexit 1\n")
	code, out, _ = e.run(t, "", "--yes")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init couldn't run") || !strings.Contains(out, "1 step(s) failed") {
		t.Errorf("can't start: code %d\n%s", code, out)
	}
}

// TestFR1AC5_HookCheckTimeoutIsDrift: with --check, a check that runs past
// the time limit is stopped, reported and counted as drift (work plan D4).
func TestFR1AC5_HookCheckTimeoutIsDrift(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	shortHookLimits(t, 300*time.Millisecond, 200*time.Millisecond)
	writeHandler(t, e, "#!/bin/sh\nexec sleep 30\n")
	code, out, _ := e.run(t, "", "--check")
	if code != 1 || !strings.Contains(out, "agent-loop-claude init --check ran past 300ms and was stopped") || !strings.Contains(out, "1 change(s) to make") {
		t.Errorf("code %d\n%s", code, out)
	}
}

// ptyHelperEnv makes the test binary run as the helper of
// TestFR1AC5_HookTerminalHandOver: a session leader on a terminal that
// runs the hook interactively.
const ptyHelperEnv = "AGENT_LOOP_TEST_PTY_HELPER"

// TestFR1AC5_HookTerminalHandOver: when init's stdin is a terminal, the
// interactive hook gets the terminal for its run: it reads the owner's
// answer from it, it starts with SIGTTOU at its default disposition, and
// init's group is the terminal's foreground group again after the run
// (work plan D6).
func TestFR1AC5_HookTerminalHandOver(t *testing.T) {
	if dir := os.Getenv(ptyHelperEnv); dir != "" {
		ptyHelper(dir)
		return
	}
	dir := t.TempDir()
	hook := filepath.Join(dir, "hook")
	// The hook is a Python script: Python reports the disposition SIGTTOU
	// had when it started, and a shell in between may reset it.
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3 for the hook")
	}
	script := "#!" + python + "\n" +
		"import os, signal, sys\n" +
		"d = sys.argv[1]\n" +
		"open(os.path.join(d, 'ign'), 'w').write(str(signal.getsignal(signal.SIGTTOU) == signal.SIG_IGN))\n" +
		"open(os.path.join(d, 'fg'), 'w').write(str(os.tcgetpgrp(0) == os.getpgrp()))\n" +
		"sys.stdout.write('answer? '); sys.stdout.flush()\n" +
		"open(os.path.join(d, 'got'), 'w').write(sys.stdin.readline())\n"
	if err := os.WriteFile(hook, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	master, slaveName, err := openPTY()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	slave, err := os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestFR1AC5_HookTerminalHandOver$")
	cmd.Env = append(os.Environ(), ptyHelperEnv+"="+dir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	var screen bytes.Buffer
	drained := make(chan struct{})
	go func() { _, _ = io.Copy(&screen, master); close(drained) }()
	if _, err := master.Write([]byte("yes please\n")); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err = <-waited:
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the helper hung; terminal:\n%s", screen.String())
	}
	master.Close()
	<-drained
	if err != nil {
		t.Fatalf("helper: %v; terminal:\n%s", err, screen.String())
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v; terminal:\n%s", name, err, screen.String())
		}
		return strings.TrimSpace(string(data))
	}
	if got := read("got"); got != "yes please" {
		t.Errorf("the hook read %q from the terminal", got)
	}
	if read("fg") != "True" {
		t.Errorf("the hook's group wasn't the terminal's foreground group")
	}
	if read("ign") != "False" {
		t.Errorf("the hook started with SIGTTOU ignored")
	}
	if got := read("helper"); got != "hook exit 0, foreground restored" {
		t.Errorf("helper: %s", got)
	}
}

// ptyHelper runs the hook in dir on the terminal that is its stdin and
// writes how it ended, and whether its group got the terminal back, to
// dir/helper.
func ptyHelper(dir string) {
	res, err := runHook(context.Background(), filepath.Join(dir, "hook"), []string{dir}, dir, os.Environ(), true, os.Stdin, os.Stdout)
	msg := fmt.Sprintf("hook exit %d", res.code)
	if err != nil {
		msg = "runHook: " + err.Error()
	}
	if pg, err := unix.IoctlGetInt(0, unix.TIOCGPGRP); err != nil || pg != syscall.Getpgrp() {
		msg += fmt.Sprintf(", foreground group %d (%v), want %d", pg, err, syscall.Getpgrp())
	} else {
		msg += ", foreground restored"
	}
	_ = os.WriteFile(filepath.Join(dir, "helper"), []byte(msg+"\n"), 0o600)
	os.Exit(0)
}

// TestFR1AC5_HookStoppedWhenInitIsCancelled: when init's context ends,
// the hook's process group is stopped and runHook returns the context's
// error.
func TestFR1AC5_HookStoppedWhenInitIsCancelled(t *testing.T) {
	shortHookLimits(t, time.Minute, 200*time.Millisecond)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	res, err := runHook(ctx, "/bin/sh", []string{"-c", "sleep 30 & echo $! > '" + pidFile + "'; wait"}, dir, os.Environ(), false, nil, nil)
	if err != context.Canceled || res.timedOut || res.code != -1 {
		t.Errorf("res %+v, err %v", res, err)
	}
	waitGone(t, readPid(t, pidFile), 5*time.Second)
}

// TestFR1AC5_HookExitCodeWhenOutputOutlivesIt: a check that exits 0 while
// a child it left behind still holds its output reads as exit 0 (ready)
// once the grace period ends, not as a failure.
func TestFR1AC5_HookExitCodeWhenOutputOutlivesIt(t *testing.T) {
	shortHookLimits(t, time.Minute, 200*time.Millisecond)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	res, err := runHook(context.Background(), "/bin/sh", []string{"-c", "echo partial; sleep 30 & echo $! > '" + pidFile + "'; exit 0"}, dir, os.Environ(), false, nil, nil)
	t.Cleanup(func() { _ = syscall.Kill(readPid(t, pidFile), syscall.SIGKILL) })
	if err != nil || res.timedOut || res.code != 0 || !strings.Contains(res.output, "partial") {
		t.Errorf("res %+v, err %v", res, err)
	}
}

// TestI3_5_InitChecksStageArgs: init's step 8 runs project validate, which
// checks a stage whose command passes arguments after the stage, and
// reports a refusal (INTEGRATION-SPEC §3.5, work plan #479 D9).
func TestI3_5_InitChecksStageArgs(t *testing.T) {
	e := newInitEnv(t)
	setUp(t, e)
	path := filepath.Join(e.repo, ".agent-loop.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const from = `["agent-loop-claude", "implement"]`
	if !strings.Contains(string(data), from) {
		t.Fatalf("the profile has no %s:\n%s", from, data)
	}
	prof := strings.Replace(string(data), from, `["agent-loop-claude", "implement", "--", "--settings", "x"]`, 1)
	if err := os.WriteFile(path, []byte(prof), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(e.dir, "hook.log")
	writeHandler(t, e, "#!/bin/sh\necho \"$*\" >> '"+log+"'\n[ \"$1\" = check-args ] && { echo 'claude flag \"--settings\" is not allowed' >&2; exit 1; }\nexit 64\n")
	_, out, _ := e.run(t, "", "--check")
	if got := argsCalls(t, log); !slices.Equal(got, []string{"check-args implement -- --settings x"}) {
		t.Errorf("argument checks %q", got)
	}
	if !strings.Contains(out, "error   stage_args_refused: stages.implement.command: agent-loop-claude check-args refused the arguments (exit 1):\n        claude flag \"--settings\" is not allowed") {
		t.Errorf("init doesn't report the refusal:\n%s", out)
	}
}

// TestFR1AC5_HookCheckOutputKeepsWriteOrder: the check form captures
// stdout and stderr through one pipe, so init --check shows the hook's
// output in the order it was written, every time (review R1 on #549).
func TestFR1AC5_HookCheckOutputKeepsWriteOrder(t *testing.T) {
	dir := t.TempDir()
	script := `for i in 1 2 3 4 5 6 7 8 9 10; do echo "out $i"; echo "err $i" >&2; done`
	var want strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&want, "out %d\nerr %d\n", i, i)
	}
	for range 20 {
		res, err := runHook(context.Background(), "/bin/sh", []string{"-c", script}, dir, os.Environ(), false, nil, nil)
		if err != nil || res.code != 0 || res.output != want.String() {
			t.Fatalf("res %+v, err %v; want output %q", res, err, want.String())
		}
	}
}

// TestI3_5_HookCheckStderrDropsStdout: the check-args form captures only
// stderr; stdout goes to the null device (work plan #479 D7).
func TestI3_5_HookCheckStderrDropsStdout(t *testing.T) {
	dir := t.TempDir()
	res, err := runHookForm(context.Background(), "/bin/sh", []string{"-c", "echo chatter; echo reason >&2; exit 3"}, dir, os.Environ(), hookCheckStderr, nil, nil)
	if err != nil || res.code != 3 || res.output != "reason\n" {
		t.Errorf("res %+v, err %v; want code 3 and output %q", res, err, "reason\n")
	}
}
