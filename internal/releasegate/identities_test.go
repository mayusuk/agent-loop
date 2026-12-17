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

// Issue #309 failure 2: init --check's config registers the project under
// the clone's own profile, not the generated one (init refuses that, and
// counts a missing registration as drift; review R1).
func TestT4_CheckConfigRegistersTheProjectUnderTheClonesProfile(t *testing.T) {
	r := perProjectRunner(t)
	dep, err := r.CheckConfig(context.Background(), "pre-x", r.Base)
	if err != nil {
		t.Fatal(err)
	}
	d, err := profile.LoadDeployment(dep)
	if err != nil {
		t.Fatal(err)
	}
	reg, ok := d.Projects["agent-loop-sandbox"]
	if n := d.ProjectNames(); len(n) != 1 || !ok || reg.Profile != r.Base {
		t.Errorf("projects %v: %+v, want profile %s", n, reg, r.Base)
	}
	b, _ := os.ReadFile(dep)
	if !strings.Contains(string(b), `backend = "keychain"`) || filepath.Base(dep) == "deployment.toml" {
		t.Errorf("deployment %s at %s", b, dep)
	}
}

// Issue #316 (review R6 of #315): a relative profile path is registered as
// the absolute one init resolves, not as written.
func TestI316_CheckConfigRegistersAnAbsoluteProfile(t *testing.T) {
	r := perProjectRunner(t)
	t.Chdir(filepath.Dir(r.Base))
	rel := filepath.Base(r.Base)
	dep, err := r.CheckConfig(context.Background(), "pre-x", rel)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dep)
	if !strings.Contains(string(b), "profile = "+`"`+r.Base+`"`) {
		t.Errorf("check config does not register %s:\n%s", r.Base, b)
	}
}

// Review R2: the starter profile loads and carries the shared refs and the
// owner.
func TestT4_StarterProfileLoadsWithTheSharedRefs(t *testing.T) {
	r := perProjectRunner(t)
	path := filepath.Join(t.TempDir(), ".agent-loop.toml")
	if err := os.WriteFile(path, []byte(StarterProfile("o/agent-loop-sandbox", "o", "7")), 0o600); err != nil {
		t.Fatal(err)
	}
	dep, _, err := r.PlainConfig(context.Background(), "pre-x", path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := profile.LoadDeployment(dep)
	if err != nil {
		t.Fatal(err)
	}
	p, err := profile.LoadProfile(path, d)
	if err != nil {
		t.Fatal(err)
	}
	if p.Identities.Coder != "secret://github-app/coder" || len(p.Identities.Owners) != 1 || p.Identities.Owners[0].ID != "7" ||
		p.Tracker.Repo != "o/agent-loop-sandbox" || p.Stages["review"].Command[1] != "review" {
		t.Errorf("profile %+v", p)
	}
}

// Issue #309 D2: the gate rewrites only the identity refs in its clone's
// profile, before init and init --check, so existing clones heal.
func TestT4_UseSharedIdentitiesRewritesOnlyTheRefs(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".agent-loop.toml")
	src := "# my profile\n" + perProjectProfile
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UseSharedIdentities(path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := strings.NewReplacer(
		"secret://github-app/agent-loop-sandbox/coder", "secret://github-app/coder",
		"secret://github-app/agent-loop-sandbox/reviewer", "secret://github-app/reviewer",
		"secret://github-app/agent-loop-sandbox/loop", "secret://github-app/loop",
	).Replace(src)
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if err := UseSharedIdentities(path); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(path); string(again) != want {
		t.Errorf("not idempotent:\n%s", again)
	}
}

func TestT4_UseSharedIdentitiesAddsMissingLinesAndBlock(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"partial": "[identities]\ncoder = \"secret://x\"\nowners = []\n[stages.a]\nx = 1\n",
		"none":    "[tracker]\nrepo = \"o/r\"\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := UseSharedIdentities(p); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(p)
		for _, r := range []string{"coder", "reviewer", "loop"} {
			if strings.Count(string(b), r+" = \"secret://github-app/"+r+"\"") != 1 {
				t.Errorf("%s: %s missing or duplicated:\n%s", name, r, b)
			}
		}
		if strings.Contains(string(b), "secret://x") {
			t.Errorf("%s: old ref kept:\n%s", name, b)
		}
	}
}

func TestT4_UseSharedIdentitiesMissingFileIsAnError(t *testing.T) {
	if err := UseSharedIdentities(filepath.Join(t.TempDir(), "none.toml")); !os.IsNotExist(err) {
		t.Errorf("err %v", err)
	}
}
