package releasegate

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/profile"
)

// runConfig is one run's written configuration.
type runConfig struct {
	Deployment    string
	Socket        string
	Handler       string
	HandlerSocket string
	profile       string
	// ClockOffset is step 9's live test clock (profile.LiveClockEnv): the
	// server and the test count the day this far ahead (#392).
	ClockOffset time.Duration
	// Project is the project's name in the deployment config, which the
	// worker's run directories carry (#404).
	Project string
	// Second is the directory with the profile of the second project, which the
	// deployment config doesn't register (§11.3 step 12, #671).
	Second string
	// Release is the file that lets the first project's implement run end in that
	// step (holdScript).
	Release string
}

// placeholderTemporal is the address in a config until the run's own Temporal
// is started (D9); the preflight's init and validate checks never dial it.
const placeholderTemporal = "127.0.0.1:7233"

// setTemporal points the written deployment config at the run's Temporal.
func (c runConfig) setTemporal(addr string) error {
	old := fmt.Sprintf("address = %q", placeholderTemporal)
	if !strings.Contains(c.profile, old) {
		return fmt.Errorf("the deployment config has no Temporal address to replace")
	}
	return os.WriteFile(c.Deployment, []byte(strings.Replace(c.profile, old, fmt.Sprintf("address = %q", addr), 1)), 0o600)
}

// Step9Limit is step 9's daily limit (docs/LIVE-SCENARIO.md §3): both
// implements and both round reviews, so Y's base-update review waits. The
// live scenario test uses it too (#357).
const Step9Limit = 4

// ScenarioCapability is the capability §11.2's review stage needs and its
// second worker has (docs/LIVE-SCENARIO.md, #357).
const ScenarioCapability = "x"

// ScenarioReviewCapabilities are the §11.2 profile's [stages.review]
// capabilities. It returns a new slice, so no caller can change the shared
// value.
func ScenarioReviewCapabilities() []string { return []string{ScenarioCapability, "agent"} }

// scenarioDailyRuns is the daily limit of steps 1 to 8 (at least 100, and 1000
// is the most the profile allows).
const scenarioDailyRuns = 1000

// writeConfig writes the profile and deployment config of one run into its
// own directory under r.Dir, and loads both with internal/profile so a
// config the loop would reject fails here.
func (r *Runner) writeConfig(ctx context.Context, name, base string, v Variant) (runConfig, error) {
	dir := filepath.Join(r.Dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return runConfig{}, err
	}
	prof, err := readGateProfile(base)
	if err != nil {
		return runConfig{}, err
	}
	setSharedIdentities(prof)
	cfg := runConfig{
		Deployment: filepath.Join(dir, "deployment.toml"),
		Socket:     filepath.Join(dir, "api.sock"),
		Handler:    filepath.Join(dir, "h"), HandlerSocket: filepath.Join(dir, "h.sock"),
	}
	if v.Scripted {
		stages, _ := prof["stages"].(map[string]any)
		if stages == nil {
			stages = map[string]any{}
			prof["stages"] = stages
		}
		for _, s := range []string{"implement", "review", "address"} {
			st, _ := stages[s].(map[string]any)
			if st == nil {
				st = map[string]any{}
			}
			st["contract"] = contract.Version // gate fixes on (work plan #489 D2)
			st["command"] = []string{cfg.Handler, cfg.HandlerSocket}
			st["runner"] = "local-unsandboxed"
			stages[s] = st
		}
	}
	if v.Scripted {
		// The scenario's profile check (CheckScenarioProfile) needs these; the init-written profile has a gate from the
		// base branch, a daily limit of 20 and values that may have been edited.
		prof["gates"] = []string{CIStatus}
		prof["wip"], prof["max_rounds"], prof["resume_rounds"], prof["blocking_threshold"] = int64(2), int64(3), int64(1), int64(4)
		// Step 2 needs the score-2 finding answered while rounds remain (#564 D50).
		prof["address_threshold"] = int64(1)
		// The loop always has a daily limit (default 20, FR-16 AC3), so steps 1
		// to 8 get the largest one; step 9 lowers it below.
		limits, _ := prof["limits"].(map[string]any)
		if limits == nil {
			limits = map[string]any{}
			prof["limits"] = limits
		}
		limits["daily_agent_runs"] = int64(scenarioDailyRuns)
	}
	if v.Claude != "" {
		if err := r.claudeProfile(prof, v.Claude); err != nil {
			return runConfig{}, err
		}
	}
	if v.Mint {
		if err := r.mintStages(prof); err != nil {
			return runConfig{}, err
		}
	}
	if len(v.ReviewCapabilities) > 0 {
		stages, _ := prof["stages"].(map[string]any)
		review, _ := stages["review"].(map[string]any)
		if review == nil {
			return runConfig{}, fmt.Errorf("the profile has no [stages.review] to give capabilities")
		}
		review["capabilities"] = v.ReviewCapabilities
	}
	if v.Step9 {
		cfg.ClockOffset = Step9ClockOffset(r.now())
		limits, _ := prof["limits"].(map[string]any)
		if limits == nil {
			limits = map[string]any{}
			prof["limits"] = limits
		}
		limits["daily_agent_runs"] = int64(Step9Limit)
		prof["timezone"] = Step9Zone
	}
	if v.Second {
		if cfg.Release, err = holdImplement(prof, dir); err != nil {
			return runConfig{}, err
		}
	}
	profPath := filepath.Join(dir, "profile.toml")
	if err := writeProfile(profPath, prof); err != nil {
		return runConfig{}, err
	}
	project := "sandbox"
	if repo, _ := prof["code_host"].(map[string]any); repo != nil {
		if s, _ := repo["repo"].(string); s != "" {
			project = path.Base(s)
		}
	}
	cfg.Project = project
	dep := fmt.Sprintf("[temporal]\naddress = %q\n\n[projection]\npath = %q\n\n[api]\nsocket = %q\n\n[secrets]\nbackend = %q\n",
		placeholderTemporal, filepath.Join(dir, "projection.db"), cfg.Socket, r.Secrets.Backend)
	if r.Secrets.Path != "" {
		dep += fmt.Sprintf("path = %q\n", r.Secrets.Path)
	}
	dep += fmt.Sprintf("\n[projects.%q]\nprofile = %q\n", project, profPath)
	cfg.profile = dep
	if err := os.WriteFile(cfg.Deployment, []byte(dep), 0o600); err != nil {
		return runConfig{}, err
	}
	d, err := profile.LoadDeployment(cfg.Deployment)
	if err != nil {
		return runConfig{}, fmt.Errorf("the written deployment config: %w", err)
	}
	loaded, err := profile.LoadProfile(profPath, d)
	if err != nil {
		return runConfig{}, fmt.Errorf("the written profile: %w", err)
	}
	if v.Second {
		if cfg.Second, err = r.writeSecond(dir); err != nil {
			return runConfig{}, fmt.Errorf("the second project's profile: %w", err)
		}
		if _, err := profile.LoadProfile(filepath.Join(cfg.Second, profile.ProfileFileName), d); err != nil {
			return runConfig{}, fmt.Errorf("the second project's written profile: %w", err)
		}
	}
	// Before any server starts, fail a profile the scenario would refuse
	// (issue #351).
	if v.Scripted {
		if err := scenarioProfileCheck(loaded, v, cfg.Handler, cfg.HandlerSocket); err != nil {
			return runConfig{}, fmt.Errorf("the written profile does not fit the scenario: %w", err)
		}
	}
	if v.Mint {
		if err := CheckMintProfile(loaded); err != nil {
			return runConfig{}, fmt.Errorf("the written profile does not fit step 10: %w", err)
		}
	}
	return cfg, nil
}

// readGateProfile reads the profile at path, which release-gate setup wrote.
func readGateProfile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the sandbox profile: %w (run release-gate setup)", err)
	}
	var prof map[string]any
	if err := toml.Unmarshal(raw, &prof); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return prof, nil
}

func writeProfile(path string, prof map[string]any) error {
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(prof); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o600)
}

// claudeProfile is claudeStages with what else a real delivery needs.
func (r *Runner) claudeProfile(prof map[string]any, runner string) error {
	if err := r.claudeStages(prof, runner); err != nil {
		return err
	}
	// The gate's own profile has no gates (the loop would read them from
	// the base branch), but the real delivery needs the required check
	// named, so a delivery never depends on the base branch's rules (#386).
	prof["gates"] = []string{CIStatus}
	// An empty base_branch leaves the host on "main" but makes the worker's
	// workspace fail with "branch name is empty" (escalated worker_lost).
	// That is a product bug (#389; TECHNICAL-SPEC §14 sets the default), so
	// the run profile names it as a workaround until #389 is fixed.
	if b, _ := prof["base_branch"].(string); b == "" {
		prof["base_branch"] = "main"
	}
	return nil
}

// claudeStages puts agent-loop-claude on implement, review and address:
// the local runner runs r.ClaudeHandler, the docker runner runs the command
// inside r.DockerImage. Both read the agent secret from the backend, and the
// daily cap bounds the spend (work plan #274 D6, D7, D10).
func (r *Runner) claudeStages(prof map[string]any, runner string) error {
	if r.AgentVar == "" {
		return fmt.Errorf("no agent credential chosen: store %s", credentialNames())
	}
	stages, _ := prof["stages"].(map[string]any)
	if stages == nil {
		stages = map[string]any{}
		prof["stages"] = stages
	}
	for _, s := range []string{"implement", "review", "address"} {
		st, _ := stages[s].(map[string]any)
		if st == nil {
			st = map[string]any{}
		}
		st["contract"] = contract.Version // gate fixes on (work plan #489 D2)
		handler := "agent-loop-claude"
		cmd := []string{handler, s}
		switch runner {
		case DeliveryLocal:
			if r.ClaudeHandler != "" {
				cmd[0] = r.ClaudeHandler
			}
			st["runner"] = "local"
			delete(st, "image")
		case DeliveryDocker:
			img := r.projectImage
			if img == "" {
				img = r.dockerBase()
			}
			st["runner"] = "docker"
			st["image"] = img
		default:
			return fmt.Errorf("unknown delivery runner %q", runner)
		}
		st["command"] = cmd
		st["agent_secrets"] = []string{r.AgentVar}
		st["time_limit"] = deliveryTimeLimit
		stages[s] = st
	}
	limits, _ := prof["limits"].(map[string]any)
	if limits == nil {
		limits = map[string]any{}
		prof["limits"] = limits
	}
	limits["daily_agent_runs"] = int64(deliveryDailyRuns)
	return nil
}

// The §11.2 step 10 profile (work plan #430 D4, D5).
const (
	// MintSpec is the e2e seed's tiny spec, the step's source of truth.
	MintSpec = "MINT-SPEC.md"
	// MintHoldCapability is what implement, review and address need in the
	// step's profile. No worker of the run has it, so the items materialise
	// makes wait and never start a Claude run.
	MintHoldCapability = "mint-hold"
)

// MintHoldCapabilities are the capabilities of implement, review and
// address in the step-10 profile.
func MintHoldCapabilities() []string { return []string{MintHoldCapability, "agent"} }

// mintStages puts the gate's agent-loop-claude on [stages.mint] with the
// local runner and the agent secret, points source_of_truth at MintSpec, and
// holds the other stages on MintHoldCapability (§11.2 step 10, #430).
func (r *Runner) mintStages(prof map[string]any) error {
	if r.AgentVar == "" {
		return fmt.Errorf("no agent credential chosen: store %s", credentialNames())
	}
	stages, _ := prof["stages"].(map[string]any)
	if stages == nil {
		stages = map[string]any{}
		prof["stages"] = stages
	}
	cmd := []string{"agent-loop-claude", "mint"}
	if r.ClaudeHandler != "" {
		cmd[0] = r.ClaudeHandler
	}
	stages["mint"] = map[string]any{"contract": contract.Version, "command": cmd, "runner": "local",
		"agent_secrets": []string{r.AgentVar}, "time_limit": deliveryTimeLimit}
	for _, s := range []string{"implement", "review", "address"} {
		st, _ := stages[s].(map[string]any)
		if st == nil {
			return fmt.Errorf("the profile has no [stages.%s] to hold", s)
		}
		st["capabilities"] = MintHoldCapabilities()
	}
	prof["source_of_truth"] = []string{MintSpec}
	// The proposal merges on the e2e project's own required check (#386).
	prof["gates"] = []string{CIStatus}
	if b, _ := prof["base_branch"].(string); b == "" {
		prof["base_branch"] = "main"
	}
	return nil
}

// CheckMintProfile fails unless prof is the step-10 profile: agent-loop-claude
// mint with the local runner and an agent credential, MintSpec as the source
// of truth, and implement, review and address held on MintHoldCapability. The
// gate runs it on the profile it writes and the live test on the one it reads.
func CheckMintProfile(prof *profile.Profile) error {
	mint, ok := prof.Stages["mint"]
	if !ok || len(mint.Command) != 2 || !strings.HasSuffix(mint.Command[0], "agent-loop-claude") || mint.Command[1] != "mint" {
		return fmt.Errorf("[stages.mint] runs %v; step 10 needs agent-loop-claude mint", mint.Command)
	}
	if mint.Runner != profile.RunnerLocal {
		return fmt.Errorf("[stages.mint] uses runner %q; step 10 needs %q", mint.Runner, profile.RunnerLocal)
	}
	has := false
	for _, c := range AgentCredentials {
		has = has || slices.Contains(mint.AgentSecrets, c.Var)
	}
	if !has {
		return fmt.Errorf("[stages.mint] has no agent credential in agent_secrets (%v)", mint.AgentSecrets)
	}
	if !slices.Equal(prof.SourceOfTruth, []string{MintSpec}) {
		return fmt.Errorf("source_of_truth is %v; step 10 needs [%q]", prof.SourceOfTruth, MintSpec)
	}
	for _, st := range []string{"implement", "review", "address"} {
		if got := prof.Stages[st].Capabilities; !sameSet(got, MintHoldCapabilities()) {
			return fmt.Errorf("[stages.%s] capabilities are %v; step 10 needs %v, so the items wait", st, got, MintHoldCapabilities())
		}
	}
	if len(prof.Gates) != 1 || prof.Gates[0] != CIStatus {
		return fmt.Errorf("the profile has gates %v; step 10 needs exactly [%q]", prof.Gates, CIStatus)
	}
	return nil
}

// DefaultDockerImage is the docker runner's base image when the gate names
// none (work plan #274 D10).
const DefaultDockerImage = "ghcr.io/mayusuk/agent-loop-base:latest"

// ProjectDockerfile is the e2e seed's project image for the docker runner:
// the base image plus Go (issue #404).
const ProjectDockerfile = "Dockerfile.agent-loop"

// dockerBase is the base image of the docker runner.
func (r *Runner) dockerBase() string {
	if r.DockerImage == "" {
		return DefaultDockerImage
	}
	return r.DockerImage
}

// Step9Zone is step 9's profile timezone (#392).
const Step9Zone = "Etc/UTC"

// Step9Lead is how long after the gate writes step 9's config 00:00 of the
// project's day falls: "within a few minutes" (#392). The test needs at
// least 7 minutes (its four scripted agent runs take one or two), and the
// server's start and the test's own setup take up to the rest (D10).
const Step9Lead = 10 * time.Minute

// Step9ClockOffset is the live test clock for step 9 (TECHNICAL-SPEC §14,
// #392): the offset that puts 00:00 in Step9Zone, counted with it, Step9Lead
// after now, so no run waits for a real midnight. It is whole seconds and
// between -Step9Lead and 24h - Step9Lead.
func Step9ClockOffset(now time.Time) time.Duration {
	now = now.Truncate(time.Second)
	l := now.UTC()
	midnight := time.Date(l.Year(), l.Month(), l.Day()+1, 0, 0, 0, 0, time.UTC)
	return midnight.Sub(now) - Step9Lead
}

// AgentCredential is one way tier 4's agent signs in: the variable
// agent-loop-claude reads and the backend secret that holds it.
type AgentCredential struct{ Var, Secret string }

// AgentCredentials are the alternatives for tier 4's agent credential, in
// the order the gate prefers them (work plan #300 D1): a Claude subscription
// token from `claude setup-token`, else an Anthropic API key. They are not in
// SecretNames, because only one is required.
var AgentCredentials = []AgentCredential{
	{Var: "CLAUDE_CODE_OAUTH_TOKEN", Secret: "claude_code_oauth_token"},
	{Var: "ANTHROPIC_API_KEY", Secret: "anthropic_api_key"},
}

func credentialNames() string {
	var n []string
	for _, c := range AgentCredentials {
		n = append(n, c.Secret)
	}
	return strings.Join(n, " or ")
}

// ChooseAgentCredential returns the variable tier 4 passes the agent: the
// first of AgentCredentials whose secret is stored, and "" when none is.
func ChooseAgentCredential(ctx context.Context, get func(ctx context.Context, name string) (string, error)) string {
	for _, c := range AgentCredentials {
		if v, err := get(ctx, c.Secret); err == nil && v != "" {
			return c.Var
		}
	}
	return ""
}

// CheckSecrets reads every secret the gate needs through get and lists
// the missing ones, never their values. Of the agent credentials one is
// enough; when none is stored the error names all of them.
func CheckSecrets(ctx context.Context, get func(ctx context.Context, name string) (string, error)) error {
	var missing []string
	for _, n := range SecretNames {
		if v, err := get(ctx, n); err != nil || v == "" {
			missing = append(missing, n)
		}
	}
	if ChooseAgentCredential(ctx, get) == "" {
		missing = append(missing, credentialNames())
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing secrets: %s (docs/LIVE-SCENARIO.md, \"Secrets\")", strings.Join(missing, ", "))
	}
	return nil
}

// SecretValues reads every secret the gate uses through get, for scrubbing:
// each value, and each line of a multi-line one such as a private key (a
// key's body must never pass as only a header is redacted, D10).
func SecretValues(ctx context.Context, get func(ctx context.Context, name string) (string, error)) []string {
	var out []string
	names := slices.Clone(SecretNames)
	for _, c := range AgentCredentials {
		names = append(names, c.Secret)
	}
	for _, n := range names {
		v, err := get(ctx, n)
		if err != nil || v == "" {
			continue
		}
		out = append(out, v)
		for _, l := range strings.Split(v, "\n") {
			if l = strings.TrimSpace(l); len(l) >= 6 {
				out = append(out, l)
			}
		}
	}
	return out
}

// SecretNames are the secrets every run needs (docs/LIVE-SCENARIO.md). Tier
// 4's agent credential is one of AgentCredentials instead.
var SecretNames = []string{
	"github-app/coder/app_id", "github-app/coder/private_key",
	"github-app/reviewer/app_id", "github-app/reviewer/private_key",
	"github-app/loop/app_id", "github-app/loop/private_key",
	"gate/owner_token", "gate/human_token", "gate/bot_token",
}

// SharedIdentityRefs are the secret references of the three apps, which the
// gate stores once for every repository it uses (SecretNames). A clone's own
// profile may name per-project refs, as `agent-loop init` writes them.
var SharedIdentityRefs = map[string]string{
	"coder": "secret://github-app/coder", "reviewer": "secret://github-app/reviewer", "loop": "secret://github-app/loop",
}

// setSharedIdentities points the profile's identities at SharedIdentityRefs
// and keeps its owners (issue #309).
func setSharedIdentities(prof map[string]any) {
	ids, _ := prof["identities"].(map[string]any)
	if ids == nil {
		ids = map[string]any{}
		prof["identities"] = ids
	}
	for role, ref := range SharedIdentityRefs {
		ids[role] = ref
	}
}

// UseSharedIdentities rewrites the [identities] coder, reviewer and loop
// lines of the profile at path to SharedIdentityRefs and leaves the rest of
// the file as it is, so `agent-loop init` and `init --check` read and store
// the apps where the gate keeps them. It adds a missing line or block, keeps
// the owners, and does not touch a file that is already right (issue #309 D2).
func UseSharedIdentities(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out := rewriteIdentities(string(raw))
	if out == string(raw) {
		return nil
	}
	return os.WriteFile(path, []byte(out), 0o600)
}

var (
	tableLine = regexp.MustCompile(`^\s*\[+[^\]]+\]+\s*(#.*)?$`)
	roleLine  = regexp.MustCompile(`^(\s*(coder|reviewer|loop)\s*=)`)
)

func rewriteIdentities(src string) string {
	lines := strings.Split(src, "\n")
	var out []string
	in, found := false, false
	seen := map[string]bool{}
	flush := func() {
		for _, role := range []string{"coder", "reviewer", "loop"} {
			if !seen[role] {
				out = append(out, fmt.Sprintf("%s = %q", role, SharedIdentityRefs[role]))
			}
		}
	}
	for _, l := range lines {
		if tableLine.MatchString(l) {
			if in {
				flush()
			}
			in = strings.TrimSpace(strings.SplitN(l, "#", 2)[0]) == "[identities]"
			found = found || in
		} else if m := roleLine.FindStringSubmatch(l); in && m != nil {
			seen[m[2]] = true
			l = fmt.Sprintf("%s %q", m[1], SharedIdentityRefs[m[2]])
		}
		out = append(out, l)
	}
	if in {
		// The block ran to the end of the file; keep a trailing newline last.
		if n := len(out); n > 0 && out[n-1] == "" {
			out = out[:n-1]
			flush()
			out = append(out, "")
		} else {
			flush()
		}
	}
	if !found {
		if n := len(out); n > 0 && out[n-1] == "" {
			out = out[:n-1]
		}
		out = append(out, "[identities]")
		flush()
		out = append(out, "")
	}
	return strings.Join(out, "\n")
}

// CheckConfig writes a deployment config for `init --check` on the clone at
// base: the same secrets and settings as PlainConfig, but with the project
// registered under the clone's own profile (base), not the generated one.
// init refuses a name registered for another profile, and with no
// registration it counts "register project" as drift and exits 1 (issue
// #309, review R1). init checks the clone's own profile, registered by its
// absolute path (issue #316).
func (r *Runner) CheckConfig(ctx context.Context, name, base string) (string, error) {
	cfg, err := r.writeConfig(ctx, name, base, Variant{})
	if err != nil {
		return "", err
	}
	d, err := profile.LoadDeployment(cfg.Deployment)
	if err != nil {
		return "", err
	}
	names := d.ProjectNames()
	if len(names) != 1 {
		return "", fmt.Errorf("expected one project, found %v", names)
	}
	i := strings.Index(cfg.profile, "\n[projects.")
	if i < 0 {
		return "", fmt.Errorf("the deployment config registers no project")
	}
	// init resolves the clone's profile to an absolute path and refuses a
	// registration under any other string (issue #316).
	abs, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	text := cfg.profile[:i] + fmt.Sprintf("\n[projects.%q]\nprofile = %q\n", names[0], abs)
	path := filepath.Join(filepath.Dir(cfg.Deployment), "deployment-check.toml")
	return path, os.WriteFile(path, []byte(text), 0o600)
}

// StarterProfile is the profile the gate writes into a fresh clone of a
// repository before `agent-loop init` runs there: init keeps an existing
// profile and reads its identity refs, so the apps are looked up, and stored,
// under SharedIdentityRefs rather than per-project names (issue #309 D2).
// The handlers are the starter ones, as init would write them.
func StarterProfile(repo, login, id string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by the release gate before agent-loop init; init keeps it as it is.\n")
	fmt.Fprintf(&b, "[tracker]\nrepo = %q\n\n[code_host]\nrepo = %q\n\n", repo, repo)
	fmt.Fprintf(&b, "[identities]\ncoder    = %q\nreviewer = %q\nloop     = %q\nowners   = [{ login = %q, id = %s }]\n",
		SharedIdentityRefs["coder"], SharedIdentityRefs["reviewer"], SharedIdentityRefs["loop"], login, id)
	for _, st := range []string{"implement", "review", "address"} {
		fmt.Fprintf(&b, "\n[stages.%s]\ncommand  = [\"agent-loop-claude\", %q]\ncontract = %q\n", st, st, contract.Version)
	}
	return b.String()
}

// PlainConfig writes a deployment config for the profile at base, with the
// profile unchanged, for the preflight's init and project checks. It
// returns the deployment config's path and the project's name.
func (r *Runner) PlainConfig(ctx context.Context, name, base string) (deployment, project string, err error) {
	cfg, err := r.writeConfig(ctx, name, base, Variant{})
	if err != nil {
		return "", "", err
	}
	d, err := profile.LoadDeployment(cfg.Deployment)
	if err != nil {
		return "", "", err
	}
	names := d.ProjectNames()
	if len(names) != 1 {
		return "", "", fmt.Errorf("expected one project, found %v", names)
	}
	return cfg.Deployment, names[0], nil
}

// scenarioProfileCheck is a variable so a test can make the check fail.
var scenarioProfileCheck = CheckScenarioProfile

// CheckScenarioProfile reports what is wrong with a scripted tier 3 profile.
// It is the one copy of the scenario's profile checks (docs/LIVE-SCENARIO.md
// §3): the live scenario test calls it too.
func CheckScenarioProfile(prof *profile.Profile, v Variant, handler, socket string) error {
	// The review stage needs the Variant's capabilities, or the default
	// (TECHNICAL-SPEC §6.4) when it names none (#357).
	want := v.ReviewCapabilities
	if len(want) == 0 {
		want = profile.DefaultCapabilities
	}
	if got := prof.Stages["review"].Capabilities; !sameSet(got, want) {
		return fmt.Errorf("[stages.review] capabilities are %v; the scenario needs %v", got, want)
	}
	for _, st := range []string{"implement", "review", "address"} {
		sc := prof.Stages[st]
		if !slices.Equal(sc.Command, []string{handler, socket}) || sc.Runner != profile.RunnerLocalUnsandboxed {
			return fmt.Errorf("stage %s runs %v with runner %q; the scenario needs [%q %q] and %q", st, sc.Command, sc.Runner, handler, socket, profile.RunnerLocalUnsandboxed)
		}
	}
	if len(prof.Gates) != 1 || prof.Gates[0] != CIStatus {
		return fmt.Errorf("the profile has gates %v; the scenario needs exactly [%q]", prof.Gates, CIStatus)
	}
	if prof.WIP != 2 || prof.MaxRounds != 3 || prof.ResumeRounds != 1 || prof.BlockingThreshold != 4 || prof.AddressThreshold != 1 {
		return fmt.Errorf("wip %d, max_rounds %d, resume_rounds %d, blocking_threshold %d, address_threshold %d; the scenario needs 2, 3, 1, 4, 1", prof.WIP, prof.MaxRounds, prof.ResumeRounds, prof.BlockingThreshold, prof.AddressThreshold)
	}
	switch n := prof.Limits.DailyAgentRuns; {
	case v.Step9 && n != Step9Limit:
		return fmt.Errorf("step 9 needs limits.daily_agent_runs = %d, not %d", Step9Limit, n)
	case !v.Step9 && n != 0 && n < 100:
		return fmt.Errorf("steps 1 to 8 need limits.daily_agent_runs of at least 100 (or none), not %d", n)
	}
	return nil
}

// sameSet reports whether a and b hold the same strings, ignoring order and
// duplicates.
func sameSet(a, b []string) bool {
	return slices.Equal(setOf(a), setOf(b))
}

func setOf(s []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(s)))
}
