package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/api"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/secrets"
	"github.com/mayusuk/agent-loop/internal/workspace"
)

// TestScenario11_2_Live_Step10 is PRODUCT-SPEC §11.2 step 10 with the real
// `agent-loop-claude mint` on the e2e project (real-mint plan T6, D8): the
// owner mints, the proposal holds one plan directory and nothing is created
// before the owner merges it, and then materialise creates every task once,
// with its dependencies, and a tracking item. The items never run: the
// profile's other stages need releasegate.MintHoldCapability, which this
// test's worker lacks (work plan #430 D4). E's escalation, the worker kill
// during materialise, the items running and the invalid second proposal stay
// in the fake run, TestScenario11_2_Step10_MintMaterialiseAndFix (#430 D3).
// The release gate runs it as tier 4's mint run (`--tiers 4mint`, #430 D1).
// Skipped unless AGENT_LOOP_LIVE=1; docs/LIVE-SCENARIO.md has the setup.
func TestScenario11_2_Live_Step10(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("the live scenario runs only with AGENT_LOOP_LIVE=1")
	}
	m := newLiveMint(t)
	defer m.closeItems(t)
	key, proposal := m.mintAndPropose(t)
	m.mergeProposal(t, proposal)
	m.checkMaterialised(t, key, proposal)
	t.Run("NoCredentials", func(t *testing.T) { m.noCredentials(t, proposal) })
}

// Step 10's waits: one mint with its fix pass, the proposal's ci, and
// materialise.
const (
	mintWait        = 45 * time.Minute
	mergeWait       = 20 * time.Minute
	materialiseWait = 15 * time.Minute
)

// liveMint is step 10's harness: the loop's adapters for reading, the
// owner's driver, the server's API and one worker with only `agent`.
type liveMint struct {
	ctx     context.Context
	project string
	prof    *profile.Profile
	tracker ports.WorkTracker
	host    ports.CodeHost
	drv     *githubtest.Driver
	owner   ports.Actor
	board   apiv1.AgentLoopClient
	db      *projection.DB
	worker  *watchedProc
	logs    []string
	dirs    []string
	tokens  []string
	since   time.Time
	made    []ports.ItemRef // the plan's items, closed at the end
}

func newLiveMint(t *testing.T) *liveMint {
	t.Helper()
	ctx := context.Background()
	cfgPath := liveEnv(t, "AGENT_LOOP_LIVE_CONFIG")
	dep, err := loadDeployment(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	name, prof, err := onlyProject(dep)
	if err != nil {
		t.Fatal(err)
	}
	if err := releasegate.CheckMintProfile(prof); err != nil {
		t.Fatalf("the profile is not step 10's (docs/LIVE-SCENARIO.md): %v", err)
	}
	apiBase := os.Getenv("AGENT_LOOP_GITHUB_API")
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	ownerTok := liveEnv(t, "AGENT_LOOP_GITHUB_OWNER_TOKEN")
	m := &liveMint{ctx: ctx, project: name, prof: prof, tokens: []string{ownerTok}, since: time.Now()}

	db, err := projection.Open(ctx, dep.Projection.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m.db = db
	backend, err := secrets.Open(dep.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	// The agent's key is a value no log or posted text may hold.
	for _, n := range prof.Stages[profile.StageMint].AgentSecrets {
		v, err := backend.Get(ctx, profile.AgentSecretName(n))
		if err != nil || strings.TrimSpace(v) == "" {
			t.Fatalf("the secrets backend has no %s (agent-loop secrets set %s): %v", profile.AgentSecretName(n), n, err)
		}
		m.tokens = append(m.tokens, v)
	}
	store, err := secrets.NewGitHubApps(backend, prof.Identities, secrets.NewRedactor())
	if err != nil {
		t.Fatal(err)
	}
	setup, run, err := resolveGitHub(ctx, store, prof.CodeHost.Repo, prof.BaseBranch)
	t.Cleanup(func() { run.Close(context.Background()) })
	if err != nil {
		t.Fatal(err)
	}
	prof.BaseBranch = setup.BaseBranch
	// The server reads the owner's ruleset read from this projection, so
	// the owner's merge of the proposal is trusted (issues #359, #398).
	gh, err := liveGitHubAdapters(ctx, apiBase, ownerTok, name, prof, db, setup)
	if err != nil {
		t.Fatal(err)
	}
	m.tracker, m.host = gh.Tracker, gh.Host
	if len(prof.Identities.Owners) == 0 {
		t.Fatal("the profile names no owner account")
	}
	o := prof.Identities.Owners[0]
	m.owner = ports.Actor{ID: o.ID, Login: o.Login, Kind: ports.ActorHuman}
	m.drv = &githubtest.Driver{BaseURL: apiBase, Repo: prof.CodeHost.Repo, Owner: m.owner, Base: prof.BaseBranch,
		Tokens: map[string]string{m.owner.ID: ownerTok}}
	c, closer, err := api.Dial(dep.API.Socket)
	if err != nil {
		t.Fatalf("the server's API (is agent-loop server start running?): %v", err)
	}
	t.Cleanup(func() { closer.Close() })
	m.board = c

	bin := filepath.Join(t.TempDir(), "agent-loop")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building agent-loop: %v\n%s", err, out)
	}
	if s := os.Getenv("AGENT_LOOP_LIVE_SERVER_LOG"); s != "" {
		m.logs = append(m.logs, s)
	}
	logDir := os.Getenv("AGENT_LOOP_LIVE_LOG_DIR")
	if logDir == "" {
		logDir = t.TempDir()
	}
	wlog, err := os.CreateTemp(logDir, "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	m.logs = append(m.logs, wlog.Name())
	// Only `agent`: the mint runs here, and the items, whose stages need
	// MintHoldCapability too, wait.
	w, err := startWatched(exec.Command(bin, "worker", "--capabilities", "agent", "--config", cfgPath), wlog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.stop(syscall.SIGTERM) })
	m.worker = w
	root, err := workspace.DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}
	m.dirs = append(m.dirs, filepath.Join(root, "results"))
	return m
}

func (m *liveMint) await(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	if err := awaitUntil(what, timeout, 15*time.Second, cond, m.worker.diedEarly); err != nil {
		t.Fatal(err)
	}
}

// plans returns the board's planning rows for the project.
func (m *liveMint) plans(t *testing.T) []*apiv1.BoardPlan {
	t.Helper()
	r, err := m.board.Board(m.ctx, &apiv1.BoardRequest{Project: m.project})
	if err != nil {
		t.Fatalf("reading the board: %v", err)
	}
	for _, p := range r.GetProjects() {
		if p.GetName() == m.project {
			return p.GetPlans()
		}
	}
	return nil
}

// mintAndPropose runs `agent-loop mint` as the owner would and waits for the
// proposal. It checks the proposal holds one plan directory, with plan.md,
// tasks.yaml and task bodies, and that nothing was created yet.
func (m *liveMint) mintAndPropose(t *testing.T) (key string, proposal ports.ChangeRef) {
	t.Helper()
	if ps := m.plans(t); len(ps) != 0 {
		t.Fatalf("the board already has planning rows %v: step 10 needs a reset project", ps)
	}
	r, err := m.board.Mint(m.ctx, &apiv1.MintRequest{Project: m.project})
	if err != nil {
		t.Fatalf("agent-loop mint: %v", err)
	}
	t.Logf("mint started: %s", r.GetWorkflowId())
	var row *apiv1.BoardPlan
	m.await(t, "the real mint's proposal (plan_proposed)", mintWait, func() bool {
		for _, p := range m.plans(t) {
			switch core.State(p.GetState()) {
			case core.StateMintEscalated:
				t.Fatalf("the mint escalated: %s (%s)", p.GetReason(), p.GetNextAction())
			case core.StatePlanProposed:
				if p.GetProposal() != "" {
					row = p
					return true
				}
			}
		}
		return false
	})
	key, proposal = row.GetPlanKey(), ports.ChangeRef(row.GetProposal())
	t.Logf("plan %s proposed in change %s", key, proposal)
	ch, err := m.host.Change(m.ctx, proposal)
	if err != nil {
		t.Fatal(err)
	}
	if ch.State != ports.ChangeStateOpen || ch.Plan != key {
		t.Fatalf("proposal %s: state %s, plan %q; want open, plan %q", proposal, ch.State, ch.Plan, key)
	}
	var files []struct {
		Filename string `json:"filename"`
	}
	if err := m.drv.Call(m.owner, http.MethodGet, "/pulls/"+string(proposal)+"/files?per_page=100", nil, &files); err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSuffix(m.prof.PlansDir, "/") + "/" + key + "/"
	var names []string
	for _, f := range files {
		names = append(names, f.Filename)
	}
	bodies := 0
	for _, n := range names {
		if !strings.HasPrefix(n, dir) {
			t.Errorf("proposal %s changes %s, outside its plan directory %s", proposal, n, dir)
		}
		if strings.HasPrefix(n, dir+"tasks/") {
			bodies++
		}
	}
	if !slices.Contains(names, dir+"plan.md") || !slices.Contains(names, dir+"tasks.yaml") || bodies == 0 {
		t.Fatalf("proposal %s files %v: want %splan.md, tasks.yaml and task bodies", proposal, names, dir)
	}
	// Nothing is created until the owner merges (§11.2 step 10).
	if tracking, tasks := m.planItems(t, key); len(tracking) != 0 || len(tasks) != 0 {
		t.Fatalf("before the merge the plan already has tracking items %v and task items %v", tracking, tasks)
	}
	return key, proposal
}

// mergeProposal merges the proposal as the owner, once its ci lets it. A
// merge that never succeeds fails with GitHub's last refusal (red ci, a
// ruleset, a 422), so the failure says why.
func (m *liveMint) mergeProposal(t *testing.T, proposal ports.ChangeRef) {
	t.Helper()
	var last error
	err := awaitUntil("the owner's merge of the proposal", mergeWait, 15*time.Second, func() bool {
		last = m.drv.MergeChange(m.owner, proposal)
		return last == nil
	}, m.worker.diedEarly)
	if err != nil {
		t.Fatalf("%v; the last merge attempt: %v", err, last)
	}
	t.Logf("the owner merged %s", proposal)
}

// planItems lists the open items that carry a record of plan key: tracking
// items (a plan record) and task items by task key.
func (m *liveMint) planItems(t *testing.T, key string) (tracking []ports.ItemRef, tasks map[string][]ports.ItemRef) {
	t.Helper()
	tasks = map[string][]ports.ItemRef{}
	var issues []struct {
		Number      int       `json:"number"`
		PullRequest *struct{} `json:"pull_request"`
	}
	since := m.since.Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := m.drv.Call(m.owner, http.MethodGet, "/issues?state=open&per_page=100&since="+since, nil, &issues); err != nil {
		t.Fatal(err)
	}
	for _, is := range issues {
		if is.PullRequest != nil {
			continue
		}
		ref := ports.ItemRef(fmt.Sprint(is.Number))
		for _, rec := range m.records(t, ref, ports.RecordPlan) {
			if rec.Plan == key {
				tracking = append(tracking, ref)
			}
		}
		for _, rec := range m.records(t, ref, ports.RecordTask) {
			if rec.Plan == key {
				tasks[rec.Task] = append(tasks[rec.Task], ref)
			}
		}
	}
	return tracking, tasks
}

func (m *liveMint) records(t *testing.T, item ports.ItemRef, typ ports.RecordType) []contract.Record {
	t.Helper()
	recs, err := m.tracker.FindRecords(m.ctx, item, typ)
	if err != nil {
		t.Fatal(err)
	}
	var out []contract.Record
	for _, r := range recs {
		var c contract.Record
		if err := json.Unmarshal(r.Data, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// mergedTasks reads the plan's tasks.yaml from the base branch.
func (m *liveMint) mergedTasks(t *testing.T, key string) contract.TaskList {
	t.Helper()
	path := strings.TrimSuffix(m.prof.PlansDir, "/") + "/" + key + "/tasks.yaml"
	var f struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := m.drv.Call(m.owner, http.MethodGet, "/contents/"+path+"?ref="+m.prof.BaseBranch, nil, &f); err != nil {
		t.Fatalf("reading %s from %s: %v", path, m.prof.BaseBranch, err)
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
	if err != nil || f.Encoding != "base64" {
		t.Fatalf("%s: encoding %q: %v", path, f.Encoding, err)
	}
	var tl contract.TaskList
	if err := yaml.Unmarshal(b, &tl); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if tl.Plan != key || len(tl.Tasks) == 0 {
		t.Fatalf("%s names plan %q with %d tasks", path, tl.Plan, len(tl.Tasks))
	}
	return tl
}

// checkMaterialised waits for materialise to create every task of the merged
// tasks.yaml, then checks each was created once, as ready, with its
// dependencies, under one tracking item, and that none ran a handler.
func (m *liveMint) checkMaterialised(t *testing.T, key string, proposal ports.ChangeRef) {
	t.Helper()
	tl := m.mergedTasks(t, key)
	var tracking []ports.ItemRef
	var tasks map[string][]ports.ItemRef
	m.await(t, "materialise to create the plan's items", materialiseWait, func() bool {
		for _, p := range m.plans(t) {
			if core.State(p.GetState()) == core.StateMaterialiseEscalated {
				t.Fatalf("materialise escalated: %s (%s)", p.GetReason(), p.GetNextAction())
			}
		}
		tracking, tasks = m.planItems(t, key)
		m.made = slices.Concat(tracking, slices.Concat(slices.Collect(mapValues(tasks))...))
		return len(tracking) > 0 && len(tasks) >= len(tl.Tasks) && len(m.plans(t)) == 0
	})
	if len(tracking) != 1 {
		t.Errorf("tracking items %v, want one", tracking)
	}
	byKey := map[string]ports.ItemRef{}
	for _, task := range tl.Tasks {
		refs := tasks[task.Key]
		if len(refs) != 1 {
			t.Errorf("task %s has items %v, want exactly one", task.Key, refs)
			continue
		}
		byKey[task.Key] = refs[0]
	}
	if len(tasks) != len(tl.Tasks) {
		t.Errorf("items for tasks %v, want only the %d in tasks.yaml", slices.Sorted(mapKeys(tasks)), len(tl.Tasks))
	}
	for _, task := range tl.Tasks {
		ref, ok := byKey[task.Key]
		if !ok {
			continue
		}
		deps, err := m.tracker.Dependencies(m.ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range task.DependsOn {
			want, internal := byKey[d]
			if !internal {
				continue
			}
			if !slices.ContainsFunc(deps, func(x ports.Dependency) bool { return x.Ref == want }) {
				t.Errorf("task %s (item %s) is not blocked by %s (item %s): dependencies %v", task.Key, ref, d, want, deps)
			}
		}
		// Ready, or already picked by the loop (and then waiting on
		// MintHoldCapability); never run.
		it, err := m.tracker.Item(m.ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(it.Markers, ports.MarkerReady) && !m.onBoard(t, ref) {
			t.Errorf("task %s (item %s) is neither ready nor on the board: markers %v", task.Key, ref, it.Markers)
		}
		runs, err := m.db.Runs(m.ctx, m.project, string(ref))
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 0 {
			t.Errorf("task %s (item %s) ran a handler (%v): its stages need %s", task.Key, ref, runs, releasegate.MintHoldCapability)
		}
	}
	t.Logf("plan %s from change %s: tracking item %v, task items %v", key, proposal, tracking, byKey)
}

// onBoard reports whether the item has a board row, waiting on a host with
// MintHoldCapability when it waits at all.
func (m *liveMint) onBoard(t *testing.T, ref ports.ItemRef) bool {
	t.Helper()
	r, err := m.board.Board(m.ctx, &apiv1.BoardRequest{Project: m.project})
	if err != nil {
		t.Fatal(err)
	}
	want := api.CapableHostWait(releasegate.MintHoldCapabilities())
	for _, p := range r.GetProjects() {
		for _, row := range p.GetItems() {
			if row.GetItem() == string(ref) {
				if w := row.GetWaitReason(); w != "" && w != want {
					t.Errorf("item %s waits %q, want %q", ref, w, want)
				}
				return true
			}
		}
	}
	return false
}

// noCredentials checks the logs, the mint's run log and every posted text
// (the proposal and the items) for the owner token and the agent's key.
func (m *liveMint) noCredentials(t *testing.T, proposal ports.ChangeRef) {
	texts := map[string]string{}
	for i, ref := range m.made {
		var changes []ports.ChangeRef
		if i == 0 {
			changes = []ports.ChangeRef{proposal}
		}
		for k, v := range postedTextsOf(m.ctx, t, m.drv, m.owner, ref, changes) {
			texts[k] = v
		}
	}
	n := credentialCheck{Files: m.logs, Dirs: m.dirs, Tokens: m.tokens, MinTokens: 2,
		Texts: texts, TooFew: "the check knows no token"}.run(t)
	t.Logf("checked %d logs and posted texts", n)
}

// closeItems closes the plan's items, so none is left waiting; the gate's
// next reset would close them too.
func (m *liveMint) closeItems(t *testing.T) {
	for _, ref := range m.made {
		if err := m.drv.CloseItem(m.owner, ref, ports.CloseNotDone); err != nil {
			t.Errorf("closing item %s: %v", ref, err)
		}
	}
}

func mapValues[K comparable, V any](m map[K]V) func(func(V) bool) {
	return func(yield func(V) bool) {
		for _, v := range m {
			if !yield(v) {
				return
			}
		}
	}
}

func mapKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
