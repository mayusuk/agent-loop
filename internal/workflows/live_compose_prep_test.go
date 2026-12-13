package workflows

import (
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
	if !strings.Contains(y, ":7233\"") || !strings.Contains(y, "127.0.0.1:") {
		t.Fatalf("no loopback mapping to container port 7233:\n%s", y)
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
