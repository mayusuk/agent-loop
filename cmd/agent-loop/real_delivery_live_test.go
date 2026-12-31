package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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

// Tier 4 of the release gate (TECHNICAL-SPEC §14, release-gate plan T5): the
// real loop with agent-loop-claude on implement, review and address, on the
// e2e project's seed issues. It checks outcomes, not text (D3): each issue
// merges before a deadline with `ci` green on the merged head, was reviewed,
// has every finding at or above the blocking threshold answered, and the
// board always showed a state and a next action or wait; and no credential is
// in any log or posted text. An issue that fails is reset and filed once more
// before the test fails. Skipped unless AGENT_LOOP_LIVE=1; docs/LIVE-SCENARIO.md
// has the setup, and `release-gate run` the gate's own.

// defaultDeliveryDeadline bounds one issue's wait (work plan #274 D2).
const defaultDeliveryDeadline = 40 * time.Minute

func TestRealDelivery_Live(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("the real-delivery tier runs only with AGENT_LOOP_LIVE=1")
	}
	t.Run("LocalRunner", func(t *testing.T) { realDelivery(t, releasegate.DeliveryLocal) })
	t.Run("DockerRunner", func(t *testing.T) { realDelivery(t, releasegate.DeliveryDocker) })
}

// delivery runs the seed issues through a loop and checks the outcomes. It
// reads GitHub through the loop's own adapters and acts as the owner.
type delivery struct {
	project   string
	tracker   ports.WorkTracker
	host      ports.CodeHost
	drv       *githubtest.Driver
	owner     ports.Actor
	board     func(context.Context) (*apiv1.BoardReply, error)
	threshold int
	gate      string
	deadline  time.Duration
	poll      time.Duration
	// settle is how long a reset waits for the item to leave the board.
	settle time.Duration
	logf   func(format string, args ...any)
	// filed is called after each issue is filed; the harness uses it to
	// start its stand-in loop.
	filed func(item ports.ItemRef, title string, attempt int)
	// workerDied reports the loop's worker exiting without being stopped,
	// with its output (issue #358); nil when no worker is watched.
	workerDied func() error

	changes map[ports.ItemRef][]ports.ChangeRef // changes seen for each item
	bad     []string                            // board rows with no state, or no next action and no wait
	reads   int                                 // board reads
	rows    int                                 // reads in this attempt that returned the item's row
	// minRows is how many such reads an attempt needs (work plan #274 D5);
	// zero means one.
	minRows  int
	boardErr bool // the last board read failed
}

// deadWorker returns why the watched worker is gone, or nil.
func (d *delivery) deadWorker() error {
	if d.workerDied == nil {
		return nil
	}
	return d.workerDied()
}

func (d *delivery) log(format string, args ...any) {
	if d.logf != nil {
		d.logf(format, args...)
	}
}

// run takes each seed issue in turn, in the seed's order, and retries a
// failed one once (D3).
func (d *delivery) run(ctx context.Context, seeds []releasegate.SeedIssue) []releasegate.DeliveryIssue {
	var out []releasegate.DeliveryIssue
	for _, s := range seeds {
		is := releasegate.DeliveryIssue{Title: s.Title}
		for n := 1; n <= 2 && !is.Passed; n++ {
			a := d.attempt(ctx, s, n)
			is.Attempts = append(is.Attempts, a)
			is.Passed = len(a.Failures) == 0
			if !is.Passed {
				d.log("%q attempt %d failed: %s", s.Title, n, strings.Join(a.Failures, "; "))
			}
		}
		out = append(out, is)
	}
	return out
}

// attempt files the issue, waits for its outcome and checks it. A failed
// attempt resets the issue so the next starts clean.
func (d *delivery) attempt(ctx context.Context, s releasegate.SeedIssue, n int) releasegate.DeliveryAttempt {
	start := time.Now()
	d.bad = nil
	d.rows = 0
	// No worker, no delivery: filing the issue would only leave one more
	// to clean up (issue #358 D1).
	if err := d.deadWorker(); err != nil {
		return releasegate.DeliveryAttempt{Failures: []string{"the worker is not running: " + err.Error()}, Duration: time.Since(start)}
	}
	item, err := d.drv.NewItem(d.owner, s.Title, s.Body, ports.MarkerReady, ports.MarkerTypeFeature)
	if err != nil {
		return releasegate.DeliveryAttempt{Failures: []string{"filing the issue: " + err.Error()}, Duration: time.Since(start)}
	}
	a := releasegate.DeliveryAttempt{Item: string(item)}
	d.log("filed %q as #%s (attempt %d)", s.Title, item, n)
	if d.filed != nil {
		d.filed(item, s.Title, n)
	}
	why := d.wait(ctx, item)
	d.readBoard(item) // a last read, for the board check
	a.Failures = d.check(ctx, item, why, &a)
	a.Duration = time.Since(start)
	if len(a.Failures) > 0 {
		if err := d.reset(ctx, item); err != nil {
			a.Failures = append(a.Failures, "resetting the issue: "+err.Error())
		}
	}
	return a
}

// wait polls until the item is done, the loop gives up on it, or the
// deadline passes. It returns why it stopped, empty when the item is done.
func (d *delivery) wait(ctx context.Context, item ports.ItemRef) string {
	deadline := time.Now().Add(d.deadline)
	for {
		if ctx.Err() != nil {
			return "the test was stopped"
		}
		if err := d.deadWorker(); err != nil {
			return "the worker stopped: " + err.Error()
		}
		if it, err := d.tracker.Item(ctx, item); err == nil && it.CloseReason == ports.CloseCompleted {
			return ""
		} else if err == nil && it.CloseReason != ports.CloseOpen && it.CloseReason != "" {
			return fmt.Sprintf("the issue was closed as %s without a merge", it.CloseReason)
		}
		if ch, err := d.host.ChangeForItem(ctx, item); err == nil && ch != nil && !slices.Contains(d.changes[item], ch.Ref) {
			if d.changes == nil {
				d.changes = map[ports.ItemRef][]ports.ChangeRef{}
			}
			d.changes[item] = append(d.changes[item], ch.Ref)
		}
		if row := d.readBoard(item); row != nil && (row.State == string(core.StateEscalated) || row.State == string(core.StateBlocked)) {
			return fmt.Sprintf("the loop left the issue %s: %s", row.State, row.WaitReason)
		}
		if time.Now().After(deadline) {
			return fmt.Sprintf("not merged within %s", d.deadline)
		}
		select {
		case <-ctx.Done():
		case <-time.After(d.poll):
		}
	}
}

// readBoard reads the board and records any row without a state, or with
// neither a next action nor a wait (D5). It returns the item's own row.
func (d *delivery) readBoard(item ports.ItemRef) *apiv1.BoardItem {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := d.board(ctx)
	d.boardErr = err != nil
	if err != nil {
		d.log("board: %v", err)
		return nil
	}
	d.reads++
	var mine *apiv1.BoardItem
	for _, p := range b.Projects {
		for _, it := range p.Items {
			if it.Item != string(item) {
				continue
			}
			mine = it
			d.rows++
			if it.State == "" || (it.NextAction == "" && it.WaitReason == "") {
				d.bad = append(d.bad, fmt.Sprintf("the board showed #%s with state %q, next action %q, wait %q", it.Item, it.State, it.NextAction, it.WaitReason))
			}
		}
	}
	return mine
}

// check returns what is wrong with the attempt's outcome (D3), and fills in
// its merged flag and review rounds. why is wait's reason for stopping.
func (d *delivery) check(ctx context.Context, item ports.ItemRef, why string, a *releasegate.DeliveryAttempt) []string {
	var fails []string
	fails = append(fails, d.bad...)
	if why != "" {
		return append([]string{why}, fails...)
	}
	if need := max(d.minRows, 1); d.rows < need {
		fails = append(fails, fmt.Sprintf("the board showed the item in %d reads, %d needed (it was never read, or the item never appeared)", d.rows, need))
	}
	ref, ok := d.mergedChange(ctx, item)
	if !ok {
		return append(fails, "the issue closed but no merged change was found")
	}
	a.Merged = true
	ch, err := d.host.Change(ctx, ref)
	if err != nil {
		return append(fails, "reading the change: "+err.Error())
	}
	gates, err := d.host.Gates(ctx, ref, ch.Head)
	switch {
	case err != nil:
		fails = append(fails, "reading the gates: "+err.Error())
	default:
		found := false
		for _, g := range gates {
			if g.Name == d.gate {
				found = true
				if g.State != ports.GatePass {
					fails = append(fails, fmt.Sprintf("%s is %s on the merged head %s", d.gate, g.State, ch.Head))
				}
			}
		}
		if !found {
			fails = append(fails, d.gate+" is not a required gate of the base branch")
		}
	}
	rrs, err := d.host.ReviewRecords(ctx, ref)
	if err != nil {
		return append(fails, "reading the reviews: "+err.Error())
	}
	if len(rrs) == 0 {
		fails = append(fails, "the change was never reviewed")
	}
	status := map[string]contract.ReviewFindingState{}
	for _, rr := range rrs {
		var r contract.Record
		if json.Unmarshal(rr.Record.Data, &r) != nil {
			continue
		}
		if r.Round != nil {
			a.Rounds++
		}
		for _, f := range r.Findings {
			status[f.ID] = f
		}
	}
	for _, id := range sortedKeys(status) {
		f := status[id]
		if f.Score >= d.threshold && f.Status != contract.StatusAddressed && f.Status != contract.StatusWithdrawn {
			fails = append(fails, fmt.Sprintf("finding %s (score %d, at or above %d) is %s on the merged change", id, f.Score, d.threshold, f.Status))
		}
	}
	return fails
}

func sortedKeys[V any](m map[string]V) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// mergedChange finds the item's merged change among the changes seen while
// it ran and the change records on the item.
func (d *delivery) mergedChange(ctx context.Context, item ports.ItemRef) (ports.ChangeRef, bool) {
	refs := slices.Clone(d.changes[item])
	if recs, err := d.tracker.FindRecords(ctx, item, ports.RecordChange); err == nil {
		for _, r := range recs {
			var c contract.Record
			if json.Unmarshal(r.Data, &c) == nil && c.Change != "" && !slices.Contains(refs, ports.ChangeRef(c.Change)) {
				refs = append(refs, ports.ChangeRef(c.Change))
			}
		}
	}
	// A change merged between two polls was never seen open, and the loop
	// may not have written a change record: read the closed pulls too.
	var pulls []struct {
		Number   int    `json:"number"`
		Body     string `json:"body"`
		MergedAt string `json:"merged_at"`
		Head     struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := d.drv.Call(d.owner, http.MethodGet, "/pulls?state=closed&sort=updated&direction=desc&per_page=50", nil, &pulls); err == nil {
		for _, p := range pulls {
			ref := ports.ChangeRef(strconv.Itoa(p.Number))
			if p.MergedAt != "" && !slices.Contains(refs, ref) &&
				(strings.Contains(p.Body, "#"+string(item)+"\n") || strings.HasSuffix(p.Body, "#"+string(item)) || strings.Contains(p.Head.Ref, "/"+string(item))) {
				refs = append(refs, ref)
			}
		}
	}
	for i := len(refs) - 1; i >= 0; i-- {
		if ch, err := d.host.Change(ctx, refs[i]); err == nil && ch.State == ports.ChangeStateMerged {
			// Keep it, so the credential check reads its texts too (D11).
			if d.changes == nil {
				d.changes = map[ports.ItemRef][]ports.ChangeRef{}
			}
			if !slices.Contains(d.changes[item], refs[i]) {
				d.changes[item] = append(d.changes[item], refs[i])
			}
			return refs[i], true
		}
	}
	return "", false
}

// reset closes a failed issue and its open change, deletes the change's
// branch and waits for the item to leave the board, so the refiled issue
// starts clean (D3, work plan #274 D3).
func (d *delivery) reset(ctx context.Context, item ports.ItemRef) error {
	var errs []string
	if it, err := d.tracker.Item(ctx, item); err == nil && (it.CloseReason == ports.CloseOpen || it.CloseReason == "") {
		if err := d.drv.CloseItem(d.owner, item, ports.CloseNotDone); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if ch, err := d.host.ChangeForItem(ctx, item); err == nil && ch != nil && !slices.Contains(d.changes[item], ch.Ref) {
		if d.changes == nil {
			d.changes = map[ports.ItemRef][]ports.ChangeRef{}
		}
		d.changes[item] = append(d.changes[item], ch.Ref)
	}
	for _, ref := range d.changes[item] {
		ch, err := d.host.Change(ctx, ref)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if ch.State == ports.ChangeStateOpen {
			if err := d.drv.CloseChange(d.owner, ref); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if ch.Branch != "" {
			if err := d.drv.Call(d.owner, http.MethodDelete, "/git/refs/heads/"+ch.Branch, nil, nil); err != nil {
				errs = append(errs, "deleting branch "+ch.Branch+": "+err.Error())
			}
		}
	}
	deadline := time.Now().Add(d.settle)
	// A failed read is not proof the item left the board. With the worker
	// gone the loop never sees the close, so there is nothing to wait for
	// (issue #358 D2).
	for d.deadWorker() == nil && (d.readBoard(item) != nil || d.boardErr) {
		if time.Now().After(deadline) {
			errs = append(errs, fmt.Sprintf("#%s is still on the board, or the board is unreadable, after %s", item, d.settle))
			break
		}
		time.Sleep(d.poll)
	}
	d.bad = nil // a closed item's last rows are not the next attempt's
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// writeDeliveryReport adds a run to the file the gate reads
// (AGENT_LOOP_LIVE_DELIVERY_REPORT), if the gate asked for one.
func writeDeliveryReport(t *testing.T, run releasegate.DeliveryRun) {
	t.Helper()
	path := os.Getenv("AGENT_LOOP_LIVE_DELIVERY_REPORT")
	if path == "" {
		return
	}
	var runs []releasegate.DeliveryRun
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &runs)
	}
	runs = append(runs, run)
	data, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// realDelivery is one runner's subtest. It skips when the server's profile
// uses the other runner (a stage's runner is fixed per server, work plan
// #274 D1).
func realDelivery(t *testing.T, runner string) {
	ctx := context.Background()
	ld := openDelivery(t, runner)
	seeds, err := releasegate.SeedIssues()
	if err != nil {
		t.Fatal(err)
	}
	issues := ld.run(ctx, seeds)
	writeDeliveryReport(t, releasegate.DeliveryRun{Runner: runner, Issues: issues})
	for _, is := range issues {
		if !is.Passed {
			last := is.Attempts[len(is.Attempts)-1]
			t.Errorf("%q failed twice; the last attempt: %s", is.Title, strings.Join(last.Failures, "; "))
		}
	}

	texts := map[string]string{}
	for _, is := range issues {
		for _, a := range is.Attempts {
			for k, v := range postedTextsOf(ctx, t, ld.drv, ld.owner, ports.ItemRef(a.Item), ld.changes[ports.ItemRef(a.Item)]) {
				texts[k] = v
			}
		}
	}
	n := credentialCheck{Files: ld.logs, Dirs: []string{ld.results}, Tokens: ld.tokens, MinTokens: 1,
		Texts: texts, TooFew: "the check knows no token"}.run(t)
	t.Logf("checked %d logs and posted texts, and %d board reads", n, ld.reads)
}

// liveDelivery is the setup of a run that takes seed issues to their merge: the
// loop's adapters, the owner's driver and one worker, on the run's own config.
type liveDelivery struct {
	*delivery
	cfgPath string // the run's deployment config
	dep     *profile.Deployment
	db      *projection.DB
	client  apiv1.AgentLoopClient
	bin     string // agent-loop, built from this commit
	worker  *watchedProc
	logs    []string // the server's and the worker's
	results string   // the run directories
	tokens  []string // values that no log or text may hold; the owner's is first
}

// openDelivery opens the run's config and starts its worker. It skips or fails
// the test on a profile that isn't the runner's, as realDelivery describes.
func openDelivery(t *testing.T, runner string) *liveDelivery {
	t.Helper()
	ctx := context.Background()
	cfgPath := liveEnv(t, "AGENT_LOOP_LIVE_CONFIG")
	dep, err := loadDeployment(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	name, prof, err := loadOnly(dep)
	if err != nil {
		t.Fatal(err)
	}
	if got, skip := checkDeliveryProfile(prof, runner); got != "" {
		if skip {
			t.Skip(got)
		}
		// A profile the gate wrote wrong is a failure: a skip here only
		// shows up later as a missing delivery.json (issue #386).
		t.Fatal(got)
	}
	deadline := defaultDeliveryDeadline
	if s := os.Getenv("AGENT_LOOP_LIVE_DELIVERY_DEADLINE"); s != "" {
		if deadline, err = time.ParseDuration(s); err != nil {
			t.Fatal(err)
		}
	}
	apiBase := os.Getenv("AGENT_LOOP_GITHUB_API")
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	ownerTok := liveEnv(t, "AGENT_LOOP_GITHUB_OWNER_TOKEN")

	db, err := projection.Open(ctx, dep.Projection.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	backend, err := secrets.Open(dep.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	// The agent's own key must be in the backend (D13); it is also a value
	// no log or text may hold.
	tokens := []string{ownerTok}
	for _, n := range prof.Stages[string(contract.StageImplement)].AgentSecrets {
		v, err := backend.Get(ctx, profile.AgentSecretName(n))
		if err != nil || strings.TrimSpace(v) == "" {
			t.Fatalf("the secrets backend has no %s (agent-loop secrets set %s): %v", profile.AgentSecretName(n), n, err)
		}
		tokens = append(tokens, v)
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
	// The server reads the owner's ruleset read from this projection; the
	// loop app alone can't verify a bypass list (issue #398).
	gh, err := liveGitHubAdapters(ctx, apiBase, ownerTok, name, prof, db, setup)
	if err != nil {
		t.Fatal(err)
	}
	if len(prof.Identities.Owners) == 0 {
		t.Fatal("the profile names no owner account")
	}
	o := prof.Identities.Owners[0]
	owner := ports.Actor{ID: o.ID, Login: o.Login, Kind: ports.ActorHuman}
	drv := &githubtest.Driver{BaseURL: apiBase, Repo: prof.CodeHost.Repo, Owner: owner, Base: prof.BaseBranch,
		Tokens: map[string]string{owner.ID: ownerTok}}
	c, closer, err := api.Dial(dep.API.Socket)
	if err != nil {
		t.Fatalf("the server's API (is agent-loop server start running?): %v", err)
	}
	t.Cleanup(func() { closer.Close() })

	bin := filepath.Join(t.TempDir(), "agent-loop")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building agent-loop: %v\n%s", err, out)
	}
	caps := "agent"
	if runner == releasegate.DeliveryDocker {
		caps = "agent,docker"
	}
	logs := []string{}
	if s := os.Getenv("AGENT_LOOP_LIVE_SERVER_LOG"); s != "" {
		logs = append(logs, s)
	}
	// In the gate's run directory when it keeps the logs (issue #359, #386).
	logDir := os.Getenv("AGENT_LOOP_LIVE_LOG_DIR")
	if logDir == "" {
		logDir = t.TempDir()
	}
	wlog, err := os.CreateTemp(logDir, "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	logs = append(logs, wlog.Name())
	// Watched like the scenario's worker (#354): one that dies at start
	// fails the issue at the next poll, with its output (issue #358).
	w, err := startWatched(exec.Command(bin, "worker", "--capabilities", caps, "--config", cfgPath), wlog)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.stop(syscall.SIGTERM) })
	root, err := workspace.DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}

	d := &delivery{project: name, tracker: gh.Tracker, host: gh.Host, drv: drv, owner: owner,
		board: func(ctx context.Context) (*apiv1.BoardReply, error) {
			return c.Board(ctx, &apiv1.BoardRequest{Project: name})
		},
		threshold: prof.BlockingThreshold, gate: prof.Gates[0], deadline: deadline, poll: 15 * time.Second, settle: 10 * time.Minute,
		logf: t.Logf, workerDied: w.diedEarly}
	return &liveDelivery{delivery: d, cfgPath: cfgPath, dep: dep, db: db, client: c, bin: bin, worker: w,
		logs: logs, results: filepath.Join(root, "results"), tokens: tokens}
}

// checkDeliveryProfile returns why the profile is not the one the runner's
// subtest needs, or "" when it is: agent-loop-claude on implement, review and
// address with the runner and the agent secret (work plan #274 D1, D6). skip
// is true only when the profile uses the other runner, which is the one
// legitimate skip; every other mismatch is a failure (issue #386).
func checkDeliveryProfile(prof *profile.Profile, runner string) (msg string, skip bool) {
	for _, st := range []contract.Stage{contract.StageImplement, contract.StageReview, contract.StageAddress} {
		sc := prof.Stages[string(st)]
		if sc.Runner != runner {
			return fmt.Sprintf("stage %s uses runner %q, this subtest needs %q", st, sc.Runner, runner), true
		}
		if len(sc.Command) == 0 || !strings.HasSuffix(sc.Command[0], "agent-loop-claude") {
			return fmt.Sprintf("stage %s runs %v, not agent-loop-claude", st, sc.Command), false
		}
		has := false
		for _, c := range releasegate.AgentCredentials {
			has = has || slices.Contains(sc.AgentSecrets, c.Var)
		}
		if !has {
			return fmt.Sprintf("stage %s has no agent credential in agent_secrets (%v)", st, sc.AgentSecrets), false
		}
	}
	if len(prof.Gates) == 0 {
		return "the profile has no gate", false
	}
	return "", false
}

// postedTextsOf returns every text posted on the item and its changes: the
// issue, its comments, the change bodies, reviews and review comments.
func postedTextsOf(ctx context.Context, t *testing.T, drv *githubtest.Driver, owner ports.Actor, item ports.ItemRef, changes []ports.ChangeRef) map[string]string {
	t.Helper()
	out := map[string]string{}
	type body struct {
		Body string `json:"body"`
	}
	get := func(path string, v any) {
		if err := drv.Call(owner, http.MethodGet, path, nil, v); err != nil {
			t.Errorf("reading %s: %v", path, err)
		}
	}
	var issue body
	get("/issues/"+string(item), &issue)
	out["item "+string(item)] = issue.Body
	var cs []body
	get("/issues/"+string(item)+"/comments?per_page=100", &cs)
	for i, c := range cs {
		out[fmt.Sprintf("item %s comment %d", item, i)] = c.Body
	}
	for _, ref := range changes {
		var pr body
		get("/pulls/"+string(ref), &pr)
		out["change "+string(ref)] = pr.Body
		for _, path := range []string{"/reviews", "/comments"} {
			var rs []body
			get("/pulls/"+string(ref)+path+"?per_page=100", &rs)
			for i, x := range rs {
				out[fmt.Sprintf("change %s%s %d", ref, path, i)] = x.Body
			}
		}
	}
	return out
}
