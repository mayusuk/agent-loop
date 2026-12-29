package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

const testProfile = `
base_branch = "main"

[tracker]
repo = "acme/widgets"

[code_host]
repo = "acme/widgets"

[identities]
coder    = "secret://github-app/coder"
reviewer = "secret://github-app/reviewer"
loop     = "secret://github-app/loop"
owners   = [{ login = "owner", id = 1001 }]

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

// writeDeployment writes a deployment config registering the profiles,
// and returns its path.
func writeDeployment(t *testing.T, profiles map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	body := "[projection]\npath = \"" + filepath.Join(dir, "projection.db") + "\"\n[secrets]\nbackend = \"envfile\"\npath = \"" + filepath.Join(dir, "secrets.env") + "\"\n"
	for name, prof := range profiles {
		p := filepath.Join(dir, name+".toml")
		if err := os.WriteFile(p, []byte(prof), 0o600); err != nil {
			t.Fatal(err)
		}
		body += "[projects." + name + "]\nprofile = \"" + p + "\"\n"
	}
	cfg := filepath.Join(dir, "deployment.toml")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// Work plan D8: v0.1 runs one project.
func TestOnlyProject(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := onlyProject(dep); err == nil || !strings.Contains(err.Error(), "agent-loop init") {
		t.Fatalf("no project: %v", err)
	}
	dep, err = profile.LoadDeployment(writeDeployment(t, map[string]string{"a": testProfile, "b": testProfile}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := onlyProject(dep); err == nil || !strings.Contains(err.Error(), "FR-15") {
		t.Fatalf("two projects: %v", err)
	}
}

// Work plan D14: the client's coder token can't push.
func TestI11_ClientCoderTokenCantPush(t *testing.T) {
	s, err := clientScope(ports.IdentityCoder, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if s.Permissions["contents"] != "read" || s.Permissions["pull_requests"] != "write" {
		t.Fatalf("coder client scope %v", s.Permissions)
	}
	if l, _ := clientScope(ports.IdentityLoop, "acme/widgets"); l.Permissions["issues"] != "write" {
		t.Fatalf("loop scope %v", l.Permissions)
	}
}

func TestWorkerAndServerStartArguments(t *testing.T) {
	for _, args := range [][]string{{"worker"}, {"worker", "--capabilities", " , "}, {"worker", "--capabilities", "agent", "extra"}, {"server", "start", "x"}, {"server"}, {"server", "stop"}} {
		if code, _, _ := cli(t, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	cfg := writeDeployment(t, nil)
	for _, args := range [][]string{{"worker", "--capabilities", "agent", "--config", cfg}, {"server", "start", "--config", cfg}} {
		if code, _, errs := cli(t, args...); code != 1 || !strings.Contains(errs, "no project is registered") {
			t.Errorf("%v: exit %d %q", args, code, errs)
		}
	}
	if got := parseCapabilities("docker, agent,agent,"); strings.Join(got, ",") != "agent,docker" {
		t.Fatalf("capabilities %v", got)
	}
}

// TestFR9AC2_MinterEnabledBySourceOfTruthAndMintStage: the project
// workflow's minter is enabled only with a source_of_truth and a mint stage
// command (work plan #158 D3).
func TestFR9AC2_MinterEnabledBySourceOfTruthAndMintStage(t *testing.T) {
	mint := "\n[stages.mint]\ncommand = [\"my-minter\"]\ncontract = \"1.0\"\n"
	for _, tc := range []struct {
		top, tail string
		want      bool
	}{
		{top: `source_of_truth = ["specs/a.md"]` + "\n", tail: mint, want: true},
		{top: `source_of_truth = ["specs/a.md"]` + "\n"},
		{tail: mint},
	} {
		dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": tc.top + testProfile + tc.tail}))
		if err != nil {
			t.Fatal(err)
		}
		name, prof, err := onlyProject(dep)
		if err != nil {
			t.Fatal(err)
		}
		if got := projectConfig(name, prof).MintEnabled; got != tc.want {
			t.Errorf("%q + %q: MintEnabled = %v, want %v", tc.top, tc.tail, got, tc.want)
		}
	}
}

// The supervisor gets the profile's settings (TECHNICAL-SPEC §6.2, §13).
func TestProjectConfigFromProfile(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": "wip = 3\n" + testProfile}))
	if err != nil {
		t.Fatal(err)
	}
	name, prof, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	c := projectConfig(name, prof)
	if c.Name != "widgets" || c.Item.Project != "widgets" || c.Pick.WIP != 3 || c.DailyRuns != 20 || c.AgentRuns != 2 ||
		c.PollInterval != 60*time.Second || c.Item.Policy.MaxRounds != 3 || c.Item.Policy.Stages["implement"].Attempts != 2 {
		t.Fatalf("project config %+v", c)
	}
	if q := workflows.WorkerQueues(name, []string{"agent"}, stageCaps(prof), false); strings.Join(q, ",") != "project/widgets/core,project/widgets/cap:agent" {
		t.Fatalf("queues %v", q)
	}
}

// TestActivityConfigCarriesTheProfilesCaches: the profile's caches reach
// the activities' config, which puts them in every run's RunSpec
// (TECHNICAL-SPEC §7.2, work plan #97 D1). With none, the list is empty.
func TestActivityConfigCarriesTheProfilesCaches(t *testing.T) {
	for _, tc := range []struct {
		top  string
		want []string
	}{
		{top: `caches = ["BUNDLE_PATH", "YARN_CACHE_FOLDER"]` + "\n", want: []string{"BUNDLE_PATH", "YARN_CACHE_FOLDER"}},
		{top: "", want: []string{}},
	} {
		dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": tc.top + testProfile}))
		if err != nil {
			t.Fatal(err)
		}
		name, prof, err := onlyProject(dep)
		if err != nil {
			t.Fatal(err)
		}
		cfg := activityConfig(name, prof, github.Identities{}, false, t.TempDir())
		if cfg.Caches == nil || !slices.Equal(cfg.Caches, tc.want) {
			t.Errorf("%q: Caches = %#v, want %#v", tc.top, cfg.Caches, tc.want)
		}
	}
}

// TestFR9AC2_ActivityConfigCarriesTheMintSettings: source_of_truth,
// plans_dir and the item types reach the activities for the mint input and
// its task list check (INTEGRATION-SPEC §4.2, §5.2).
func TestFR9AC2_ActivityConfigCarriesTheMintSettings(t *testing.T) {
	top := `source_of_truth = ["specs/a.md", "specs/b.md"]` + "\n" + `plans_dir = "docs/plans/"` + "\n"
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": top + testProfile}))
	if err != nil {
		t.Fatal(err)
	}
	name, prof, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	if projectConfig(name, prof).MintEnabled {
		t.Errorf("the minter is enabled without a mint stage")
	}
	cfg := activityConfig(name, prof, github.Identities{}, false, t.TempDir())
	if !slices.Equal(cfg.SourceOfTruth, []string{"specs/a.md", "specs/b.md"}) || cfg.PlansDir != "docs/plans/" || len(cfg.Types) == 0 || !slices.Equal(cfg.Types, prof.Types) {
		t.Errorf("SourceOfTruth %q, PlansDir %q, Types %q", cfg.SourceOfTruth, cfg.PlansDir, cfg.Types)
	}
}
