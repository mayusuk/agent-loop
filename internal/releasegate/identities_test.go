package releasegate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/profile"
)

// perProjectProfile is what `agent-loop init` writes into a clone that was
// set up before the gate passed it the shared refs (issue #309).
const perProjectProfile = `[tracker]
repo = "o/agent-loop-sandbox"
[code_host]
repo = "o/agent-loop-sandbox"
[identities]
coder    = "secret://github-app/agent-loop-sandbox/coder"
reviewer = "secret://github-app/agent-loop-sandbox/reviewer"
loop     = "secret://github-app/agent-loop-sandbox/loop"
owners   = [{ login = "o", id = 1 }]
[stages.implement]
command  = ["agent-loop-claude", "implement"]
contract = "1.0"
[stages.review]
command  = ["agent-loop-claude", "review"]
contract = "1.0"
[stages.address]
command  = ["agent-loop-claude", "address"]
contract = "1.0"
`

func perProjectRunner(t *testing.T) *Runner {
	t.Helper()
	r := (&fakeGate{t: t}).runner()
	if err := os.WriteFile(r.Base, []byte(perProjectProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

// Issue #309 failure 1: the generated profile reads the apps from the
// shared names the gate stores, whatever refs the clone's profile has.
func TestT4_GeneratedProfileUsesTheSharedIdentityRefs(t *testing.T) {
	r := perProjectRunner(t)
	dep, project, err := r.PlainConfig(context.Background(), "pre-x", r.Base)
	if err != nil {
		t.Fatal(err)
	}
	d, err := profile.LoadDeployment(dep)
	if err != nil {
		t.Fatal(err)
	}
	p, err := profile.LoadProfile(d.Projects[project].Profile, d)
	if err != nil {
		t.Fatal(err)
	}
	if p.Identities.Coder != "secret://github-app/coder" || p.Identities.Reviewer != "secret://github-app/reviewer" ||
		p.Identities.Loop != "secret://github-app/loop" {
		t.Errorf("identities %+v", p.Identities)
	}
	if len(p.Identities.Owners) != 1 || p.Identities.Owners[0].ID != "1" {
		t.Errorf("owners were lost: %+v", p.Identities.Owners)
	}
}

// Issue #309 failure 2: init --check's config must not register the project
// under the generated profile, which is not the clone's own.
func TestT4_CheckConfigRegistersNoProjectButKeepsTheSecrets(t *testing.T) {
	r := perProjectRunner(t)
	dep, err := r.CheckConfig(context.Background(), "pre-x", r.Base)
	if err != nil {
		t.Fatal(err)
	}
	d, err := profile.LoadDeployment(dep)
	if err != nil {
		t.Fatal(err)
	}
	if n := d.ProjectNames(); len(n) != 0 {
		t.Errorf("projects %v", n)
	}
	b, _ := os.ReadFile(dep)
	if !strings.Contains(string(b), `backend = "keychain"`) || filepath.Base(dep) == "deployment.toml" {
		t.Errorf("deployment %s at %s", b, dep)
	}
}
