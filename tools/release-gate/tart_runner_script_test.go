package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scripts/tart-runner.sh (issue #582) runs the owner's Mac CI runners. These
// tests run it with stub tart, launchctl and gh first on PATH and a temporary
// HOME, so they never reach a real VM, LaunchAgent or GitHub.

const tartScript = "../../scripts/tart-runner.sh"

const (
	focusLabel  = "com.tester.tart-runner.mayusuk-focus"
	focus2Label = "com.tester.tart-runner.slot2-mayusuk-focus"
	loopLabel   = "com.tester.tart-runner.mayusuk-agent-loop"
)

type tartEnv struct {
	t    *testing.T
	home string
	bin  string
}

func newTartEnv(t *testing.T) *tartEnv {
	t.Helper()
	e := &tartEnv{t: t, home: t.TempDir(), bin: t.TempDir()}
	// Loaded agents are files in $HOME/loaded; every call is logged.
	e.stub("launchctl", `echo "launchctl $*" >>"$HOME/calls"
mkdir -p "$HOME/loaded"
case "$1" in
  print) [ -e "$HOME/loaded/${2##*/}" ] ;;
  bootstrap) touch "$HOME/loaded/$(basename "$3" .plist)" ;;
  bootout) rm "$HOME/loaded/${2##*/}" ;;
esac
`)
	e.stub("tart", `echo "tart $*" >>"$HOME/calls"
if [ "$1" = list ]; then printf 'gh-runner-template\nrunner-mayusuk-focus\nrunner-slot2-mayusuk-focus\n'; fi
`)
	e.stub("gh", `echo "gh $*" >>"$HOME/calls"
case "$*" in
  *registration-token*) exit 1 ;;
  *DELETE*) ;;
  *actions/runners*) printf '1 runner-mayusuk-focus-20261221-100000\n2 runner-slot2-mayusuk-focus-20261221-100000\n' ;;
esac
`)
	// The run loop sleeps when it gets no registration token: stop it there.
	e.stub("sleep", `kill -TERM "$PPID"
`)
	return e
}

func (e *tartEnv) stub(name, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *tartEnv) try(args ...string) (string, error) {
	e.t.Helper()
	cmd := exec.Command(needBash(e.t), append([]string{tartScript}, args...)...)
	cmd.Env = []string{"HOME=" + e.home, "USER=tester", "PATH=" + e.bin + ":" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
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
}
