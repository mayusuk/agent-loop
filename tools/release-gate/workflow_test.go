package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"gopkg.in/yaml.v3"
)

const gateWorkflow = "../../.github/workflows/release-gate.yml"

type wfStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	If   string            `yaml:"if"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
}

type wfJob struct {
	Environment    string            `yaml:"environment"`
	TimeoutMinutes int               `yaml:"timeout-minutes"`
	Needs          []string          `yaml:"needs"`
	If             string            `yaml:"if"`
	Env            map[string]string `yaml:"env"`
	Steps          []wfStep          `yaml:"steps"`
}

type wfFile struct {
	Env  map[string]string `yaml:"env"`
	Jobs map[string]wfJob  `yaml:"jobs"`
}

func loadGateWorkflow(t *testing.T) (wfFile, string) {
	t.Helper()
	b, err := os.ReadFile(gateWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	var w wfFile
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	return w, string(b)
}

// secretRef matches a secrets expression such as ${{ secrets.X }}.
var secretRef = regexp.MustCompile(`\$\{\{[^}]*\bsecrets\.`)

var tierJobs = []string{"tier0", "tier1", "tier2", "tier3", "tier4local", "tier4docker", "tier4mint"}

var pinned = regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)

// unpinned lists the `uses:` values that are not a full commit SHA.
func unpinned(w wfFile) []string {
	var bad []string
	for name, j := range w.Jobs {
		for _, s := range j.Steps {
			if s.Uses != "" && !pinned.MatchString(s.Uses) {
				bad = append(bad, name+": "+s.Uses)
			}
		}
	}
	return bad
}

// secretLeaks lists where a secret appears other than in the env of a step
// that runs the secrets script.
func secretLeaks(w wfFile, raw string) []string {
	var bad []string
	add := func(where, v string) {
		if secretRef.MatchString(v) {
			bad = append(bad, where)
		}
	}
	for k, v := range w.Env {
		add("workflow env "+k, v)
	}
	for name, j := range w.Jobs {
		add(name+" if", j.If)
		for k, v := range j.Env {
			add(name+" env "+k, v)
		}
		for _, s := range j.Steps {
			where := name + " / " + s.Name
			add(where+" run", s.Run)
			add(where+" if", s.If)
			add(where+" name", s.Name)
			for k, v := range s.With {
				if str, ok := v.(string); ok {
					add(where+" with "+k, str)
				}
			}
			if s.Run != "" && strings.Contains(s.Run, "${{") {
				bad = append(bad, where+": run uses an expression")
			}
			secretEnv := false
			for _, v := range s.Env {
				secretEnv = secretEnv || secretRef.MatchString(v)
			}
			if secretEnv && !strings.Contains(s.Run, "scripts/release-gate-actions-secrets.sh") {
				bad = append(bad, where+": secrets in the env of a step that is not the secrets script")
			}
		}
	}
	// A secret anywhere in the file outside an indented env mapping line.
	for _, l := range strings.Split(raw, "\n") {
		if secretRef.MatchString(l) && !regexp.MustCompile(`^\s+[A-Z][A-Z0-9_]*: \$\{\{ secrets\.[A-Z0-9_]+ \}\}$`).MatchString(l) {
			bad = append(bad, "line: "+strings.TrimSpace(l))
		}
	}
	return bad
}

func TestT7_WorkflowRunsTheTiersInOrder(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	prev := "resolve"
	for _, name := range tierJobs {
		j, ok := w.Jobs[name]
		if !ok {
			t.Fatalf("no job %s", name)
		}
		if !slices.Contains(j.Needs, prev) {
			t.Errorf("%s needs %v, not %s", name, j.Needs, prev)
		}
		want := strings.TrimPrefix(name, "tier")
		found := false
		for _, s := range j.Steps {
			found = found || strings.Contains(s.Run, "scripts/release-gate.sh --tiers "+want+" ")
		}
		if !found {
			t.Errorf("%s does not run `release-gate --tiers %s`", name, want)
		}
		prev = name
	}
	// Tiers 0 to 4 are all covered: 4 by its three runs.
	if len(w.Jobs) != len(tierJobs)+2 {
		t.Errorf("jobs = %d, want the tier jobs, resolve and post", len(w.Jobs))
	}
}

func TestT7_WorkflowPinsEveryActionToASHA(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	if bad := unpinned(w); len(bad) > 0 {
		t.Errorf("not pinned to a full SHA: %v", bad)
	}
	for _, name := range tierJobs {
		uses := 0
		for _, s := range w.Jobs[name].Steps {
			if s.Uses != "" {
				uses++
			}
		}
		if uses == 0 {
			t.Errorf("%s uses no action: the check is vacuous", name)
		}
	}
	w.Jobs["x"] = wfJob{Steps: []wfStep{{Uses: "actions/checkout@v4"}, {Uses: "actions/checkout@11d5960"}}}
	if len(unpinned(w)) != 2 {
		t.Error("tags and short SHAs must be rejected")
	}
}

func TestT7_WorkflowSecretsReachOnlyTheEnvFile(t *testing.T) {
	w, raw := loadGateWorkflow(t)
	if bad := secretLeaks(w, raw); len(bad) > 0 {
		t.Errorf("secrets outside a secrets step's env: %v", bad)
	}
	// The check must see a leak.
	leaky := wfFile{Jobs: map[string]wfJob{"a": {Steps: []wfStep{{Name: "n", Run: "echo ${{ secrets.X }}"}}}}}
	if len(secretLeaks(leaky, "")) == 0 {
		t.Error("a secret on a run line must be found")
	}
	leaky = wfFile{Jobs: map[string]wfJob{"a": {Steps: []wfStep{{Name: "n", Run: "echo hi", Env: map[string]string{"A": "${{ secrets.X }}"}}}}}}
	if len(secretLeaks(leaky, "")) == 0 {
		t.Error("a secret in another step's env must be found")
	}
	// Every secret the gate reads is passed to the secrets step.
	var env map[string]string
	for _, s := range w.Jobs["tier0"].Steps {
		if strings.Contains(s.Run, "release-gate-actions-secrets.sh") {
			env = s.Env
		}
	}
	for _, n := range append(slices.Clone(secretRepoNames), "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY") {
		if env[n] != "${{ secrets."+n+" }}" {
			t.Errorf("secret %s is not passed to the secrets step", n)
		}
	}
}

var secretRepoNames = []string{
	"AGENT_LOOP_GATE_GITHUB_APP_CODER_APP_ID", "AGENT_LOOP_GATE_GITHUB_APP_CODER_PRIVATE_KEY",
	"AGENT_LOOP_GATE_GITHUB_APP_REVIEWER_APP_ID", "AGENT_LOOP_GATE_GITHUB_APP_REVIEWER_PRIVATE_KEY",
	"AGENT_LOOP_GATE_GITHUB_APP_LOOP_APP_ID", "AGENT_LOOP_GATE_GITHUB_APP_LOOP_PRIVATE_KEY",
	"AGENT_LOOP_GATE_OWNER_TOKEN", "AGENT_LOOP_GATE_HUMAN_TOKEN", "AGENT_LOOP_GATE_BOT_TOKEN",
}

func TestT7_WorkflowPostsOnlyWhenEveryTierSucceeded(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	post := w.Jobs["post"]
	for _, name := range tierJobs {
		if !slices.Contains(post.Needs, name) {
			t.Errorf("post does not need %s", name)
		}
		if !strings.Contains(post.If, "needs."+name+".result == 'success'") {
			t.Errorf("post's if does not require %s to succeed: %s", name, post.If)
		}
	}
	for _, bad := range []string{"always()", "failure()", "cancelled()", "||"} {
		if strings.Contains(post.If, bad) {
			t.Errorf("post's if contains %q", bad)
		}
	}
	var merge, status int
	for i, s := range post.Steps {
		if strings.Contains(s.Run, "release-gate merge") {
			merge = i
		}
		if strings.Contains(s.Run, "release-gate status --post") {
			status = i
		}
	}
	if merge == 0 || status <= merge {
		t.Errorf("post must merge (step %d) before it posts (step %d)", merge, status)
	}
	for name, j := range w.Jobs {
		if name == "post" {
			continue
		}
		for _, s := range j.Steps {
			if strings.Contains(s.Run, "status --post") {
				t.Errorf("%s posts the status", name)
			}
		}
	}
}

func TestT7_WorkflowDispatchesWithARef(t *testing.T) {
	_, raw := loadGateWorkflow(t)
	var doc struct {
		On struct {
			Dispatch struct {
				Inputs map[string]any `yaml:"inputs"`
			} `yaml:"workflow_dispatch"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.On.Dispatch.Inputs["ref"]; !ok {
		t.Error("workflow_dispatch needs a ref input")
	}
}

// TestT7_SecretsScriptWritesAnEnvFileTheBackendReads runs the script as the
// workflow does and reads its file with the env-file backend.
func TestT7_SecretsScriptWritesAnEnvFileTheBackendReads(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	key := "-----BEGIN KEY-----\nab\"c\\d\n-----END KEY-----"
	path := filepath.Join(t.TempDir(), "secrets.env")
	cmd := exec.Command("sh", "../../scripts/release-gate-actions-secrets.sh", path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "AGENT_LOOP_GATE_GITHUB_APP_CODER_PRIVATE_KEY=" + key,
		"AGENT_LOOP_GATE_BOT_TOKEN=tok", "ANTHROPIC_API_KEY=sk-x", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-y"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("env file: %v %v", st, err)
	}
	b := &secrets.EnvFile{Path: path, LookupEnv: func(string) (string, bool) { return "", false }}
	for name, want := range map[string]string{"github-app/coder/private_key": key, "gate/bot_token": "tok", "anthropic_api_key": "sk-x", "claude_code_oauth_token": "sk-ant-oat01-y"} {
		if got, err := b.Get(context.Background(), name); err != nil || got != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	if _, err := b.Get(context.Background(), "gate/human_token"); err == nil {
		t.Error("an unset secret must be missing, not empty")
	}
}

// TestT7D9_WorkflowSecretJobsRunInTheReleaseGateEnvironment: every job that
// reads a secret, the tier jobs and post, is under the release-gate
// environment (work plan #276 D9), so its secrets are environment secrets.
func TestT7D9_WorkflowSecretJobsRunInTheReleaseGateEnvironment(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	for name, j := range w.Jobs {
		reads := false
		for _, s := range j.Steps {
			for _, v := range s.Env {
				reads = reads || secretRef.MatchString(v)
			}
		}
		if reads && j.Environment != "release-gate" {
			t.Errorf("%s reads secrets but its environment is %q", name, j.Environment)
		}
	}
	for _, name := range append(slices.Clone(tierJobs), "post") {
		if w.Jobs[name].Environment != "release-gate" {
			t.Errorf("%s: environment = %q, want release-gate", name, w.Jobs[name].Environment)
		}
	}
}

// TestT7D2_WorkflowEveryJobUsesTheResolvedSHA: every job but resolve checks
// out the commit resolve found (D2), so a moving branch cannot mix commits.
func TestT7D2_WorkflowEveryJobUsesTheResolvedSHA(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	for name, j := range w.Jobs {
		if name == "resolve" {
			continue
		}
		if !slices.Contains(j.Needs, "resolve") {
			t.Errorf("%s does not need resolve", name)
		}
		checkouts := 0
		for _, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "actions/checkout@") {
				checkouts++
				if s.With["ref"] != "${{ needs.resolve.outputs.sha }}" {
					t.Errorf("%s checks out %v, not the resolved SHA", name, s.With["ref"])
				}
			}
		}
		if checkouts != 1 {
			t.Errorf("%s has %d checkouts, want 1", name, checkouts)
		}
	}
}

func TestT7D6_WorkflowDockerTierBuildsTheImage(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	var build, run bool
	for _, s := range w.Jobs["tier4docker"].Steps {
		build = build || strings.Contains(s.Run, "docker build -f images/base/Dockerfile -t agent-loop-base:dev")
		run = run || (strings.Contains(s.Run, "--tiers 4docker") && strings.Contains(s.Run, "--docker-image agent-loop-base:dev"))
	}
	if !build || !run {
		t.Errorf("tier4docker builds the image = %v, runs with it = %v", build, run)
	}
}

// TestT7_WorkflowEveryJobHasATimeoutUnderSixHours: GitHub-hosted jobs stop at
// 360 minutes; a job with none inherits that and could hold the token.
func TestT7_WorkflowEveryJobHasATimeoutUnderSixHours(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	for name, j := range w.Jobs {
		if j.TimeoutMinutes <= 0 || j.TimeoutMinutes >= 360 {
			t.Errorf("%s: timeout-minutes = %d, want 1..359", name, j.TimeoutMinutes)
		}
	}
}

// Work plan #430 D7: a failed step-10 run is reset and run once more, so
// tier4mint's job must fit two attempts of the mint run.
func TestIssue430_WorkflowMintJobFitsTheRetry(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	var mint *releasegate.Run
	for _, tier := range releasegate.Tiers() {
		for i, r := range tier.Runs {
			if r.Sub == releasegate.SubMint {
				mint = &tier.Runs[i]
			}
		}
	}
	if mint == nil || !mint.Retry {
		t.Fatalf("tier 4's mint run is missing or not retried: %+v", mint)
	}
	if got, need := w.Jobs["tier4mint"].TimeoutMinutes, int(2*mint.Timeout/time.Minute)+10; got < need {
		t.Errorf("tier4mint timeout-minutes = %d, want at least %d for two attempts", got, need)
	}
}

// Issue #359 part 2: the report names the kept logs, so every tier job must
// upload them with the report.
func TestIssue359_WorkflowTierJobsUploadTheKeptLogs(t *testing.T) {
	w, _ := loadGateWorkflow(t)
	for _, name := range tierJobs {
		found := false
		for _, s := range w.Jobs[name].Steps {
			if p, _ := s.With["path"].(string); strings.HasPrefix(s.Uses, "actions/upload-artifact@") && strings.Contains(p, "gate/release-gate-logs/") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s does not upload release-gate-logs/", name)
		}
	}
}

// Issue #392: the workflow is dispatched with a release kind; tier 3's job
// runs its steps only for a major release, and post merges for that kind.
func TestIssue392_WorkflowRunsTier3OnlyForAMajorRelease(t *testing.T) {
	w, raw := loadGateWorkflow(t)
	var doc struct {
		On struct {
			Dispatch struct {
				Inputs map[string]struct {
					Type    string   `yaml:"type"`
					Options []string `yaml:"options"`
					Default string   `yaml:"default"`
				} `yaml:"inputs"`
			} `yaml:"workflow_dispatch"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	in, ok := doc.On.Dispatch.Inputs["release"]
	if !ok || in.Type != "choice" || !slices.Equal(in.Options, []string{"minor", "major"}) || in.Default != "minor" {
		t.Fatalf("release input %+v", in)
	}
	steps := w.Jobs["tier3"].Steps
	if len(steps) == 0 {
		t.Fatal("no tier 3 steps")
	}
	for _, s := range steps {
		if !strings.Contains(s.If, "inputs.release == 'major'") {
			t.Errorf("tier 3 step %q runs for a minor release (if %q)", s.Name+s.Uses, s.If)
		}
	}
	// No other tier job depends on the kind.
	for _, name := range tierJobs {
		if name == "tier3" {
			continue
		}
		for _, s := range w.Jobs[name].Steps {
			if strings.Contains(s.If, "inputs.release") {
				t.Errorf("%s step %q depends on the release kind", name, s.Name)
			}
		}
	}
	found := false
	for _, s := range w.Jobs["post"].Steps {
		if strings.Contains(s.Run, "release-gate merge") {
			found = strings.Contains(s.Run, `--release "$RELEASE"`) && s.Env["RELEASE"] == "${{ inputs.release }}"
		}
	}
	if !found {
		t.Error("post's merge does not pass the release kind")
	}
}
