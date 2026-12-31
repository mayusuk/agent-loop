package releasegate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/mayusuk/agent-loop/internal/profile" // step 9's zone (Etc/UTC) must load on a host without zoneinfo
)

// The tier definitions and the runner behind `release-gate run`
// (TECHNICAL-SPEC §14, release-gate plan T4). Every process and service is
// behind a hook, so the tests use fake `go test -json` output and a fake
// server command.

// Test statuses.
const (
	Pass = "pass"
	Fail = "fail"
	Skip = "skip"
)

// Run is one `go test` invocation, with the server it needs.
type Run struct {
	Name    string
	Pkg     string
	Pattern string // the -run pattern, anchored
	// Expect lists the top-level tests that must run and pass, so a
	// pattern that matches nothing, or a test that skips, fails the tier.
	Expect  []string
	Timeout time.Duration
	// Variant is the profile the run's server and test use; nil means no
	// server (tiers 1 and 2).
	Variant *Variant
	// Delivery is true for a run whose test writes a delivery report
	// (tier 4): the runner reads it into the tier's result.
	Delivery bool
	// Sub names the run within its tier ("local", "docker" in tier 4), so
	// `--tiers 4local` can run it as its own Actions job (work plan #274 D12).
	Sub string
	// Retry resets a failed run and runs it once more, as every tier 3 run
	// is: tier 4's step-10 run is a §11.2 run too (TECHNICAL-SPEC §14, work
	// plan #430 D7).
	Retry bool
	// Projects is true for the run of §11.3 step 12, whose test writes a
	// ProjectsRun: the runner reads it into the tier's result (#671).
	Projects bool
	// ResetAfter resets the repositories right after the run too, whether it
	// passed or failed, for a run that no later reset follows (#671 D5).
	ResetAfter bool
}

// Variant is how a run's profile differs from the one `agent-loop init`
// wrote.
type Variant struct {
	// Scripted points every stage at the scripted handler.
	Scripted bool
	// Step9 sets the small daily limit, Etc/UTC and the live test clock (#392).
	Step9 bool
	// ReviewCapabilities are put on [stages.review] (§11.2).
	ReviewCapabilities []string
	// Claude puts agent-loop-claude on implement, review and address, with
	// the named runner ("local" or "docker"), the agent secret and the
	// daily cap (tier 4, release-gate plan D7, D13).
	Claude string
	// E2E uses the e2e project's profile, not the sandbox's.
	E2E bool
	// Mint puts agent-loop-claude on [stages.mint] with the local runner and
	// the agent secret, points source_of_truth at MintSpec, and makes the
	// other stages need MintHoldCapability, which no worker of the run has
	// (§11.2 step 10, work plan #430 D4).
	Mint bool
	// Second also writes a profile for the sandbox, with the same stages, as a
	// second project that isn't registered (§11.3 step 12, #671).
	Second bool
}

// Tier 4's profile (work plan #274 D7).
const (
	deliveryDailyRuns = 60
	deliveryTimeLimit = "30m"
	// Delivery runners.
	DeliveryLocal  = "local"
	DeliveryDocker = "docker"
	// SubMint is tier 4's third run, §11.2 step 10 with the real mint
	// (`--tiers 4mint`, work plan #430 D1).
	SubMint = "mint"
	// SubProjects is tier 4's fourth run, §11.3 step 12 (`--tiers 4projects`,
	// work plan #671 D1).
	SubProjects = "projects"
	// SubGateFix is tier 3's gate fix run (`--tiers 3gatefix`, work plan
	// #489 D5).
	SubGateFix = "gatefix"
	// mintTimeout bounds the step-10 run: one mint (with its fix pass), the
	// proposal's ci, and materialise.
	mintTimeout = 90 * time.Minute
	// projectsTimeout bounds the step-12 run: one issue within the delivery's
	// deadline (40 minutes), after the time to its first run, init and the pause.
	projectsTimeout = 75 * time.Minute
	// deliveryTimeout bounds one tier-4 run: three issues, each with one
	// retry, within the issue deadline the test defaults to. One run's worst
	// case is 3 issues x 2 attempts x (40m deadline + 10m settle) = 5h, so it
	// fits one 6-hour Actions job (work plan #274 D12).
	deliveryTimeout = 5*time.Hour + 30*time.Minute
)

// DeliveryAttempt is one filing of a seed issue in tier 4.
type DeliveryAttempt struct {
	Item     string        `json:"item"`
	Merged   bool          `json:"merged"`
	Rounds   int           `json:"rounds"`
	Duration time.Duration `json:"duration_ns"`
	Failures []string      `json:"failures,omitempty"`
}

// DeliveryIssue is a seed issue and every attempt at it.
type DeliveryIssue struct {
	Title    string            `json:"title"`
	Passed   bool              `json:"passed"`
	Attempts []DeliveryAttempt `json:"attempts"`
}

// DeliveryRun is tier 4 under one runner.
type DeliveryRun struct {
	Runner string          `json:"runner"`
	Issues []DeliveryIssue `json:"issues"`
}

// Tier is a named list of runs. Tier 0 has Checks instead.
type Tier struct {
	N    int
	Name string
	Runs []Run
}

// Timeouts per run, from docs/LIVE-SCENARIO.md.
const (
	tierTemporalTimeout    = 30 * time.Minute
	tierConformanceTimeout = time.Hour
	scenarioTimeout        = 12 * time.Hour
	scenarioShortTimeout   = 4 * time.Hour
	// gateFixTimeout bounds the gate fix run: one item through checking, a
	// gate fix, a review and the merge.
	gateFixTimeout = time.Hour
)

// Tiers returns the tiers this version runs, in order: 0 (preflight, whose
// checks the caller supplies), 1, 2, 3 and 4.
func Tiers() []Tier {
	return []Tier{
		{N: 0, Name: "preflight"},
		{N: 1, Name: "temporal", Runs: []Run{{
			Name: "temporal", Pkg: "./internal/workflows", Pattern: "^TestLiveTemporal_(DevServer|ComposeStack|CapableHostWait|Upgrade|FR12AC5_MovedItemRunsOnTheNewBuild)$",
			// From 0.5.0 the upgrade from the previous release, and the
			// move of a pinned item to the new build (work plan #531 D8).
			Expect: []string{"TestLiveTemporal_DevServer", "TestLiveTemporal_ComposeStack", "TestLiveTemporal_CapableHostWait",
				"TestLiveTemporal_Upgrade", "TestLiveTemporal_FR12AC5_MovedItemRunsOnTheNewBuild"},
			Timeout: tierTemporalTimeout,
		}}},
		{N: 2, Name: "github adapter", Runs: []Run{{
			Name: "conformance", Pkg: "./internal/adapters/github", Pattern: "^TestLiveConformance$",
			Expect: []string{"TestLiveConformance"}, Timeout: tierConformanceTimeout,
		}}},
		{N: 3, Name: "scenario", Runs: []Run{
			{Name: "11.1 steps 1-8", Pkg: "./cmd/agent-loop", Pattern: "^TestScenario11_1_Live$", Expect: []string{"TestScenario11_1_Live"},
				Timeout: scenarioTimeout, Variant: &Variant{Scripted: true}},
			{Name: "11.1 step 9", Pkg: "./cmd/agent-loop", Pattern: "^TestScenario11_1_Live_Step9$", Expect: []string{"TestScenario11_1_Live_Step9"},
				Timeout: scenarioShortTimeout, Variant: &Variant{Scripted: true, Step9: true}},
			{Name: "11.2", Pkg: "./cmd/agent-loop", Pattern: "^TestScenario11_2_Live$", Expect: []string{"TestScenario11_2_Live"},
				Timeout: scenarioShortTimeout, Variant: &Variant{Scripted: true, ReviewCapabilities: ScenarioReviewCapabilities()}},
			// Gates before review and a gate fix (plan #481 T8, work plan
			// #489 D4), runnable alone as `--tiers 3gatefix`.
			{Name: "gate fix", Pkg: "./cmd/agent-loop", Pattern: "^TestScenario_GateFix_Live$", Expect: []string{"TestScenario_GateFix_Live"},
				Timeout: gateFixTimeout, Variant: &Variant{Scripted: true}, Sub: SubGateFix},
		}},
		{N: 4, Name: "real delivery", Runs: []Run{
			{Name: "real delivery, local runner", Pkg: "./cmd/agent-loop", Pattern: "^TestRealDelivery_Live$/^LocalRunner$",
				Expect: []string{"TestRealDelivery_Live/LocalRunner"}, Timeout: deliveryTimeout, Delivery: true, Sub: DeliveryLocal,
				Variant: &Variant{Claude: DeliveryLocal, E2E: true}},
			{Name: "real delivery, docker runner", Pkg: "./cmd/agent-loop", Pattern: "^TestRealDelivery_Live$/^DockerRunner$",
				Expect: []string{"TestRealDelivery_Live/DockerRunner"}, Timeout: deliveryTimeout, Delivery: true, Sub: DeliveryDocker,
				Variant: &Variant{Claude: DeliveryDocker, E2E: true}},
			// Last, so the delivery runs start from the seed (#430 D1).
			{Name: "real mint, 11.2 step 10", Pkg: "./cmd/agent-loop", Pattern: "^TestScenario11_2_Live_Step10$",
				Expect: []string{"TestScenario11_2_Live_Step10"}, Timeout: mintTimeout, Sub: SubMint, Retry: true,
				Variant: &Variant{Mint: true, E2E: true}},
			// The only run that uses both repositories (#671).
			{Name: "several projects, 11.3 step 12", Pkg: "./cmd/agent-loop", Pattern: "^TestScenario11_3_Live_Step12$",
				Expect: []string{"TestScenario11_3_Live_Step12"}, Timeout: projectsTimeout, Sub: SubProjects, Retry: true,
				Projects: true, ResetAfter: true, Variant: &Variant{Claude: DeliveryLocal, E2E: true, Second: true}},
		}},
	}
}

// AllTiers are every tier, the ones a major release needs (release-gate
// plan D3, #392).
var AllTiers = []int{0, 1, 2, 3, 4}

// The release kinds (TECHNICAL-SPEC §14, #392).
const (
	ReleaseMajor = "major"
	ReleaseMinor = "minor"
)

// ReleaseKind reads `--release`: "major", "minor", or a tag vX.Y.Z, which
// is major when X >= 1 and Y and Z are 0, and minor otherwise (so every
// v0.Y.0 is minor).
func ReleaseKind(s string) (string, error) {
	switch s {
	case ReleaseMajor, ReleaseMinor:
		return s, nil
	}
	m := tagRE.FindStringSubmatch(s)
	if m == nil {
		return "", fmt.Errorf("%q is not a release kind (major, minor) or a tag vX.Y.Z", s)
	}
	if strings.TrimLeft(m[1], "0") != "" && strings.TrimLeft(m[2], "0") == "" && strings.TrimLeft(m[3], "0") == "" {
		return ReleaseMajor, nil
	}
	return ReleaseMinor, nil
}

// TiersFor is the tiers a release kind needs: every tier for a major
// release, and tiers 0, 1, 2 and 4 for a minor one. An empty kind, as in a
// result written before #392, is major.
func TiersFor(kind string) []int {
	if kind == ReleaseMinor {
		return []int{0, 1, 2, 4}
	}
	return slices.Clone(AllTiers)
}

// TestResult is one test's outcome.
type TestResult struct {
	Package  string        `json:"package"`
	Name     string        `json:"name"`
	Status   string        `json:"status"`
	Duration time.Duration `json:"duration_ns"`
	// Detail is the skip reason or the failure's last output, scrubbed.
	Detail string `json:"detail,omitempty"`
}

// TierResult is one tier's outcome.
type TierResult struct {
	N        int           `json:"tier"`
	Name     string        `json:"name"`
	Status   string        `json:"status"` // pass or fail
	Duration time.Duration `json:"duration_ns"`
	Tests    []TestResult  `json:"tests"`
	Failure  string        `json:"failure,omitempty"`
	// Delivery is tier 4's per-issue record (work plan #274 D8).
	Delivery []DeliveryRun `json:"delivery,omitempty"`
	// Projects is what tier 4's run of §11.3 step 12 saw (#671 D4).
	Projects *ProjectsRun `json:"projects,omitempty"`
	// Logs are the files kept from the tier's runs (server, Temporal and
	// worker logs, the go test output), as paths relative to the report's
	// directory (issue #359).
	Logs []string `json:"logs,omitempty"`
	// Retried holds the failed first attempt of every tier 3 run, and of
	// tier 4's step-10 and step-12 runs, that was reset and run once more (#392,
	// #430 D7, #671 D6). Tests holds the second attempt's.
	Retried []RunAttempt `json:"retried,omitempty"`
}

// RunAttempt is a failed first attempt of a run that was retried.
type RunAttempt struct {
	Run     string       `json:"run"`
	Failure string       `json:"failure"`
	Tests   []TestResult `json:"tests"`
	// Resets are the reset's lines before the second attempt.
	Resets []string `json:"resets,omitempty"`
	// Projects is what a failed step-12 run saw, as far as it got (#671 D4).
	Projects *ProjectsRun `json:"projects,omitempty"`
}

// RetryTier is the tier whose failed runs are retried once (#392); a run
// of another tier is retried when it sets Retry.
const RetryTier = 3

// Result is what a run writes to release-gate-result.json.
type Result struct {
	Commit   string            `json:"commit"`
	Tools    map[string]string `json:"tools"`
	Started  time.Time         `json:"started"`
	Duration time.Duration     `json:"duration_ns"`
	Tiers    []TierResult      `json:"tiers"`
	// Resets records the reset of every gate repository: the run's first
	// reset, then one more before each later live tier, its lines prefixed
	// "before tier N: " (TECHNICAL-SPEC §14, issues #330 and #380), and the one
	// after a run with ResetAfter.
	Resets []string `json:"resets,omitempty"`
	// Release is the release kind the run was for (major or minor, #392);
	// empty in a result written before it, which counts as major.
	Release string `json:"release,omitempty"`
	// Complete is true when every tier the release needs ran; a --tiers
	// subset never is. Passed is Complete with every tier passing: the only
	// value the commit status may use (T6).
	Complete bool `json:"complete"`
	// Subs limits a tier's runs to those whose Sub is listed (tier 3
	// "gatefix", tier 4 "local", "docker", "mint", "projects"), in the tiers they belong
	// to; empty runs them all. A limited run is never Complete.
	Subs []string `json:"subs,omitempty"`
	// Dirty is true when the work tree had uncommitted changes: what ran is
	// not the recorded commit, so the run is never Passed (D12).
	Dirty        bool   `json:"dirty,omitempty"`
	Passed       bool   `json:"passed"`
	FirstFailure string `json:"first_failure,omitempty"`
}

// ServerSpec is one server start.
type ServerSpec struct {
	// Temporal is the address of this run's own Temporal server (D9).
	Temporal string
	Config   string
	Log      string
	Socket   string
	Env      []string
	// Started, when set, is told the server's process ID.
	Started func(pid int)
}

// Runner runs the tiers.
type Runner struct {
	// Dir is where each run's configs and logs go; it must be short enough
	// for a Unix socket path.
	Dir string
	// Base is the profile `agent-loop init` wrote in the sandbox clone.
	Base string
	// E2EBase is the same for the e2e project's clone (tier 4).
	E2EBase string
	// ClaudeHandler is the agent-loop-claude binary the local runner runs;
	// DockerImage is the image the docker runner uses (work plan #274 D10).
	ClaudeHandler string
	DockerImage   string
	// ProjectImage, when set, builds the e2e project's image from the base
	// image (DockerImage) and returns its reference; the docker runner's
	// stages name it, so a handler has the project's toolchain (TECHNICAL-SPEC
	// T10, issue #404). It is built once, before the first docker run.
	ProjectImage func(ctx context.Context, base string) (string, error)
	projectImage string
	// StartTemporal starts a fresh, empty Temporal dev server for one
	// server run and returns its address and stop function (D9). A
	// ProjectWorkflow outlives its server, so a shared Temporal would keep
	// the first run's profile for every later run.
	StartTemporal func(ctx context.Context, dir string) (addr string, stop func() error, err error)
	// Subs limits a tier to the runs whose Sub is listed (tier 3 "gatefix";
	// tier 4 "local", "docker", "mint", "projects"): a tier none of them belongs to runs
	// in full. Empty runs them all. A limited run is never Complete.
	Subs []string
	// Release is the release kind (ReleaseMajor, ReleaseMinor): a run with
	// no subset runs TiersFor(Release). Empty is major (#392).
	Release string
	// Filter narrows tier 2 to the conformance cases whose name matches this
	// regular expression (go test's -run syntax for a subtest), to rerun a
	// few live cases cheaply. A filtered run is never Complete (#339 D5).
	Filter string
	// Dirty is true when the work tree has uncommitted changes.
	Dirty bool
	// Secrets says where the servers read the apps' keys.
	Secrets SecretsSource
	// AgentVar is the variable tier 4's agent_secrets lists, chosen from
	// AgentCredentials by ChooseAgentCredential (work plan #300 D1).
	AgentVar string

	// Reset resets every gate repository and returns one line per
	// repository for the report. Execute calls it once, before tier 0 when
	// the run includes any live tier, so a run never starts on what an earlier
	// run or a failed case left behind (issue #330).
	Reset func(ctx context.Context) ([]string, error)

	// RunsDir is the worker's results directory, one directory per handler
	// run (input.json, result.json, run.log): the workers the live tests
	// start use the default workspace root. When it and LogDir are set,
	// the output of every handler run that did not end done is kept with
	// the run's logs (issue #404).
	RunsDir string

	// LogDir, when set, is where each live run's logs are kept, in a
	// directory per run: the run directory is removed when the gate ends.
	// LogRel is LogDir's path relative to the report's directory, as the
	// report names the files.
	LogDir, LogRel string
	logs           []string

	// Checks are tier 0's checks, in order. The server start is added.
	Checks []Check
	// GoTest runs `go test -json` for a run and returns its output, which it
	// returns even when the tests fail.
	GoTest func(ctx context.Context, r Run, env []string) ([]byte, error)
	// StartServer starts the server and returns its stop function.
	StartServer func(ctx context.Context, s ServerSpec) (stop func() error, err error)
	// Env returns the credentials the live tests read, issued fresh.
	Env func(ctx context.Context, tier int) ([]string, error)
	// Secrets values to scrub from everything recorded, and the clock.
	Scrub []string
	Now   func() time.Time
	Out   io.Writer
}

// Check is one named preflight check.
type Check struct {
	Name string
	Do   func(ctx context.Context) error
}

// SecretsSource is the deployment config's secrets section.
type SecretsSource struct {
	Backend string // "keychain" or "envfile"
	Path    string
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) say(format string, a ...any) {
	if r.Out != nil {
		fmt.Fprintf(r.Out, format+"\n", a...)
	}
}

// Execute runs the tiers in order, stopping at the first failed one. A
// subset of tiers (nil means the tiers the release needs) is never Complete.
func (r *Runner) Execute(ctx context.Context, subset []int, commit string, tools map[string]string) Result {
	res := Result{Commit: commit, Tools: tools, Started: r.now(), Release: r.Release}
	if res.Release == "" {
		res.Release = ReleaseMajor
	}
	need := TiersFor(res.Release)
	run := subset
	if run == nil {
		run = need
	}
	ran := map[int]bool{}
	// A run with any live tier (1 to 4) resets the repositories first, before
	// tier 0: tier 0's init --check counts a missing ruleset as drift, and the
	// reset is what repairs it. A tier 0 only run changes nothing.
	skipRest, liveRan := false, false
	for _, t := range Tiers() {
		if t.N > 0 && containsInt(run, t.N) && r.Reset != nil {
			lines, err := r.Reset(ctx)
			res.Resets = lines
			if err != nil {
				res.FirstFailure = "reset before the run: " + r.scrub(err.Error())
				skipRest = true
			}
			break
		}
	}
	for _, t := range Tiers() {
		if skipRest {
			break
		}
		if !containsInt(run, t.N) {
			continue
		}
		// A live tier leaves items, PRs and branches behind (tier 2's
		// conformance items took tier 3's WIP slots, issue #380), so every
		// live tier after the first starts from a fresh reset too.
		if t.N > 0 && liveRan && r.Reset != nil {
			lines, err := r.Reset(ctx)
			for _, l := range lines {
				res.Resets = append(res.Resets, fmt.Sprintf("before tier %d: %s", t.N, l))
			}
			if err != nil {
				res.FirstFailure = fmt.Sprintf("reset before tier %d: %s", t.N, r.scrub(err.Error()))
				break
			}
		}
		if t.N > 0 {
			liveRan = true
		}
		r.say("tier %d: %s", t.N, t.Name)
		tr := r.runTier(ctx, t, &res.Resets)
		r.say("tier %d: %s (%s)", t.N, tr.Status, tr.Duration.Round(time.Second))
		res.Tiers = append(res.Tiers, tr)
		if tr.Status == Pass {
			ran[t.N] = true
			continue
		}
		res.FirstFailure = fmt.Sprintf("tier %d (%s): %s", t.N, t.Name, tr.Failure)
		break
	}
	res.Complete = subset == nil && len(r.Subs) == 0 && r.Filter == ""
	for _, n := range need {
		if !ran[n] {
			res.Complete = false
		}
	}
	res.Dirty = r.Dirty
	res.Subs = slices.Clone(r.Subs)
	res.Passed = res.Complete && res.FirstFailure == "" && !res.Dirty
	res.Duration = r.now().Sub(res.Started)
	return res
}

func containsInt(s []int, n int) bool {
	for _, v := range s {
		if v == n {
			return true
		}
	}
	return false
}

// runTier runs one tier's runs; resets gets the lines of any reset between
// them.
func (r *Runner) runTier(ctx context.Context, t Tier, resets *[]string) TierResult {
	start := r.now()
	tr := TierResult{N: t.N, Name: t.Name, Status: Pass}
	fail := func(format string, a ...any) {
		tr.Status = Fail
		if tr.Failure == "" {
			tr.Failure = r.scrub(fmt.Sprintf(format, a...))
		}
	}
	if t.N == 0 {
		tr.Tests = r.preflight(ctx)
		if f := runFailure("", tr.Tests, nil); f != "" {
			fail("%s", f)
		}
	}
	ranOne := false
	for i, run := range t.Runs {
		if narrowed(t, r.Subs) && !slices.Contains(r.Subs, run.Sub) {
			continue
		}
		if tr.Status == Fail {
			break
		}
		// Each tier-4 run after the first starts from the seed: a delivery
		// run merged its issues into the e2e project's main, so the next
		// would find them done (issue #404), and the real mint plans from
		// the seed (#430).
		if t.N == 4 && ranOne && r.Reset != nil {
			lines, err := r.Reset(ctx)
			for _, l := range lines {
				*resets = append(*resets, fmt.Sprintf("before tier %d (%s): %s", t.N, run.Name, l))
			}
			if err != nil {
				fail("reset before %s: %v", run.Name, err)
				break
			}
		}
		ranOne = true
		name := fmt.Sprintf("tier%d-%d", t.N, i)
		tests, rec, err := r.runOne(ctx, t.N, name, run)
		logs := r.takeLogs()
		// A run that failed because the gate was cancelled (Ctrl-C, or the
		// Actions job's time limit) is not retried: the reset and the retry
		// would fail on the same cancelled context (#397 R4).
		if f := runFailure(run.Name, tests, err); f != "" && ctx.Err() != nil {
			tr.Tests = append(tr.Tests, tests...)
			tr.add(rec)
			tr.Logs = append(tr.Logs, logs...)
			fail("%s (the gate was cancelled: %v)", f, ctx.Err())
			break
		}
		// A failed tier 3 run, or tier 4's step-10 or step-12 run, is reset and
		// run once more; a skip is not retried, since it would skip again
		// (#392, #430 D7, #671 D6).
		if f := runFailure(run.Name, tests, err); (t.N == RetryTier || run.Retry) && f != "" && !hasSkip(tests) {
			first := RunAttempt{Run: run.Name, Failure: r.scrub(f), Tests: tests, Projects: rec.projects}
			// Both attempts' logs are kept: tier3-<i> and tier3-<i>-retry.
			tr.Logs = append(tr.Logs, logs...)
			r.say("tier %d: %s failed (%s); resetting and running it once more", t.N, run.Name, firstLine(first.Failure))
			var rerr error
			if r.Reset != nil {
				first.Resets, rerr = r.Reset(ctx)
			}
			tr.Retried = append(tr.Retried, first)
			if rerr != nil {
				tr.Tests = append(tr.Tests, tests...)
				fail("%s: reset before the retry: %v", run.Name, rerr)
				break
			}
			tests, rec, err = r.runOne(ctx, t.N, name+"-retry", run)
			logs = r.takeLogs()
		}
		tr.Tests = append(tr.Tests, tests...)
		tr.add(rec)
		tr.Logs = append(tr.Logs, logs...)
		// A run that failed stops the tier: the runs after it start from
		// what it left behind, and a scenario run costs hours (issue #359).
		if f := runFailure(run.Name, tests, err); f != "" {
			fail("%s", f)
		}
		if run.ResetAfter && r.Reset != nil {
			lines, err := r.Reset(ctx)
			if err != nil {
				lines = append(lines, "failed: "+r.scrub(err.Error()))
				fail("reset after %s: %v", run.Name, err)
			}
			for _, l := range lines {
				*resets = append(*resets, fmt.Sprintf("after tier %d (%s): %s", t.N, run.Name, l))
			}
		}
	}
	tr.Duration = r.now().Sub(start)
	return tr
}

// runFailure is why a run failed, or "" when it passed: its error first,
// then its first test that did not pass. A skip fails too: the gate accepts
// none (real-mint plan D8).
func runFailure(run string, tests []TestResult, err error) string {
	if err != nil {
		return fmt.Sprintf("%s: %v", run, err)
	}
	for _, tt := range tests {
		if tt.Status != Pass {
			return fmt.Sprintf("%s: %s %s", tt.Name, tt.Status, firstLine(tt.Detail))
		}
	}
	return ""
}

// hasSkip reports a skipped test.
func hasSkip(tests []TestResult) bool {
	for _, tt := range tests {
		if tt.Status == Skip {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// preflight runs tier 0's checks, then the server start, each as a result.
// A failed check doesn't stop the later ones, so one run lists every
// missing piece.
func (r *Runner) preflight(ctx context.Context) []TestResult {
	checks := append(slicesClone(r.Checks), Check{Name: "the server starts", Do: func(ctx context.Context) error {
		cfg, err := r.writeConfig(ctx, "tier0", r.Base, Variant{})
		if err != nil {
			return err
		}
		stop, _, err := r.startServer(ctx, cfg, StateEnv(cfg.Deployment))
		if err != nil {
			return err
		}
		return stop()
	}})
	var out []TestResult
	for _, c := range checks {
		start := r.now()
		tr := TestResult{Package: "preflight", Name: c.Name, Status: Pass}
		if err := c.Do(ctx); err != nil {
			tr.Status, tr.Detail = Fail, r.scrub(err.Error())
		}
		tr.Duration = r.now().Sub(start)
		out = append(out, tr)
	}
	return out
}

// startServer starts the run's own Temporal, rewrites the run's deployment
// config to point at it, and starts the server; stop stops both. Every run
// has a fresh Temporal and a fresh state directory (D9), so its profile is
// the one the ProjectWorkflow starts with. pid is the server's process.
func (r *Runner) startServer(ctx context.Context, cfg runConfig, env []string) (stop func() error, pid int, err error) {
	addr := "127.0.0.1:7233"
	stopTemporal := func() error { return nil }
	if r.StartTemporal != nil {
		addr, stopTemporal, err = r.StartTemporal(ctx, filepath.Dir(cfg.Deployment))
		if err != nil {
			return nil, 0, fmt.Errorf("starting Temporal: %w", err)
		}
	}
	if err := cfg.setTemporal(addr); err != nil {
		stopTemporal()
		return nil, 0, err
	}
	stopServer, err := r.StartServer(ctx, ServerSpec{Temporal: addr, Config: cfg.Deployment, Log: filepath.Join(filepath.Dir(cfg.Deployment), "server.log"), Socket: cfg.Socket, Env: env,
		Started: func(p int) { pid = p }})
	if err != nil {
		stopTemporal()
		return nil, 0, err
	}
	return func() error { return errors.Join(stopServer(), stopTemporal()) }, pid, nil
}

// keepLogs copies the run directory's logs (server.log, temporal.log and the
// scenario worker's worker-*.log) and the run's go test output into
// LogDir/<name>, scrubbed, and notes them for the tier's result (issue
// #359 part 2). The run directory is removed when the gate ends, and a
// failed run's logs are what says why it failed.
func (r *Runner) keepLogs(dir, name string, goTest *[]byte) {
	if r.LogDir == "" {
		return
	}
	dst := filepath.Join(r.LogDir, name)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		r.say("keeping the logs of %s: %v", name, err)
		return
	}
	keep := func(file string, data []byte) {
		if err := os.WriteFile(filepath.Join(dst, file), data, 0o644); err != nil {
			r.say("keeping %s of %s: %v", file, name, err)
			return
		}
		r.logs = append(r.logs, path.Join(r.LogRel, name, file))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	for _, f := range files {
		if data, cut, err := readTail(f, keptLogCap+tailMargin); err == nil {
			keep(filepath.Base(f), []byte(redactTail(string(data), keptLogCap, cut, r.Scrub)))
		}
	}
	if goTest != nil && len(*goTest) > 0 {
		d, cut := *goTest, false
		if len(d) > keptLogCap+tailMargin {
			d, cut = d[len(d)-keptLogCap-tailMargin:], true
		}
		keep("go-test.json", []byte(redactTail(string(d), keptLogCap, cut, r.Scrub)))
	}
}

// keptLogCap bounds one kept log; a longer one keeps its last keptLogCap
// bytes, where a failure shows (TECHNICAL-SPEC §14, issue #365 D1). A var so
// a test can lower it.
var keptLogCap = 8 << 20

// tailMargin is read beyond keptLogCap so a secret that straddles the cut is
// whole when it is redacted (issue #365 R5).
const tailMargin = 64 << 10

// readTail reads at most the last max bytes of the file, seeking past the
// rest instead of reading it. cut reports that the head was skipped.
func readTail(name string, max int) (data []byte, cut bool, err error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if st.Size() > int64(max) {
		if _, err := f.Seek(st.Size()-int64(max), io.SeekStart); err != nil {
			return nil, false, err
		}
		cut = true
	}
	data, err = io.ReadAll(f)
	return data, cut, err
}

var (
	pemEnd   = regexp.MustCompile(`-----END [A-Z ]*PRIVATE KEY-----`)
	pemBegin = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)
)

// redactTail redacts s, which holds the last bytes of a log (cut: its head
// was skipped), and only then trims it to the last max bytes at a line
// boundary. Redacting first means a secret that straddles the cap is scrubbed
// whole. When the head was skipped, the partial first line is dropped, and so
// is the tail of a PEM key whose BEGIN line was skipped.
func redactTail(s string, max int, cut bool, values []string) string {
	s = Redact(s, values)
	if cut {
		if e := pemEnd.FindStringIndex(s); e != nil {
			if b := pemBegin.FindStringIndex(s); b == nil || e[0] < b[0] {
				s = s[e[1]:]
			}
		}
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		} else {
			s = ""
		}
	}
	if len(s) > max {
		s = s[len(s)-max:]
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
	}
	return s
}

// RedactTail is redactTail for callers outside the package.
func RedactTail(s string, max int, cut bool, values []string) string {
	return redactTail(s, max, cut, values)
}

// takeLogs returns the files kept since the last call.
func (r *Runner) takeLogs() []string {
	out := r.logs
	r.logs = nil
	return out
}

// StateEnv puts the state of everything a run starts (the server, and the
// worker the scenario test starts: the Docker instance lock) in the run's
// own directory, never the owner's ~/.local/state (issue #354).
func StateEnv(deployment string) []string {
	return []string{"XDG_STATE_HOME=" + filepath.Join(filepath.Dir(deployment), "state")}
}

func slicesClone(c []Check) []Check { return append([]Check(nil), c...) }

// runRecord is what a run's test wrote for the tier's result.
type runRecord struct {
	delivery []DeliveryRun
	projects *ProjectsRun
}

func (t *TierResult) add(rec runRecord) {
	t.Delivery = append(t.Delivery, rec.delivery...)
	if rec.projects != nil {
		t.Projects = rec.projects
	}
}

// runOne writes the run's config, starts its server, runs its tests and
// stops the server.
func (r *Runner) runOne(ctx context.Context, tier int, name string, run Run) ([]TestResult, runRecord, error) {
	var goTestOut []byte
	var rec runRecord
	env, err := r.Env(ctx, tier)
	if err != nil {
		return nil, runRecord{}, fmt.Errorf("credentials: %w", err)
	}
	env = append(env, "AGENT_LOOP_LIVE=1")
	if tier == 2 && r.Filter != "" {
		run.Pattern += "/" + r.Filter
	}
	var reportPath, projectsPath string
	if tier == 1 {
		env = append(env, "AGENT_LOOP_COMPOSE=1")
	}
	if run.Variant != nil {
		base := r.Base
		if run.Variant.E2E {
			base = r.E2EBase
		}
		if run.Variant.Claude == DeliveryDocker && r.ProjectImage != nil && r.projectImage == "" {
			img, err := r.ProjectImage(ctx, r.dockerBase())
			if err != nil {
				return nil, runRecord{}, fmt.Errorf("building the project image: %w", err)
			}
			r.projectImage = img
		}
		cfg, err := r.writeConfig(ctx, name, base, *run.Variant)
		if err != nil {
			return nil, runRecord{}, err
		}
		if run.Variant.Step9 {
			// The live test clock, read by the server and the test alike:
			// 00:00 of the project's day falls Step9Lead from now (#392).
			env = append(env, profile.LiveClockEnv+"="+cfg.ClockOffset.String())
			r.say("step 9: the project's day is counted %s ahead, so its 00:00 is %s away", cfg.ClockOffset, Step9Lead)
		}
		log := filepath.Join(filepath.Dir(cfg.Deployment), "server.log")
		env = append(env, StateEnv(cfg.Deployment)...)
		// Registered before the stop below, so it runs after the server
		// and Temporal have stopped and written their last lines.
		defer r.keepLogs(filepath.Dir(cfg.Deployment), name, &goTestOut)
		// Deferred after keepLogs, so it runs once the server has stopped.
		// Its runDirTimes argument is read here, before the server starts.
		defer r.keepRunOutputs(name, cfg.Project, r.runDirTimes(name))
		stop, pid, err := r.startServer(ctx, cfg, env)
		if err != nil {
			return nil, runRecord{}, fmt.Errorf("starting the server: %w", err)
		}
		defer stop()
		if run.Delivery {
			reportPath = filepath.Join(filepath.Dir(cfg.Deployment), "delivery.json")
			env = append(env, "AGENT_LOOP_LIVE_DELIVERY_REPORT="+reportPath)
		}
		if run.Projects {
			projectsPath = filepath.Join(filepath.Dir(cfg.Deployment), "projects.json")
			env = append(env, "AGENT_LOOP_LIVE_PROJECTS_REPORT="+projectsPath, "AGENT_LOOP_LIVE_SECOND_DIR="+cfg.Second,
				"AGENT_LOOP_LIVE_RELEASE="+cfg.Release,
				fmt.Sprintf("AGENT_LOOP_LIVE_SERVER_PID=%d", pid))
		}
		env = append(env, "AGENT_LOOP_LIVE_CONFIG="+cfg.Deployment, "AGENT_LOOP_LIVE_SERVER_LOG="+log,
			"AGENT_LOOP_LIVE_LOG_DIR="+filepath.Dir(cfg.Deployment),
			"AGENT_LOOP_LIVE_HANDLER="+cfg.Handler, "AGENT_LOOP_LIVE_HANDLER_SOCKET="+cfg.HandlerSocket)
	}
	out, goErr := r.GoTest(ctx, run, env)
	goTestOut = out
	tests, perr := ParseTestJSON(out, r.Scrub)
	for i := range tests {
		tests[i].Detail = r.scrub(tests[i].Detail)
	}
	if perr != nil {
		return tests, rec, perr
	}
	if goErr != nil && !anyFailed(tests) {
		return tests, rec, fmt.Errorf("go test: %v", goErr)
	}
	if reportPath != "" {
		var derr error
		if rec.delivery, derr = r.readDelivery(reportPath); derr != nil && !anyFailed(tests) {
			return tests, rec, derr
		}
	}
	if projectsPath != "" {
		var perr error
		if rec.projects, perr = r.readProjects(projectsPath); perr != nil && !anyFailed(tests) {
			return tests, rec, perr
		}
	}
	for _, want := range run.Expect {
		found := false
		for _, t := range tests {
			if t.Name == want {
				found = true
			}
		}
		if !found {
			return tests, rec, fmt.Errorf("%s did not run", want)
		}
	}
	return tests, rec, nil
}

// readDelivery reads the delivery report the tier-4 test wrote, scrubbed
// (work plan #274 D8). A missing report is an error: the tier's record
// would be empty.
func (r *Runner) readDelivery(path string) ([]DeliveryRun, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the delivery report: %w", err)
	}
	var runs []DeliveryRun
	if err := json.Unmarshal(data, &runs); err != nil {
		return nil, fmt.Errorf("the delivery report is not JSON: %w", err)
	}
	if len(runs) == 0 {
		return nil, errors.New("the delivery report is empty")
	}
	for i := range runs {
		for j := range runs[i].Issues {
			is := &runs[i].Issues[j]
			is.Title = r.scrub(is.Title)
			for k := range is.Attempts {
				at := &is.Attempts[k]
				for f := range at.Failures {
					at.Failures[f] = r.scrub(at.Failures[f])
				}
			}
		}
	}
	return runs, nil
}

func anyFailed(ts []TestResult) bool {
	for _, t := range ts {
		if t.Status == Fail {
			return true
		}
	}
	return false
}

// event is one line of `go test -json`.
type event struct {
	Action  string
	Package string
	Test    string
	Elapsed float64
	Output  string
}

// ParseTestJSON reads `go test -json` output into one result per test and
// subtest. A package that fails with no failed test, such as a build
// failure or a timeout, is one failed result named after the package.
func ParseTestJSON(out []byte, scrub []string) ([]TestResult, error) {
	var results []TestResult
	output := map[string][]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	failedTest := map[string]bool{}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return results, fmt.Errorf("go test -json output is not JSON: %.80q", line)
		}
		key := e.Package + "\x00" + e.Test
		switch e.Action {
		case "output":
			output[key] = append(output[key], strings.TrimRight(e.Output, "\n"))
		case "pass", "fail", "skip":
			if e.Test == "" {
				if e.Action == "fail" && !failedTest[e.Package] {
					results = append(results, TestResult{Package: e.Package, Name: e.Package, Status: Fail, Duration: seconds(e.Elapsed), Detail: tail(output[key], 20)})
				}
				continue
			}
			status := map[string]string{"pass": Pass, "fail": Fail, "skip": Skip}[e.Action]
			tr := TestResult{Package: e.Package, Name: e.Test, Status: status, Duration: seconds(e.Elapsed)}
			if status != Pass {
				tr.Detail = tail(output[key], 20)
			}
			if status == Fail {
				failedTest[e.Package] = true
			}
			results = append(results, tr)
		}
	}
	return results, sc.Err()
}

func seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

func tail(lines []string, n int) string {
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// TokenShape matches anything shaped like a GitHub token or a private key:
// the pattern the live scenario's noCredentials check uses.
var TokenShape = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY-----`)

// pemBlock matches a whole PEM private key, body included (D10).
var pemBlock = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`)

// anthropicKey matches an Anthropic API key or a Claude subscription token
// (sk-ant-api..., sk-ant-oat...), tier 4 (D13, #300).
var anthropicKey = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{10,}`)

const redacted = "[redacted]"

// scrub removes the known secret values and anything shaped like a token
// from s, so nothing recorded can hold a secret. Detail is capped.
func (r *Runner) scrub(s string) string { return Scrub(s, r.Scrub) }

// Scrub is r.scrub for a given list of secret values.
func Scrub(s string, values []string) string {
	s = Redact(s, values)
	if len(s) > 4000 {
		s = s[len(s)-4000:]
	}
	return s
}

// Redact removes secrets exactly as Scrub does but keeps the whole text; the
// kept gate logs use it so a log is never cut to the 4000-byte tail.
func Redact(s string, values []string) string {
	for _, v := range values {
		if len(v) >= 6 {
			s = strings.ReplaceAll(s, v, redacted)
		}
	}
	s = pemBlock.ReplaceAllString(s, redacted)
	s = TokenShape.ReplaceAllString(s, redacted)
	s = anthropicKey.ReplaceAllString(s, redacted)
	return s
}

// Ensure fails if text still holds anything token-shaped or a known value;
// the report and result files are checked with it before they are written.
func Ensure(text string, values []string) error {
	if pemBlock.MatchString(text) || TokenShape.MatchString(text) || anthropicKey.MatchString(text) {
		return errors.New("the report holds a credential-shaped string")
	}
	for _, v := range values {
		if len(v) >= 6 && strings.Contains(text, v) {
			return errors.New("the report holds a secret value")
		}
	}
	return nil
}

// WriteReport writes release-gate-report.md and release-gate-result.json
// into dir, after checking neither holds a secret.
func WriteReport(dir string, res Result, values []string) error {
	js, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	md := Report(res)
	if err := errors.Join(Ensure(md, values), Ensure(string(js), values)); err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(dir, "release-gate-report.md"), []byte(md), 0o644),
		os.WriteFile(filepath.Join(dir, "release-gate-result.json"), append(js, '\n'), 0o644),
	)
}

// Report renders the result as Markdown.
func Report(res Result) string {
	var b strings.Builder
	verdict := "FAILED"
	switch {
	case res.Passed:
		verdict = "PASSED"
	case res.FirstFailure == "" && !res.Complete:
		verdict = "INCOMPLETE (a partial run is never a pass)"
	}
	fmt.Fprintf(&b, "# Release gate report\n\n**%s**\n\n- Commit: `%s`\n- Started: %s\n- Duration: %s\n",
		verdict, res.Commit, res.Started.UTC().Format(time.RFC3339), res.Duration.Round(time.Second))
	for _, k := range sortedKeys(res.Tools) {
		fmt.Fprintf(&b, "- %s: %s\n", k, res.Tools[k])
	}
	if res.FirstFailure != "" {
		fmt.Fprintf(&b, "\n## First failure\n\n%s\n", res.FirstFailure)
	}
	if len(res.Resets) > 0 {
		b.WriteString("\n## Reset before the live tiers\n\n")
		for _, l := range res.Resets {
			fmt.Fprintf(&b, "- %s\n", strings.ReplaceAll(l, "\n", " "))
		}
	}
	for _, t := range res.Tiers {
		fmt.Fprintf(&b, "\n## Tier %d: %s: %s (%s)\n\n| Test | Result | Duration |\n|---|---|---|\n", t.N, t.Name, t.Status, t.Duration.Round(time.Second))
		for _, tt := range t.Tests {
			fmt.Fprintf(&b, "| %s | %s | %s |\n", strings.ReplaceAll(tt.Name, "|", "/"), tt.Status, tt.Duration.Round(time.Millisecond))
		}
		for _, dr := range t.Delivery {
			fmt.Fprintf(&b, "\n### Real delivery, %s runner\n\n| Issue | Result | Attempts | Review rounds | Duration |\n|---|---|---|---|---|\n", dr.Runner)
			for _, is := range dr.Issues {
				res, rounds, dur := "fail", 0, time.Duration(0)
				if is.Passed {
					res = "pass"
				}
				for _, a := range is.Attempts {
					rounds, dur = a.Rounds, dur+a.Duration
				}
				fmt.Fprintf(&b, "| %s | %s | %d | %d | %s |\n", strings.ReplaceAll(is.Title, "|", "/"), res, len(is.Attempts), rounds, dur.Round(time.Second))
			}
			for _, is := range dr.Issues {
				for n, a := range is.Attempts {
					for _, f := range a.Failures {
						fmt.Fprintf(&b, "\n- %s, attempt %d (item %s): %s\n", strings.ReplaceAll(is.Title, "|", "/"), n+1, a.Item, strings.ReplaceAll(f, "\n", " "))
					}
				}
			}
		}
		if t.Projects != nil {
			b.WriteString(t.Projects.report("### " + projectsTitle))
		}
		for _, a := range t.Retried {
			fmt.Fprintf(&b, "\n### Retried: %s\n\nAttempt 1 failed: %s\n\nThe repositories were reset and the run ran once more; the table above is attempt 2.\n", a.Run, strings.ReplaceAll(a.Failure, "\n", " "))
			for _, l := range a.Resets {
				fmt.Fprintf(&b, "\n- reset: %s", strings.ReplaceAll(l, "\n", " "))
			}
			b.WriteString("\n\n| Test (attempt 1) | Result | Duration |\n|---|---|---|\n")
			for _, tt := range a.Tests {
				fmt.Fprintf(&b, "| %s | %s | %s |\n", strings.ReplaceAll(tt.Name, "|", "/"), tt.Status, tt.Duration.Round(time.Millisecond))
			}
			if a.Projects != nil {
				b.WriteString(a.Projects.report("#### " + projectsTitle + " (attempt 1)"))
			}
		}
		if len(t.Logs) > 0 {
			b.WriteString("\nLogs kept from this tier's runs:\n\n")
			for _, l := range t.Logs {
				fmt.Fprintf(&b, "- `%s`\n", l)
			}
		}
		for _, tt := range t.Tests {
			if tt.Detail != "" && tt.Status != Pass {
				fmt.Fprintf(&b, "\n`%s`:\n\n```\n%s\n```\n", tt.Name, strings.ReplaceAll(tt.Detail, "```", "'''"))
			}
		}
	}
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	for i := range ks {
		for j := i + 1; j < len(ks); j++ {
			if ks[j] < ks[i] {
				ks[i], ks[j] = ks[j], ks[i]
			}
		}
	}
	return ks
}

// ExecServer starts the server as a process, and waits for its API socket.
type ExecServer struct {
	// Cmd is the command, to which --config <path> is added.
	Cmd  []string
	Wait time.Duration
}

// Start runs the server with its output in s.Log.
func (e ExecServer) Start(ctx context.Context, s ServerSpec) (func() error, error) {
	if len(e.Cmd) == 0 {
		return nil, errors.New("no server command")
	}
	log, err := os.Create(s.Log)
	if err != nil {
		return nil, err
	}
	args := append(append([]string(nil), e.Cmd[1:]...), "--config", s.Config)
	c := exec.Command(e.Cmd[0], args...)
	c.Stdout, c.Stderr = log, log
	c.Env = ChildEnv(os.Environ(), s.Env)
	if err := c.Start(); err != nil {
		log.Close()
		return nil, err
	}
	if s.Started != nil {
		s.Started(c.Process.Pid)
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()
	stop := func() error {
		defer log.Close()
		select {
		case <-exited:
			return nil
		default:
		}
		c.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			c.Process.Kill()
			<-exited
		}
		return nil
	}
	wait := e.Wait
	if wait == 0 {
		wait = 90 * time.Second
	}
	deadline := time.After(wait)
	for {
		if _, err := os.Stat(s.Socket); err == nil {
			return stop, nil
		}
		select {
		case err := <-exited:
			log.Close()
			b, _ := os.ReadFile(s.Log)
			return nil, fmt.Errorf("the server exited (%v): %s", err, Scrub(tail(strings.Split(string(b), "\n"), 10), nil))
		case <-deadline:
			stop()
			return nil, fmt.Errorf("the server's API socket %s did not appear within %s", s.Socket, wait)
		case <-ctx.Done():
			stop()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// outsideTemporal are the caller's variables that would point a tier test
// at a Temporal the gate did not start (D9, D14).
var outsideTemporal = []string{"AGENT_LOOP_TEMPORAL_ADDRESS", "AGENT_LOOP_TEMPORAL_NAMESPACE"}

// ChildEnv is the environment of a tier's child process: base without the
// caller's Temporal address and namespace, then extra. A tier only ever
// reaches a Temporal the gate started.
func ChildEnv(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		drop := false
		for _, n := range outsideTemporal {
			if strings.HasPrefix(kv, n+"=") {
				drop = true
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}

// narrowed reports whether subs name a run of tier t, so only the named runs
// of t run (work plan #489 D5).
func narrowed(t Tier, subs []string) bool {
	return slices.ContainsFunc(t.Runs, func(r Run) bool { return r.Sub != "" && slices.Contains(subs, r.Sub) })
}
