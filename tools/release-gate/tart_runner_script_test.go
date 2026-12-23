package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scripts/tart-runner.sh (issue #582) runs the owner's Mac CI runners. These
// tests run it with stub tart, launchctl and gh and a temporary HOME. Its whole
// PATH is one directory with the stubs and tartTools, so a missing stub fails
// and never falls through to a real VM, LaunchAgent or GitHub.

const tartScript = "../../scripts/tart-runner.sh"

const (
	focusLabel  = "com.tester.tart-runner.mayusuk-focus"
	focus2Label = "com.tester.tart-runner.slot2-mayusuk-focus"
	loopLabel   = "com.tester.tart-runner.mayusuk-agent-loop"
)

// tartTools are the real programs the script and the stubs may run.
var tartTools = []string{"awk", "basename", "cat", "chmod", "cmp", "cp", "date", "grep", "id",
	"mkdir", "mktemp", "mv", "rm", "sed", "seq", "sort", "touch", "tr", "wc"}

type tartEnv struct {
	t    *testing.T
	home string
	bin  string
	env  []string // added to the script's environment
}

func newTartEnv(t *testing.T) *tartEnv {
	t.Helper()
	e := &tartEnv{t: t, home: t.TempDir(), bin: t.TempDir()}
	for _, tool := range tartTools {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(e.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	// Loaded agents are files in $HOME/loaded; every call is logged. With a
	// number in $HOME/linger, an agent stays loaded for that many prints after
	// its bootout.
	e.stub("launchctl", `echo "launchctl $*" >>"$HOME/calls"
mkdir -p "$HOME/loaded"
case "$1" in
  print)
    if [ -e "$HOME/stopping" ]; then
      n=$(cat "$HOME/linger")
      if [ "$n" -gt 0 ]; then echo $((n-1)) >"$HOME/linger"; else rm "$HOME/stopping" "$HOME/loaded/${2##*/}"; fi
    fi
    [ -e "$HOME/loaded/${2##*/}" ] ;;
  bootstrap) touch "$HOME/loaded/$(basename "$3" .plist)" ;;
  bootout) if [ -e "$HOME/linger" ]; then touch "$HOME/stopping"; else rm "$HOME/loaded/${2##*/}"; fi ;;
esac
`)
	e.stub("tart", `echo "tart $*" >>"$HOME/calls"
if [ "$1" = exec ] && [ -e "$HOME/fail-build" ]; then case "$*" in *actions-runner*) exit 1 ;; esac; fi
if [ "$1" = rename ] && [ -e "$HOME/fail-rename" ]; then exit 1; fi
if [ "$1" = list ]; then printf 'gh-runner-template\nrunner-mayusuk-focus\nrunner-slot2-mayusuk-focus\n'; fi
`)
	e.stub("gh", `echo "gh $*" >>"$HOME/calls"
case "$*" in
  *registration-token*) [ -e "$HOME/token" ] && cat "$HOME/token" ;;
  *releases/latest*) echo v9.9.9 ;;
  *DELETE*) ;;
  *actions/runners*) printf '1 runner-mayusuk-focus-20261221-100000\n2 runner-slot2-mayusuk-focus-20261221-100000\n' ;;
esac
`)
	e.stub("sleep", "")
	return e
}

// stopLoopAtSleep ends the run loop the first time it sleeps: when it gets no
// registration token, or after a job.
func (e *tartEnv) stopLoopAtSleep() { e.stub("sleep", `kill -TERM "$PPID"`+"\n") }

func (e *tartEnv) file(name, content string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.home, name), []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *tartEnv) stub(name, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *tartEnv) try(args ...string) (string, error) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(e.t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, needBash(e.t), append([]string{tartScript}, args...)...)
	cmd.Env = []string{"HOME=" + e.home, "USER=tester", "PATH=" + e.bin, "TART_RUNNER_PATH=" + e.bin}
	cmd.Env = append(cmd.Env, e.env...)
	// Its own process group, so that nothing it starts can outlive the test.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		e.t.Fatalf("tart-runner.sh %v didn't end:\n%s", args, out)
	}
	if cmd.Process != nil {
		for i := 0; syscall.Kill(-cmd.Process.Pid, 0) == nil; i++ {
			if i == 50 {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				e.t.Fatalf("tart-runner.sh %v left processes behind", args)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	return string(out), err
}

func (e *tartEnv) run(args ...string) string {
	e.t.Helper()
	out, err := e.try(args...)
	if err != nil {
		e.t.Fatalf("tart-runner.sh %v: %v\n%s", args, err, out)
	}
	return out
}

// calls returns the stub calls since the last time, and clears them.
func (e *tartEnv) calls() string {
	e.t.Helper()
	path := filepath.Join(e.home, "calls")
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		e.t.Fatal(err)
	}
	_ = os.Remove(path)
	return string(b)
}

func (e *tartEnv) plist(label string) string {
	return filepath.Join(e.home, "Library/LaunchAgents", label+".plist")
}

// labels returns the loaded agents, and checks that they match the plists.
func (e *tartEnv) labels() []string {
	e.t.Helper()
	names := func(glob, ext string) []string {
		paths, err := filepath.Glob(filepath.Join(e.home, glob))
		if err != nil {
			e.t.Fatal(err)
		}
		var out []string
		for _, p := range paths {
			out = append(out, strings.TrimSuffix(filepath.Base(p), ext))
		}
		return out
	}
	loaded, plists := names("loaded/*", ""), names("Library/LaunchAgents/*", ".plist")
	if !slices.Equal(loaded, plists) {
		e.t.Fatalf("loaded agents %v differ from plists %v", loaded, plists)
	}
	return loaded
}

func (e *tartEnv) wantLabels(want ...string) {
	e.t.Helper()
	slices.Sort(want)
	if got := e.labels(); !slices.Equal(got, want) {
		e.t.Fatalf("agents %v, want %v", got, want)
	}
}

func TestI582_InstallDefaultsToTwoFocusLoops(t *testing.T) {
	e := newTartEnv(t)
	e.run("install")
	e.wantLabels(focusLabel, focus2Label)
	for label, want := range map[string][]string{
		focusLabel:  {"<string>mayusuk/Focus</string>", "/mayusuk-focus.log<"},
		focus2Label: {"<string>mayusuk/Focus:2</string>", "/slot2-mayusuk-focus.log<"},
	} {
		b, err := os.ReadFile(e.plist(label))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s has no %q:\n%s", label, w, b)
			}
		}
	}
}

// Adding a second loop must not stop the first, which may be running a job,
// nor write into the script file its bash is still reading.
func TestI582_InstallLeavesALoadedLoopAlone(t *testing.T) {
	e := newTartEnv(t)
	e.run("install", "mayusuk/Focus")
	script := filepath.Join(e.home, "Library/Application Support/tart-runner/tart-runner.sh")
	before, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(script) // keeps the old inode in use, as a running loop does
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	e.calls()

	e.run("install")
	e.wantLabels(focusLabel, focus2Label)
	calls := e.calls()
	if strings.Contains(calls, "bootout") || strings.Contains(calls, "tart ") {
		t.Errorf("install touched a running loop:\n%s", calls)
	}
	if n := strings.Count(calls, "launchctl bootstrap"); n != 1 {
		t.Errorf("%d bootstraps, want only the second loop's:\n%s", n, calls)
	}
	after, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("install wrote into the old script file, want a rename")
	}
	if after.Mode().Perm() != 0o755 {
		t.Errorf("script mode %v, want 0755", after.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(script), ".tart-runner.*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestI582_InstallRefusesToReplaceALoadedLoopWithOtherSettings(t *testing.T) {
	e := newTartEnv(t)
	e.run("install", "mayusuk/Focus")
	if err := os.WriteFile(e.plist(focusLabel), []byte("other settings"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.calls()
	out, err := e.try("install")
	if err == nil || !strings.Contains(out, "tart-runner.sh remove mayusuk/Focus") {
		t.Fatalf("err %v, want a refusal that names remove:\n%s", err, out)
	}
	if calls := e.calls(); strings.Contains(calls, "bootout") || strings.Contains(calls, "bootstrap") {
		t.Errorf("a refused install changed agents:\n%s", calls)
	}
}

func TestI582_InstallCountsEveryLoopAgainstTheVMLimit(t *testing.T) {
	e := newTartEnv(t)
	if out, err := e.try("install", "a/b", "a/b:2", "c/d"); err == nil {
		t.Fatalf("three loops were installed:\n%s", out)
	}
	e.wantLabels()
	// Loops that are already installed count too.
	e.run("install", "mayusuk/agent-loop", "mayusuk/Focus")
	out, err := e.try("install")
	if err == nil || !strings.Contains(out, loopLabel) {
		t.Fatalf("err %v, want a refusal that lists the installed loops:\n%s", err, out)
	}
	e.wantLabels(loopLabel, focusLabel)
	// The same loop spelled twice counts once.
	e.run("install", "mayusuk/Focus", "mayusuk/Focus:1")
	e.wantLabels(loopLabel, focusLabel)
}

func TestI582_InvalidLoopsAreRefused(t *testing.T) {
	e := newTartEnv(t)
	for _, loop := range []string{"focus", "a/b:3", "a/b:", "a/b/c", ""} {
		for _, cmd := range []string{"install", "remove", "run"} {
			if out, err := e.try(cmd, loop); err == nil {
				t.Errorf("%s %q was accepted:\n%s", cmd, loop, out)
			}
		}
	}
	e.wantLabels()
}

func TestI582_RemoveStopsOnlyThatLoop(t *testing.T) {
	e := newTartEnv(t)
	e.run("install", "mayusuk/agent-loop", "mayusuk/Focus")
	e.calls()
	e.run("remove", "mayusuk/agent-loop")
	e.wantLabels(focusLabel)
	calls := e.calls()
	if !strings.Contains(calls, "tart delete runner-mayusuk-agent-loop\n") {
		t.Errorf("the loop's VM wasn't deleted:\n%s", calls)
	}
	if strings.Contains(calls, "focus") {
		t.Errorf("remove touched Focus's loop:\n%s", calls)
	}

	e.run("install")
	e.calls()
	e.run("remove", "mayusuk/Focus:2")
	e.wantLabels(focusLabel)
	if calls := e.calls(); strings.Contains(calls, "runner-mayusuk-focus") {
		t.Errorf("removing slot 2 touched slot 1's VM:\n%s", calls)
	}
	if out, err := e.try("remove", "mayusuk/Focus:2"); err == nil {
		t.Errorf("removing a loop that isn't installed succeeded:\n%s", out)
	}
}

func TestI582_UninstallRemovesEveryLoop(t *testing.T) {
	e := newTartEnv(t)
	e.run("install")
	e.calls()
	e.run("uninstall")
	e.wantLabels()
	calls := e.calls()
	for _, vm := range []string{"runner-mayusuk-focus", "runner-slot2-mayusuk-focus"} {
		if !strings.Contains(calls, "tart delete "+vm+"\n") {
			t.Errorf("VM %s wasn't deleted:\n%s", vm, calls)
		}
	}
	if strings.Contains(calls, "delete gh-runner-template") {
		t.Errorf("uninstall deleted the template:\n%s", calls)
	}
}

// Both loops of a repo see the same runner list; each may deregister only its own.
func TestI582_ALoopTouchesOnlyItsOwnRunnersAndVM(t *testing.T) {
	for _, tc := range []struct{ loop, vm, id, otherVM, otherID string }{
		{"mayusuk/Focus", "runner-mayusuk-focus", "1", "runner-slot2-mayusuk-focus", "2"},
		{"mayusuk/Focus:2", "runner-slot2-mayusuk-focus", "2", "runner-mayusuk-focus", "1"},
	} {
		t.Run(tc.loop, func(t *testing.T) {
			e := newTartEnv(t)
			e.stopLoopAtSleep()
			e.run("run", tc.loop)
			calls := e.calls()
			for _, want := range []string{
				"tart delete " + tc.vm + "\n",
				"DELETE repos/mayusuk/Focus/actions/runners/" + tc.id + "\n",
				"POST repos/mayusuk/Focus/actions/runners/registration-token",
			} {
				if !strings.Contains(calls, want) {
					t.Errorf("no call %q:\n%s", want, calls)
				}
			}
			for _, bad := range []string{
				"tart delete " + tc.otherVM + "\n",
				"actions/runners/" + tc.otherID + "\n",
			} {
				if strings.Contains(calls, bad) {
					t.Errorf("call %q belongs to the other loop:\n%s", bad, calls)
				}
			}
		})
	}
}

func TestI582_StatusListsARepoOnce(t *testing.T) {
	e := newTartEnv(t)
	e.run("install")
	e.calls()
	out := e.run("status")
	calls := e.calls()
	for _, call := range []string{"gh api repos/mayusuk/Focus/actions/runners", "gh variable get MACOS_RUNS_ON -R mayusuk/Focus"} {
		if n := strings.Count(calls, call); n != 1 {
			t.Errorf("%q called %d times, want 1:\n%s", call, n, calls)
		}
	}
	for _, label := range []string{focusLabel, focus2Label} {
		if !strings.Contains(out, label+": ") {
			t.Errorf("status doesn't list %s:\n%s", label, out)
		}
	}
	if strings.Contains(calls, "mayusuk/agent-loop") {
		t.Errorf("status asked about a repo with no loop:\n%s", calls)
	}
}

// The busy check before a remove: an installed loop's repo is listed even if it
// isn't a default.
func TestI582_StatusListsTheRepoOfAnInstalledLoop(t *testing.T) {
	e := newTartEnv(t)
	e.run("install", "mayusuk/agent-loop:2")
	e.calls()
	e.run("status")
	calls := e.calls()
	for _, repo := range []string{"mayusuk/agent-loop", "mayusuk/Focus"} {
		if n := strings.Count(calls, "gh api repos/"+repo+"/actions/runners"); n != 1 {
			t.Errorf("%s asked about %d times, want 1:\n%s", repo, n, calls)
		}
	}
}

// inOrder fails unless each string appears in calls after the one before it.
func inOrder(t *testing.T, calls string, want ...string) {
	t.Helper()
	rest := calls
	for _, w := range want {
		_, after, ok := strings.Cut(rest, w)
		if !ok {
			t.Fatalf("no %q at its place in:\n%s", w, calls)
		}
		rest = after
	}
}

// A loop that is still stopping could start another VM, so its VM is deleted
// only once its agent is gone.
func TestI582_RemoveWaitsForTheAgentToStop(t *testing.T) {
	e := newTartEnv(t)
	e.run("install")
	e.calls()
	e.file("linger", "2")
	e.run("remove", "mayusuk/Focus:2")
	e.wantLabels(focusLabel)
	calls := e.calls()
	printCall := "launchctl print gui/" + strconv.Itoa(os.Getuid()) + "/" + focus2Label + "\n"
	inOrder(t, calls, "launchctl bootout", printCall, printCall, printCall, "tart delete runner-slot2-mayusuk-focus\n")
	if first, _, _ := strings.Cut(calls, "launchctl bootout"); strings.Contains(first, "tart ") {
		t.Errorf("the VM was touched before the bootout:\n%s", calls)
	}
	if n := strings.Count(calls, printCall); n != 3 {
		t.Errorf("%d prints, want 3:\n%s", n, calls)
	}
}

func TestI582_AnAgentThatDoesNotStopKeepsItsPlistAndVM(t *testing.T) {
	for _, args := range [][]string{{"remove", "mayusuk/Focus"}, {"uninstall"}} {
		t.Run(args[0], func(t *testing.T) {
			e := newTartEnv(t)
			e.run("install", "mayusuk/Focus")
			e.calls()
			e.file("linger", "100000")
			out, err := e.try(args...)
			if err == nil || !strings.Contains(out, "is still stopping") {
				t.Fatalf("err %v, want a failure that says it is still stopping:\n%s", err, out)
			}
			e.wantLabels(focusLabel)
			if calls := e.calls(); strings.Contains(calls, "tart ") {
				t.Errorf("a VM was touched:\n%s", calls)
			}
		})
	}
}

// One pass of the loop: a fresh VM, one ephemeral runner for the repo, and the
// VM deleted after the job.
func TestI582_RunLoopTakesOneJobInItsOwnVM(t *testing.T) {
	for loop, vm := range map[string]string{
		"mayusuk/Focus":   "runner-mayusuk-focus",
		"mayusuk/Focus:2": "runner-slot2-mayusuk-focus",
	} {
		t.Run(loop, func(t *testing.T) {
			e := newTartEnv(t)
			e.stopLoopAtSleep()
			e.file("token", "one-time-token")
			e.run("run", loop)
			calls := e.calls()
			inOrder(t, calls,
				"tart clone gh-runner-template "+vm+"\n",
				"tart exec "+vm+" ",
				"./config.sh --unattended --ephemeral --replace --url 'https://github.com/mayusuk/Focus' ",
				"--token 'one-time-token' --name '"+vm+"-",
				"./run.sh",
				"tart stop "+vm+" ",
				"tart delete "+vm+"\n",
			)
			if !strings.Contains(calls, "tart run --no-graphics "+vm+"\n") {
				t.Errorf("the VM wasn't started:\n%s", calls)
			}
			if n := strings.Count(calls, "tart clone"); n != 1 {
				t.Errorf("%d clones, want 1:\n%s", n, calls)
			}
		})
	}
}

// The template check once piped the list into grep -q, which stops reading at
// its match: tart then died of SIGPIPE, and pipefail made that a missing
// template. This list is longer than a pipe holds, so its writer always
// outlives such a reader.
func TestI585_RunFindsTheTemplateInAListLongerThanAPipeHolds(t *testing.T) {
	e := newTartEnv(t)
	e.stopLoopAtSleep()
	e.stub("tart", `if [ "$1" = list ]; then echo gh-runner-template; seq -f 'another-vm-%g' 1 30000; fi`+"\n")
	e.run("run", "mayusuk/Focus")
	if calls := e.calls(); !strings.Contains(calls, "registration-token") {
		t.Errorf("the loop never started:\n%s", calls)
	}
}

func TestI585_RunStopsWithoutATemplate(t *testing.T) {
	for name, tc := range map[string]struct{ template, list string }{
		"not listed":      {"gh-runner-template", "echo gh-runner-template-new"},
		"empty list":      {"gh-runner-template", ""},
		"not a pattern":   {"gh.runner", "echo gh-runner"},
		"not a grep flag": {"-v", "echo gh-runner"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTartEnv(t)
			e.env = []string{"TART_RUNNER_TEMPLATE=" + tc.template}
			e.stopLoopAtSleep()
			e.stub("tart", tc.list+"\n")
			out, err := e.try("run", "mayusuk/Focus")
			if err == nil || !strings.Contains(out, "no template VM "+tc.template+";") {
				t.Fatalf("err %v, want a failure that names the template:\n%s", err, out)
			}
		})
	}
}

// A tart that can't list its VMs says nothing about the template: the log shows
// tart's own error, not the advice to rebuild a template that may be fine.
func TestI585_RunReportsAFailedListAsSuch(t *testing.T) {
	e := newTartEnv(t)
	e.stopLoopAtSleep()
	e.stub("tart", "echo gh-runner-template; echo 'tart: disk is busy' >&2; exit 1\n")
	out, err := e.try("run", "mayusuk/Focus")
	if err == nil || !strings.Contains(out, "tart list failed") || !strings.Contains(out, "tart: disk is busy") {
		t.Fatalf("err %v, want a failure that shows tart's error:\n%s", err, out)
	}
	if strings.Contains(out, "no template VM") || strings.Contains(out, "setup") {
		t.Errorf("a failed list was reported as a missing template:\n%s", out)
	}
	if calls := e.calls(); calls != "" {
		t.Errorf("the loop went on after the failure:\n%s", calls)
	}
}

// On a full disk bash can't make the temporary file a here-string needs, and the
// check once took that for a missing template. Here no process may write to a
// file; the list is longer than a pipe holds because newer bash versions put a
// short here-string in a pipe.
func TestI600_RunFindsTheTemplateWhenNoFileCanBeWritten(t *testing.T) {
	e := newTartEnv(t)
	e.file("no-writes", "trap '' XFSZ\nulimit -f 0\n")
	e.env = []string{"BASH_ENV=" + filepath.Join(e.home, "no-writes")}
	e.stopLoopAtSleep()
	e.stub("tart", `if [ "$1" = list ]; then echo gh-runner-template; seq -f 'another-vm-%g' 1 30000; fi`+"\n")
	out, err := e.try("run", "mayusuk/Focus")
	if err != nil || !strings.Contains(out, "runner loop for mayusuk/Focus ") {
		t.Fatalf("err %v, want the loop to start:\n%s", err, out)
	}
	// Proves that writes were denied.
	if calls := e.calls(); calls != "" {
		t.Errorf("a stub could still write to a file:\n%s", calls)
	}
}

// The loop must then stop at the clone, with tart's own error.
func TestI600_RunReportsTheRealErrorWhenTheCloneFails(t *testing.T) {
	e := newTartEnv(t)
	e.file("token", "one-time-token")
	e.file("no-writes", "trap '' XFSZ\nulimit -f 0\n")
	e.env = []string{"BASH_ENV=" + filepath.Join(e.home, "no-writes")}
	e.stopLoopAtSleep()
	e.stub("tart", `case "$1" in
list) echo gh-runner-template; seq -f 'another-vm-%g' 1 30000 ;;
clone) echo "tart: No space left on device" >&2; exit 1 ;;
esac
`)
	out, err := e.try("run", "mayusuk/Focus")
	if err == nil {
		t.Errorf("run succeeded, want it to stop at the failed clone")
	}
	if !strings.Contains(out, "tart: No space left on device") || strings.Contains(out, "no template VM") {
		t.Errorf("want tart's own error and no missing template:\n%s", out)
	}
}

// A running loop may clone the template at any time during setup.
func TestI582_SetupReplacesTheTemplateOnlyWhenItIsBuilt(t *testing.T) {
	const swap = "tart delete gh-runner-template\n"
	e := newTartEnv(t)
	e.run("setup")
	calls := e.calls()
	inOrder(t, calls,
		"tart clone ghcr.io/cirruslabs/macos-tahoe-base:latest gh-runner-template-new\n",
		"brew install tmux",
		"tart stop gh-runner-template-new --timeout 60\n",
		swap,
		"tart rename gh-runner-template-new gh-runner-template\n",
	)
	if n := strings.Count(calls, swap); n != 1 {
		t.Errorf("the template was deleted %d times, want once, at the end:\n%s", n, calls)
	}

	e.file("fail-build", "")
	if out, err := e.try("setup"); err == nil {
		t.Fatalf("a failed build succeeded:\n%s", out)
	}
	calls = e.calls()
	inOrder(t, calls, "brew install tmux", "tart delete gh-runner-template-new\n")
	if strings.Contains(calls, swap) || strings.Contains(calls, "tart rename") {
		t.Errorf("a failed build replaced the template:\n%s", calls)
	}
}

// Once the old template is gone, the finished build may be the only one left.
func TestI582_AFailedSwapKeepsTheFinishedTemplate(t *testing.T) {
	e := newTartEnv(t)
	e.file("fail-rename", "")
	if out, err := e.try("setup"); err == nil {
		t.Fatalf("a failed rename succeeded:\n%s", out)
	}
	calls := e.calls()
	_, after, ok := strings.Cut(calls, "tart rename gh-runner-template-new gh-runner-template\n")
	if !ok {
		t.Fatalf("setup never swapped the template:\n%s", calls)
	}
	if strings.Contains(after, "tart delete") {
		t.Errorf("the finished build was deleted after a failed swap:\n%s", calls)
	}
}

// Without a stub the script must fail, not reach the real program.
func TestI582_AMissingStubNeverReachesTheRealProgram(t *testing.T) {
	for _, name := range []string{"tart", "launchctl", "gh"} {
		e := newTartEnv(t)
		if err := os.Remove(filepath.Join(e.bin, name)); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(needBash(t), "-c", `eval "$(grep '^export PATH=' "$1")"; command -v "$2"`, "path", tartScript, name)
		cmd.Env = []string{"PATH=" + e.bin, "TART_RUNNER_PATH=" + e.bin}
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("without its stub, %s resolves to %s", name, out)
		}
	}
}
