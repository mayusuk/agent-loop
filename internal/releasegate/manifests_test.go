package releasegate

import (
	"os"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// The manifest files the guide links to are generated from the same code
// init uses, so they can't drift from INTEGRATION-SPEC §9.1.
func TestT3_ManifestFilesMatchTheSpecPermissions(t *testing.T) {
	for _, id := range []ports.Identity{ports.IdentityCoder, ports.IdentityReviewer, ports.IdentityLoop} {
		want, err := Manifest(id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile("../../tools/release-gate/manifests/" + string(id) + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("tools/release-gate/manifests/%s.json is out of date; regenerate it with `go run ./tools/release-gate manifests tools/release-gate/manifests`", id)
		}
	}
}
