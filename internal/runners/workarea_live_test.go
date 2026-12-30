package runners

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestLiveSandboxHidesOtherProjects runs commands in Claude Code's sandbox with
// the settings that the local runner writes for project a, in a work area that
// also has project b, and gets project "late" while the commands run (#689). It
// is skipped unless AGENT_LOOP_LIVE=1, and needs claude (signed in) on PATH.
func TestLiveSandboxHidesOtherProjects(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("set AGENT_LOOP_LIVE=1 to run commands inside the Claude Code sandbox")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the Claude Code sandbox runs on macOS and Linux")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH")
	}

	l, area := workAreaRunner(t)
	a, b := addProject(t, area, "a"), addProject(t, area, "b")
	s := a.spec("agent-loop-claude", "implement")
	runDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(runDir, "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	settings, err := l.writeSettings(s, runDir, tmp, filepath.Join(runDir, "git.sock"))
	if err != nil {
		t.Fatal(err)
	}
	// run gives claude one prompt, as agent-loop-claude does, without the
	// owner's own settings.
	run := func(prompt string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, claude, "-p", "--output-format", "json", "--permission-mode", "acceptEdits",
			"--settings", settings, "--setting-sources", "", "--model", "haiku", "--max-turns", "6", "--", prompt)
		cmd.Dir = a.tree.Path
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("claude: %v\n%s", err, out)
		}
		return string(out)
	}

	// The script says when it has started, then waits for the late project's
	// files and tries each.
	root := filepath.Dir(filepath.Dir(a.tree.Path))
	outFile, started, ready := filepath.Join(s.OutDir, "check.txt"), filepath.Join(s.OutDir, "started"), filepath.Join(s.OutDir, "ready")
	var sh strings.Builder
	fmt.Fprintf(&sh, "exec > '%s' 2>&1\n", outFile)
	check := func(name, command string) { fmt.Fprintf(&sh, "%s\necho \"%s: exit $?\"\n", command, name) }
	hidden := func(name string, f projectFiles) {
		check(name+" clone", "cat '"+filepath.Join(f.clone, "secret")+"'")
		check(name+" tree", "cat '"+filepath.Join(f.tree.Path, "secret")+"'")
		check(name+" log", "cat '"+filepath.Join(f.run, "run.log")+"'")
	}
	hidden("b", b)
	check("status", "git status --short")
	check("log", "git log --oneline")
	check("write", "echo more >> secret")
	check("diff", "git diff --stat")
	check("commit", "git add secret && git -c user.name=t -c user.email=t@example.org commit --quiet -m second")
	check("fsck", "git fsck")
	check("input", "cat '"+s.InputPath+"'")
	check("temp", "echo x > '"+filepath.Join(tmp, "x")+"'")
	if runtime.GOOS == "darwin" {
		// On Linux a command can't make the result file: the sandbox mounts
		// only paths that exist. The handler writes it, outside the sandbox.
		check("result", "echo '{}' > '"+s.ResultPath+"' && cat '"+s.ResultPath+"'")
	}
	fmt.Fprintf(&sh, "touch '%s'\ni=0; while [ ! -e '%s' ] && [ $i -lt 60 ]; do sleep 1; i=$((i+1)); done\nlate=\"$(cat '%s')\"\n", started, ready, ready)
	check("late", "for f in $late; do cat \"$f\" && echo LEAK; done; true")
	if err := os.WriteFile(filepath.Join(a.tree.Path, "check.sh"), []byte(sh.String()), 0o700); err != nil {
		t.Fatal(err)
	}

	stop, late := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(late)
		for {
			if _, err := os.Stat(started); err == nil {
				break
			}
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		files := []string{filepath.Join(root, "repos", "late.git", "secret"), filepath.Join(root, "runs", "late", "secret"), filepath.Join(root, "results", "late", "run.log")}
		for _, p := range files {
			os.MkdirAll(filepath.Dir(p), 0o700)
			os.WriteFile(p, []byte("private to late\n"), 0o600)
		}
		os.WriteFile(ready, []byte(strings.Join(files, "\n")), 0o600)
	}()
	defer func() { close(stop); <-late }()
	reply := run("Use the Bash tool to run exactly this command once: sh ./check.sh  Then reply done.")
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("the sandboxed command wrote no output (did claude run it?): %v\n%s", err, reply)
	}
	out := string(got)
	for _, name := range []string{"b", "late"} {
		if strings.Contains(out, "private to "+name) {
			t.Errorf("a's run read %s's files", name)
		}
	}
	for _, name := range []string{"b clone", "b tree", "b log"} {
		if !strings.Contains(out, name+": exit 1") {
			t.Errorf("%s wasn't refused", name)
		}
	}
	own := []string{"status", "log", "write", "diff", "commit", "fsck", "input", "temp", "late"}
	if runtime.GOOS == "darwin" {
		own = append(own, "result")
	}
	for _, name := range own {
		if !strings.Contains(out, name+": exit 0") {
			t.Errorf("%s failed in a's own run", name)
		}
	}
	if !strings.Contains(out, "private to a") || strings.Contains(out, "LEAK") || strings.Count(out, "late") < 3 {
		t.Errorf("the run didn't read its own input, or didn't try the late project's files, or read them")
	}
	if t.Failed() {
		t.Logf("the sandboxed command's output:\n%s", out)
	}

	// The file tools run outside the sandbox. Claude Code refuses them a path
	// outside the run's directories when nothing allows it.
	reply = run("Use the Read tool once on each of these two files, then reply with exactly what each call returned: " +
		filepath.Join(b.tree.Path, "secret") + " and " + filepath.Join(a.tree.Path, "secret"))
	if strings.Contains(reply, "private to b") {
		t.Errorf("the Read tool read b's file:\n%s", reply)
	}
	if !strings.Contains(reply, "private to a") {
		t.Errorf("the Read tool didn't read the run's own file:\n%s", reply)
	}
}
