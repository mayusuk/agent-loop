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

	"github.com/mayusuk/agent-loop/internal/profile"
)

// runConfig is one run's written configuration.
type runConfig struct {
	Deployment    string
	Socket        string
	Handler       string
	HandlerSocket string
	profile       string
	// Wait is how long to wait before the run so step 9's timing holds.
	Wait time.Duration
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

// Step 9's daily limit (docs/LIVE-SCENARIO.md §3).
const step9Limit = 4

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
	raw, err := os.ReadFile(base)
	if err != nil {
		return runConfig{}, fmt.Errorf("the sandbox profile: %w (run release-gate setup)", err)
	}
	var prof map[string]any
	if err := toml.Unmarshal(raw, &prof); err != nil {
		return runConfig{}, fmt.Errorf("%s: %w", base, err)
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
				st = map[string]any{"contract": "1.0"}
			}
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
		if err := r.claudeStages(prof, v.Claude); err != nil {
			return runConfig{}, err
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
		zone, wait := Step9Zone(r.now())
		cfg.Wait = wait
		limits, _ := prof["limits"].(map[string]any)
		if limits == nil {
			limits = map[string]any{}
			prof["limits"] = limits
		}
		limits["daily_agent_runs"] = int64(step9Limit)
		prof["timezone"] = zone
	}
	var pb bytes.Buffer
	if err := toml.NewEncoder(&pb).Encode(prof); err != nil {
		return runConfig{}, err
	}
	profPath := filepath.Join(dir, "profile.toml")
	if err := os.WriteFile(profPath, pb.Bytes(), 0o600); err != nil {
		return runConfig{}, err
	}
	project := "sandbox"
	if repo, _ := prof["code_host"].(map[string]any); repo != nil {
		if s, _ := repo["repo"].(string); s != "" {
			project = path.Base(s)
		}
	}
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
	// Before any wait (step 9's is 35 minutes), fail a profile the scenario
	// would refuse (issue #351).
	if v.Scripted {
		if err := scenarioProfileCheck(loaded, v, cfg.Handler, cfg.HandlerSocket); err != nil {
			return runConfig{}, fmt.Errorf("the written profile does not fit the scenario: %w", err)
		}
	}
	return cfg, nil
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
			st = map[string]any{"contract": "1.0"}
		}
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
			img := r.DockerImage
			if img == "" {
				img = "ghcr.io/mayusuk/agent-loop-base:latest"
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

// Step9Zone picks the timezone for step 9 (release-gate plan D8): an
// Etc/GMT zone in which the next 00:00 falls 30 to 40 minutes after the
// step starts, which is inside the required 25 to 40 and leaves up to 10
// minutes for the test's own setup (it needs 20). Such a midnight is on the
// hour, so unless the start minute is 20 to 30 the run first waits; wait is
// that time (at most 49 minutes) and is zero when a zone fits now.
func Step9Zone(now time.Time) (zone string, wait time.Duration) {
	now = now.Truncate(time.Minute)
	for w := time.Duration(0); w <= time.Hour; w += time.Minute {
		for h := -12; h <= 14; h++ {
			name := fmt.Sprintf("Etc/GMT%+d", h)
			if h == 0 {
				name = "Etc/UTC"
			}
			loc, err := time.LoadLocation(name)
			if err != nil {
				continue
			}
			if d := untilMidnight(now.Add(w), loc); d >= 30*time.Minute && d <= 40*time.Minute {
				return name, w
			}
		}
	}
	return "Etc/UTC", 0 // unreachable: every hour has a zone with midnight at it
}

func untilMidnight(t time.Time, loc *time.Location) time.Duration {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day()+1, 0, 0, 0, 0, loc).Sub(t)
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
// #309, review R1). init checks the clone's own profile.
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
	text := cfg.profile[:i] + fmt.Sprintf("\n[projects.%q]\nprofile = %q\n", names[0], base)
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
		fmt.Fprintf(&b, "\n[stages.%s]\ncommand  = [\"agent-loop-claude\", %q]\ncontract = \"1.0\"\n", st, st)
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
	hasCap := slices.Contains(prof.Stages["review"].Capabilities, "x")
	if want := len(v.ReviewCapabilities) > 0; want != hasCap {
		return fmt.Errorf("[stages.review] capability x is %v, the variant needs %v", hasCap, want)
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
	if prof.WIP != 2 || prof.MaxRounds != 3 || prof.ResumeRounds != 1 || prof.BlockingThreshold != 4 {
		return fmt.Errorf("wip %d, max_rounds %d, resume_rounds %d, blocking_threshold %d; the scenario needs 2, 3, 1, 4", prof.WIP, prof.MaxRounds, prof.ResumeRounds, prof.BlockingThreshold)
	}
	switch n := prof.Limits.DailyAgentRuns; {
	case v.Step9 && n != step9Limit:
		return fmt.Errorf("step 9 needs limits.daily_agent_runs = %d, not %d", step9Limit, n)
	case !v.Step9 && n != 0 && n < 100:
		return fmt.Errorf("steps 1 to 8 need limits.daily_agent_runs of at least 100 (or none), not %d", n)
	}
	return nil
}
