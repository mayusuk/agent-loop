package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scripts/release-gate-setup.sh builds agent-loop-claude from this checkout
// and puts it first on PATH, since agent-loop init validates a profile that
// runs it (issue #307). A fake go writes stubs for what it would build; the
// release-gate stub prints where agent-loop-claude resolves on PATH.
func TestI307_SetupPutsTheHandlerOnPath(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is not installed")
	}
	bin := t.TempDir()
	fakeGo := `#!/bin/sh
# go build -o OUT PKG
[ "$1" = build ] && [ "$2" = -o ] || exit 1
case "$4" in
  ./tools/release-gate) printf '#!/bin/sh\ncommand -v agent-loop-claude\n' > "$3" ;;
  ./cmd/agent-loop|./handlers/cmd/agent-loop-claude) printf '#!/bin/sh\nexit 0\n' > "$3" ;;
  *) echo "unexpected package $4" >&2; exit 1 ;;
esac
chmod +x "$3"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	// An agent-loop-claude already on PATH must not win over this build.
	if err := os.WriteFile(filepath.Join(bin, "agent-loop-claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, "../../scripts/release-gate-setup.sh")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("setup script: %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(out))
	if filepath.Base(got) != "agent-loop-claude" || filepath.Dir(got) == bin {
		t.Fatalf("agent-loop-claude resolves to %q, want the setup script's own build", got)
	}
}

// A failed preflight command's error carries the end of its output, so the
// report says why (issue #307), not only its exit status.
func TestI307_CheckCmdKeepsTheOutputTail(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is not installed")
	}
	script := `i=1; while [ $i -le 100 ]; do echo "line $i"; i=$((i+1)); done; echo "error   handler_not_found"; exit 1` // one stream: stdout and stderr are separate pipes and can interleave
	err = checkCmd(t.Context(), sh, "-c", script)
	if err == nil {
		t.Fatal("a failing command passed")
	}
	msg := err.Error()
	if !strings.Contains(msg, "exit status 1") || !strings.Contains(msg, "handler_not_found") || !strings.Contains(msg, "line 100") {
		t.Fatalf("the error lacks the output's end:\n%s", msg)
	}
	if strings.Contains(msg, "line 1\n") || strings.Count(msg, "\n") > checkOutputLines+2 {
		t.Fatalf("the error keeps more than the last %d lines:\n%s", checkOutputLines, msg)
	}
	if err := checkCmd(t.Context(), sh, "-c", "echo fine"); err != nil {
		t.Fatalf("a passing command failed: %v", err)
	}
}

// run puts the directory of the handler it built first on PATH, ahead of an
// installed agent-loop-claude (issue #307, review R3 of #308).
func TestI307_RunPutsItsHandlerFirstOnPath(t *testing.T) {
	installed, built := t.TempDir(), t.TempDir()
	for _, d := range []string{installed, built} {
		if err := os.WriteFile(filepath.Join(d, "agent-loop-claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", installed+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := handlerFirstOnPath(built); err != nil {
		t.Fatal(err)
	}
	got, err := exec.LookPath("agent-loop-claude")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != built {
		t.Fatalf("agent-loop-claude resolves to %s, want the run's build in %s", got, built)
	}
}
