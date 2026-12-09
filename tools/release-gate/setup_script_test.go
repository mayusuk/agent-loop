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
