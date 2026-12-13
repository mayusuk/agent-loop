package workflows

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The live Compose check must not publish the owner's Temporal port
// (issue #320). No Docker needed.
func TestLiveComposePrep_UsesFreePortNot7233(t *testing.T) {
	dir := t.TempDir()
	port := freeLoopbackPort(t)
	prepareComposeStack(t, dir, port)
	b, err := os.ReadFile(filepath.Join(dir, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	y := string(b)
	if strings.Contains(y, "7233:7233") {
		t.Fatalf("copied compose.yaml still publishes 7233:\n%s", y)
	}
	want := fmt.Sprintf(`- "127.0.0.1:%d:7233"`, port)
	if !strings.Contains(y, want) {
		t.Fatalf("compose.yaml lacks exact mapping %s:\n%s", want, y)
	}
	if got := composeDialAddr(port); got != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Fatalf("dial address = %s", got)
	}
	if !strings.Contains(y, composeDialAddr(port)+":7233") {
		t.Fatalf("published port is not the dialled port %s:\n%s", composeDialAddr(port), y)
	}
	for _, f := range []string{".env", filepath.Join("dynamicconfig", "agent-loop.yaml")} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if port == 7233 || port == 0 {
		t.Fatalf("port = %d", port)
	}
}
