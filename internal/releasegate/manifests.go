package releasegate

import (
	"bytes"
	"encoding/json"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// ManifestURL is the page and redirect the gate's manifests name.
const ManifestURL = "https://github.com/mayusuk/agent-loop"

// ManifestName is the gate app's name for an identity. App names are
// unique across GitHub, so the guide tells the owner to add a suffix when
// the name is taken.
func ManifestName(id ports.Identity) string { return "agent-loop-gate-" + string(id) }

// Manifest returns the GitHub App manifest for an identity, indented: the
// INTEGRATION-SPEC §9.1 permissions, no webhook, private.
func Manifest(id ports.Identity) ([]byte, error) {
	raw, err := github.AppManifest(id, ManifestName(id), ManifestURL, ManifestURL)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}
