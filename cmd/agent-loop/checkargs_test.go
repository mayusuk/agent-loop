package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// argsHandler puts an agent-loop-claude on tp's PATH that appends each
// call's arguments, working directory and AGENT_LOOP_SECRET_ variables to
// the returned log, then runs body.
func argsHandler(t *testing.T, tp *testProject, body string) (log string) {
	t.Helper()
	log = filepath.Join(tp.dir, "args.log")
	script := "#!/bin/sh\n" +
		"echo \"$*|$(pwd)|$(env | grep -c AGENT_LOOP_SECRET_)\" >> '" + log + "'\n" + body
	if err := os.WriteFile(filepath.Join(tp.dir, "bin", "agent-loop-claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return log
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// withFlags gives the clean profile's implement stage agent flags.
func withFlags(prof string) string {
	return strings.Replace(prof, `command  = ["agent-loop-claude", "implement"]`,
		`command  = ["agent-loop-claude", "implement", "--skill", "work-issue", "--", "--model", "opus"]`, 1)
}

// TestI3_5_ValidateRunsCheckArgs: project validate runs `<program>
// check-args <stage> <command after command[1]>` for each stage whose
// command is `<program> <stage> <args...>`, in the repository, without
// agent-loop's secrets; exit 0 and 64 are no problem (INTEGRATION-SPEC
// §3.5, work plan #479 D5, D9).
func TestI3_5_ValidateRunsCheckArgs(t *testing.T) {
	prof := strings.Replace(withFlags(cleanProfile), `command  = ["agent-loop-claude", "review"]`,
		`command  = ["agent-loop-claude", "review", "--deadline-margin", "1m"]`, 1)
	for _, exit := range []string{"0", "64"} {
		tp := newTestProject(t, prof)
		log := argsHandler(t, tp, "exit "+exit+"\n")
		t.Setenv("AGENT_LOOP_SECRET_WEBHOOK", "hook-secret")
		code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
		if code != 0 || !strings.Contains(out, "widgets: 0 error(s), 0 warning(s)") {
			t.Errorf("exit %s: code %d\n%s", exit, code, out)
		}
		repo, err := filepath.EvalSymlinks(filepath.Join(tp.dir, "repo"))
		if err != nil {
			t.Fatal(err)
		}
		// address has no arguments after its stage, so it isn't checked.
		want := []string{
			"check-args implement --skill work-issue -- --model opus|" + repo + "|0",
			"check-args review --deadline-margin 1m|" + repo + "|0",
		}
		if got := readLines(t, log); !slices.Equal(got, want) {
			t.Errorf("exit %s: calls\n%q\nwant\n%q", exit, got, want)
		}
	}
}

// TestI3_5_ValidateChecksOnlyExtraArgs: only a command of the form
// `<program> <stage> <args...>` is checked. A command with nothing after
// the stage, one whose command[1] isn't the stage (a script, sh -c), and a
// program alone aren't, even when the program would refuse (owner ruling
// on work plan #479 D9).
func TestI3_5_ValidateChecksOnlyExtraArgs(t *testing.T) {
	for _, c := range []struct {
		command string
		checked bool
	}{
		{`["agent-loop-claude", "implement"]`, false},
		{`["agent-loop-claude"]`, false},
		{`["agent-loop-claude", "-c", "true"]`, false},
		{`["agent-loop-claude", "handler.py", "implement"]`, false},
		{`["agent-loop-claude", "review", "implement"]`, false},
		{`["agent-loop-claude", "implement", "--"]`, true},
		{`["agent-loop-claude", "implement", "--model", "opus"]`, true},
	} {
		prof := strings.Replace(cleanProfile, `command  = ["agent-loop-claude", "implement"]`, "command  = "+c.command, 1)
		tp := newTestProject(t, prof)
		log := argsHandler(t, tp, "echo 'refused' >&2\nexit 1\n")
		code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
		calls := readLines(t, log)
		if c.checked {
			if code != 1 || len(calls) != 1 || !strings.HasPrefix(calls[0], "check-args implement ") ||
				!strings.Contains(out, "error   stage_args_refused: stages.implement.command: agent-loop-claude check-args refused the arguments (exit 1):\n        refused") {
				t.Errorf("%s: code %d, calls %q\n%s", c.command, code, calls, out)
			}
		} else if code != 0 || len(calls) != 0 || strings.Contains(out, "stage_args_") {
			t.Errorf("%s was checked: code %d, calls %q\n%s", c.command, code, calls, out)
		}
	}
}

// TestI3_5_ValidateReportsRefusedArgs: any other exit is the error
// stage_args_refused on the stage's command, with the hook's stderr,
// redacted and indented, and its stdout left out (INTEGRATION-SPEC §3.5,
// work plan #479 D7).
func TestI3_5_ValidateReportsRefusedArgs(t *testing.T) {
	tp := newTestProject(t, withFlags(cleanProfile))
	token := "ghp_" + strings.Repeat("a", 36)
	argsHandler(t, tp, "case \"$2\" in implement)\n"+
		"  echo 'stdout chatter'\n"+
		"  echo 'claude flag \"--settings\" isn'\"'\"'t allowed' >&2\n"+
		"  echo '  token "+token+"' >&2\n"+
		"  exit 1;;\nesac\nexit 0\n")
	code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	want := "error   stage_args_refused: stages.implement.command: agent-loop-claude check-args refused the arguments (exit 1):\n" +
		"        claude flag \"--settings\" isn't allowed\n" +
		"          token "
	if code != 1 || !strings.Contains(out, want) || !strings.Contains(out, "widgets: 1 error(s), 0 warning(s)") {
		t.Errorf("code %d\n%s\nwant %q", code, out, want)
	}
	if strings.Contains(out, token) || strings.Contains(out, "stdout chatter") {
		t.Errorf("the report holds the token or the hook's stdout:\n%s", out)
	}
	if !strings.Contains(out, "        fix: fix the stage's command") {
		t.Errorf("no fix line:\n%s", out)
	}
}

// TestI3_5_ValidateSkipsDockerAndMissingPrograms: a docker stage's program
// is in its image, and a program that isn't found is already
// handler_not_found, so neither is checked (INTEGRATION-SPEC §3.5, work
// plan #479 D5).
func TestI3_5_ValidateSkipsDockerAndMissingPrograms(t *testing.T) {
	fakeDockerCLI(t, true, true)
	prof := strings.NewReplacer(
		`command  = ["agent-loop-claude", "review"]`, `command  = ["agent-loop-claude", "review", "--", "--model", "opus"]`+"\nrunner = \"docker\"\nimage = \"ghcr.io/acme/widgets:1\"",
		`command  = ["agent-loop-claude", "address"]`, `command  = ["./bin/no-such-handler", "address", "--", "--model", "opus"]`,
	).Replace(withFlags(cleanProfile))
	tp := newTestProject(t, prof)
	log := argsHandler(t, tp, "exit 1\n")
	code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	if got := readLines(t, log); len(got) != 1 || !strings.HasPrefix(got[0], "check-args implement ") {
		t.Errorf("calls %q, want implement's only", got)
	}
	if code != 1 || strings.Count(out, "stage_args_refused") != 1 || !strings.Contains(out, "error   handler_not_found: stages.address.command") {
		t.Errorf("code %d\n%s", code, out)
	}
}

// TestI3_5_ValidateUncheckedArgsAreAWarning: a check that runs past the
// time limit, or can't start, is the warning stage_args_unchecked, not a
// refusal (work plan #479 D6).
func TestI3_5_ValidateUncheckedArgsAreAWarning(t *testing.T) {
	// Long enough for the quick checks to answer on a loaded machine.
	shortHookLimits(t, 3*time.Second, 100*time.Millisecond)
	prof := withFlags(strings.Replace(cleanProfile, `command  = ["agent-loop-claude", "review"]`,
		`command  = ["agent-loop-claude", "review", "--", "--effort", "low"]`, 1))
	tp := newTestProject(t, prof)
	argsHandler(t, tp, "[ \"$2\" = review ] && sleep 30\nexit 0\n")
	code, out, _ := runCLI("project", "validate", "--config", tp.cfg, "widgets")
	if code != 0 || !strings.Contains(out, "warning stage_args_unchecked: stages.review.command: agent-loop-claude check-args ran past 3s and was stopped") ||
		!strings.Contains(out, "widgets: 0 error(s), 1 warning(s)") {
		t.Errorf("timed out: code %d\n%s", code, out)
	}

	tp = newTestProject(t, prof)
	if err := os.WriteFile(filepath.Join(tp.dir, "bin", "agent-loop-claude"), []byte("#!/no/such/interpreter\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runCLI("project", "validate", "--config", tp.cfg, "widgets")
	if code != 0 || strings.Count(out, "warning stage_args_unchecked: ") != 2 || !strings.Contains(out, "agent-loop-claude check-args couldn't run: ") {
		t.Errorf("can't start: code %d\n%s", code, out)
	}
}
