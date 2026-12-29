package workflows

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestLiveTemporal_Upgrade is the upgrade from the previous release
// (TECHNICAL-SPEC §14 "Upgrade compatibility", PRODUCT-SPEC FR-12 AC5).
// It builds the previous release's workflow worker from its tag (N-1,
// CHANGELOG.md's second version) and runs it, as that release's server
// would, on a Temporal dev server with worker versioning, while this
// process runs the activities on the fake adapters (work plan #531 D7).
// In five projects (D13; the fifth, queued, is work plan #666 D7) the old build stops items in every corpus state
// (implementing, checking, in_review, addressing, merging, paused,
// blocked, escalated for needs_owner, round_limit and gate_failed,
// waiting_limit, waiting for a slot, and continuing as new), a mint in
// progress and a plan in materialise_escalated, and leaves a run and an
// adapter activity that no worker has taken on the shared queues. Then the old build stops
// and this build's workers start and become current, and server start's
// move (MovePinned with the Temporal mover) moves every pinned workflow.
// The owner resumes, removes needs-owner, fixes a gate, closes a
// dependency, pauses and aborts, and abandons the plan, and the held agent
// runs finish: the first item released on an unchanged base merges, every
// other item merges or escalates on its base updates, the mint finishes
// and the plan ends. A workflow that gets no workflow task (left on the
// stopped build) fails the test, naming it; with
// AGENT_LOOP_UPGRADE_NO_MOVE=1 the move is skipped, to show that.
// AGENT_LOOP_UPGRADE_FROM names another release to upgrade from (work plan
// #666 D1).
func TestLiveTemporal_Upgrade(t *testing.T) {
	c, addr, ns := liveDevServer(t)
	prev := os.Getenv("AGENT_LOOP_UPGRADE_FROM")
	if prev == "" {
		prev = previousRelease(t)
	}
	bin := buildPreviousWorker(t, "v"+prev)
	t.Run("items_and_mint", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradeItemsAndMint)
	})
	t.Run("plan", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradePlan)
	})
	t.Run("escalations", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradeEscalations)
	})
	t.Run("slots", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradeSlots)
	})
	t.Run("queued", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradeQueued)
	})
}

// buildPreviousWorker builds the previous release's workflows test binary
// with the upgradeworker tag, from a tree of tag (git archive, so the
// repository's worktrees are left alone), adding this checkout's
// upgrade_oldworker_test.go when the tag lacks it.
func buildPreviousWorker(t *testing.T, tag string) string {
	t.Helper()
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("git rev-parse: %v", err)
	}
	repo := strings.TrimSpace(string(root))
	if err := exec.Command("git", "-C", repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}").Run(); err != nil {
		t.Fatalf("no tag %s to build the previous release from (fetch the tags: git fetch --tags)", tag)
	}
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("sh", "-c", `git -C "$1" archive "$2" | tar -x -C "$3"`, "sh", repo, tag, tree)
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("git archive %s: %v\n%s", tag, err, out)
	}
	const helper = "upgrade_oldworker_test.go"
	dst := filepath.Join(tree, "internal", "workflows", helper)
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		b, err := os.ReadFile(helper)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "previous.test")
	build := exec.Command("go", "test", "-c", "-tags", "upgradeworker", "-o", bin, "./internal/workflows")
	build.Dir = tree
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building %s's workflow worker: %v\n%s", tag, err, out)
	}
	return bin
}

type upgradeEnv struct {
	bin, addr, ns, prev string
}

// upgrade is one project's upgrade: its harness, project and builds.
type upgrade struct {
	t                  *testing.T
	ctx                context.Context
	c                  client.Client
	w                  *wfHarness
	name, pid          string
	oldBuild, newBuild string
	expectMoved        []string // workflow IDs the move must move
	waits              []func() // checked after the move, in order
	items              *itemsAndMint
	esc                *escalations
	slots              *slotsCase
	gates              []*gate
	queued             *queuedCase
	// stopOldCore and stopOldStages stop the previous release's worker on
	// the shared core queue and on cap:agent.
	stopOldCore, stopOldStages func()
}

// upgradeCase sets a project up on the old build (before) and, after the
// move, acts as the owner and returns what to wait for (after).
type upgradeCase struct {
	mint   bool
	before func(u *upgrade)
	after  func(u *upgrade)
}

var upgradeItemsAndMint = upgradeCase{before: itemsAndMintBefore, after: itemsAndMintAfter, mint: true}
var upgradePlan = upgradeCase{before: planBefore, after: planAfter, mint: true}
var upgradeEscalations = upgradeCase{before: escalationsBefore, after: escalationsAfter}
var upgradeQueued = upgradeCase{before: queuedBefore, after: queuedAfter}
var upgradeSlots = upgradeCase{before: slotsBefore, after: slotsAfter}

// runUpgrade runs one upgrade case.
func runUpgrade(t *testing.T, c client.Client, env upgradeEnv, uc upgradeCase) {
	ctx := context.Background()
	var w *wfHarness
	if uc.mint {
		w = newMintWF(t)
	} else {
		w = newWF(t)
	}
	w.a.Now = time.Now
	name := fmt.Sprintf("upr%d", time.Now().UnixNano())
	w.a.Project = name
	w.cfg.Name, w.cfg.Item.Project = name, name
	w.cfg.PollInterval, w.cfg.Item.PollInterval = time.Second, time.Second
	w.cfg.SupervisorInterval = 10 * time.Minute
	w.cfg.DailyRuns = 200 // never the daily limit
	u := &upgrade{t: t, ctx: ctx, c: c, w: w, name: name, pid: ProjectID(name),
		oldBuild: env.prev + "-" + name, newBuild: "current-" + name}
	t.Cleanup(func() {
		for _, id := range append([]string{u.pid}, u.expectMoved...) {
			c.TerminateWorkflow(context.Background(), id, "", "live test done")
		}
	})

	// The previous release: its workflow worker, and this process's
	// activities for its build.
	stopOld := startPreviousWorker(t, env, u.oldBuild)
	u.stopOldCore = sync.OnceFunc(liveActivities(t, c, w.a, u.oldBuild, CoreQueue))
	u.stopOldStages = sync.OnceFunc(liveActivities(t, c, w.a, u.oldBuild, CapabilityQueue(nil)))
	defer func() { u.stopOldCore(); u.stopOldStages() }()
	var stopNew func()
	defer func() {
		for _, g := range u.gates {
			g.open()
		}
		if stopNew != nil {
			stopNew()
		}
	}()
	// The cases share one server, and Temporal keeps a build current while
	// the next one lacks an active queue of it. The case before this one had
	// project queues, which a deployment on the previous release never had.
	setCurrentBuildWith(t, c, client.WorkerDeploymentSetCurrentVersionOptions{BuildID: u.oldBuild, IgnoreMissingTaskQueues: true})
	uc.before(u)

	// The upgrade: the old build stops; this build starts and becomes
	// current, and server start moves what the old build left open.
	stopOld()
	stopServer := liveServer(t, c, u.newBuild)
	// A worker of the project that owns the shared queues of 0.6.0.
	own := []string{ProjectQueue(name, CoreQueue), ProjectQueue(name, CapabilityQueue(nil))}
	stopActs := liveActivities(t, c, w.a, u.newBuild, append(own, SharedQueues(name, own)...)...)
	stopNew = func() { stopActs(); stopServer() }
	setCurrentBuild(t, c, u.newBuild)
	if os.Getenv("AGENT_LOOP_UPGRADE_NO_MOVE") != "1" {
		u.move()
	}
	uc.after(u)
	for _, wait := range u.waits {
		wait()
	}
}

// startPreviousWorker runs the previous release's workflow worker for build
// and returns its stop.
func startPreviousWorker(t *testing.T, env upgradeEnv, build string) func() {
	t.Helper()
	cmd := exec.Command(env.bin, "-test.run", "^TestUpgradeOldWorker$", "-test.timeout", "60m")
	cmd.Env = append(os.Environ(), "AGENT_LOOP_UPGRADE_ADDRESS="+env.addr, "AGENT_LOOP_UPGRADE_NAMESPACE="+env.ns, "AGENT_LOOP_UPGRADE_BUILD="+build)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	var mu sync.Mutex
	cmd.Stderr = writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logs.Write(p) })
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if sc.Text() == "upgrade worker ready" {
				close(ready)
			}
			mu.Lock()
			logs.WriteString(sc.Text() + "\n")
			mu.Unlock()
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		stdin.Close()
		select {
		case <-done:
		case <-time.After(time.Minute):
			cmd.Process.Kill()
			<-done
		}
	}
	t.Cleanup(stop)
	t.Cleanup(func() {
		if t.Failed() {
			mu.Lock()
			defer mu.Unlock()
			lines := strings.Split(logs.String(), "\n")
			if len(lines) > 300 {
				lines = lines[len(lines)-300:]
			}
			t.Logf("the previous release's worker's log, last lines:\n%s", strings.Join(lines, "\n"))
		}
	})
	select {
	case <-ready:
	case err := <-done:
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("the previous release's worker exited: %v\n%s", err, logs.String())
	case <-time.After(time.Minute):
		t.Fatal("the previous release's worker isn't ready within a minute")
	}
	return stop
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// move is server start's move on the new build: every workflow the old
// build left open moves, with nothing refused.
func (u *upgrade) move() {
	u.t.Helper()
	// The listing reads the visibility store, which lags the workflows'
	// last tasks a little.
	deadline := time.Now().Add(30 * time.Second)
	for {
		pinned, _, err := ListPinned(u.ctx, u.c)
		if err != nil {
			u.t.Fatal(err)
		}
		on := map[string]bool{}
		for _, p := range pinned {
			on[p.WorkflowID] = p.BuildID == u.oldBuild
		}
		missing := ""
		for _, id := range u.expectMoved {
			if !on[id] {
				missing = id
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			u.t.Fatalf("%s isn't listed on %s: pinned %+v", missing, u.oldBuild, pinned)
		}
		time.Sleep(500 * time.Millisecond)
	}
	var out, errOut bytes.Buffer
	if err := MovePinned(u.ctx, TemporalMover{Client: u.c}, openMoveDB(u.t), &recordingNotifier{}, u.newBuild, time.Now, &out, &errOut); err != nil {
		u.t.Fatal(err)
	}
	if errOut.Len() != 0 {
		u.t.Fatalf("server start's move: stderr %q, stdout %q", errOut.String(), out.String())
	}
	for _, id := range u.expectMoved {
		if want := fmt.Sprintf("moved %s from %s to %s\n", id, u.oldBuild, u.newBuild); !strings.Contains(out.String(), want) {
			u.t.Errorf("server start didn't move %s: stdout %q", id, out.String())
		}
	}
}

// startProject starts the project workflow with state.
func (u *upgrade) startProject(st *ProjectState) {
	u.t.Helper()
	if _, err := u.c.ExecuteWorkflow(u.ctx, client.StartWorkflowOptions{ID: u.pid, TaskQueue: CoreQueue}, ProjectWorkflow, ProjectInput{Config: u.w.cfg, State: st}); err != nil {
		u.t.Fatal(err)
	}
}

// until waits up to within for ok; on the old build it fails plainly, and
// after the move it names the workflows that stopped getting tasks.
func (u *upgrade) until(what string, within time.Duration, ok func() bool) {
	u.t.Helper()
	for end := time.Now().Add(within); !ok(); time.Sleep(500 * time.Millisecond) {
		if time.Now().After(end) {
			u.t.Fatalf("%s: not within %v; %s", what, within, u.stalled())
		}
	}
}

// stalled describes the open workflows of the project: their build and
// pending workflow task, to name those that get no workflow task.
func (u *upgrade) stalled() string {
	var b strings.Builder
	ids := append([]string{u.pid}, u.expectMoved...)
	for _, id := range ids {
		d, err := u.c.DescribeWorkflowExecution(u.ctx, id, "")
		if err != nil {
			fmt.Fprintf(&b, "%s: %v; ", id, err)
			continue
		}
		info := d.GetWorkflowExecutionInfo()
		if info.GetStatus() != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
			continue
		}
		vi := info.GetVersioningInfo()
		build := vi.GetDeploymentVersion().GetBuildId()
		if o := vi.GetVersioningOverride().GetPinned().GetVersion().GetBuildId(); o != "" {
			build = o
		}
		task := "no workflow task pending"
		if p := d.GetPendingWorkflowTask(); p != nil {
			task = fmt.Sprintf("workflow task %s since %s (stopped getting workflow tasks)", p.GetState(), p.GetScheduledTime().AsTime().Local().Format(time.TimeOnly))
		}
		for _, a := range d.GetPendingActivities() {
			task += fmt.Sprintf(", activity %s %s attempt %d (%s)", a.GetActivityType().GetName(), a.GetState(), a.GetAttempt(), a.GetLastFailure().GetMessage())
		}
		fmt.Fprintf(&b, "%s on build %q: %s; ", id, build, task)
	}
	u.w.rec.mu.Lock()
	defer u.w.rec.mu.Unlock()
	byItem := map[string][]string{}
	var order []string
	for _, d := range u.w.rec.decisions {
		if _, ok := byItem[d.Item.Item]; !ok {
			order = append(order, d.Item.Item)
		}
		byItem[d.Item.Item] = append(byItem[d.Item.Item], fmt.Sprintf("%s:%s", d.Record.Event, d.Item.State))
	}
	for _, it := range order {
		fmt.Fprintf(&b, "item %s: %v; ", it, byItem[it])
	}
	return b.String()
}

// itemState queries an item workflow's state.
func (u *upgrade) itemState(id string) core.State {
	var v ItemView
	if q, err := u.c.QueryWorkflow(u.ctx, id, "", QueryState); err == nil {
		_ = q.Get(&v)
	}
	return v.State.State
}

// lastState is the item's state in its last decision.
func (u *upgrade) lastState(item ports.ItemRef) core.State {
	u.w.rec.mu.Lock()
	defer u.w.rec.mu.Unlock()
	var st core.State
	for _, d := range u.w.rec.decisions {
		if d.Item.Item == string(item) {
			st = d.Item.State
		}
	}
	return st
}

// owner sends the owner's command to the item.
func (u *upgrade) owner(item ports.ItemRef, cmd core.Command) {
	u.t.Helper()
	if err := u.c.SignalWorkflow(u.ctx, u.itemID(item), "", SignalEvent, MustSignal(core.OwnerCommand{At: core.At{Time: time.Now()}, Command: cmd})); err != nil {
		u.t.Fatal(err)
	}
}

func (u *upgrade) itemID(item ports.ItemRef) string {
	return core.ClaimFor(u.name, string(item), 0).WorkflowID
}

// in waits for the item's last decision to leave it in state.
func (u *upgrade) in(item ports.ItemRef, state core.State) {
	u.t.Helper()
	u.until(fmt.Sprintf("item %s in %s", item, state), 2*time.Minute, func() bool { return u.lastState(item) == state })
}

// decisionsOf counts the item's decisions so far.
func (u *upgrade) decisionsOf(item ports.ItemRef) int {
	u.w.rec.mu.Lock()
	defer u.w.rec.mu.Unlock()
	n := 0
	for _, d := range u.w.rec.decisions {
		if d.Item.Item == string(item) {
			n++
		}
	}
	return n
}

// settles waits, after the move, for the item to merge, or to escalate
// again after deciding something on the new build (TECHNICAL-SPEC §14:
// "drives each to merge or escalation"). The fake git of this harness
// can't merge a moved base into a branch, so an item whose base moved
// when another merged first escalates on its base updates instead.
func (u *upgrade) settles(item ports.ItemRef) func() {
	before := u.decisionsOf(item)
	return func() {
		u.t.Helper()
		u.until(fmt.Sprintf("item %s merges or escalates after the upgrade", item), 4*time.Minute, func() bool {
			if it, err := u.w.f.Tracker().Item(u.ctx, item); err == nil && it.CloseReason == ports.CloseCompleted {
				return true
			}
			return u.decisionsOf(item) > before && u.lastState(item) == core.StateEscalated
		})
	}
}

// ends waits, after the move, for a workflow to complete.
func (u *upgrade) ends(id string) func() {
	return func() {
		u.t.Helper()
		u.until(id+" ends after the upgrade", 3*time.Minute, func() bool {
			d, err := u.c.DescribeWorkflowExecution(u.ctx, id, "")
			return err == nil && d.GetWorkflowExecutionInfo().GetStatus() == enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED
		})
	}
}

// gate holds a handler until released.
type gate struct {
	started, release chan struct{}
	once, closeOnce  sync.Once
}

// newGate makes a gate that runUpgrade opens as it returns, before its
// workers stop, so a failed test's held agent runs end.
func (u *upgrade) newGate() *gate {
	g := &gate{started: make(chan struct{}), release: make(chan struct{})}
	u.gates = append(u.gates, g)
	return g
}

// open releases the held handler, once.
func (g *gate) open() { g.closeOnce.Do(func() { close(g.release) }) }

func (g *gate) hold(next handler) handler {
	return func(h *harness, in contract.Input, out string) string {
		g.once.Do(func() { close(g.started) })
		<-g.release
		return next(h, in, out)
	}
}

func (u *upgrade) wait(g *gate, what string) {
	u.t.Helper()
	select {
	case <-g.started:
	case <-time.After(2 * time.Minute):
		u.t.Fatalf("%s didn't start within two minutes; %s", what, u.stalled())
	}
}

// byItem dispatches a stage's runs to each item's handler.
func byItem(hs map[ports.ItemRef]handler) handler {
	return func(h *harness, in contract.Input, out string) string {
		if f, ok := hs[ports.ItemRef(in.Item.Ref)]; ok {
			return f(h, in, out)
		}
		h.t.Errorf("no handler for %s's %s", in.Item.Ref, in.Stage)
		return resultJSON(in, "failed", map[string]any{"reason": "no handler"})
	}
}

// clearing is a review that rules every earlier finding addressed and
// finds nothing new.
func clearing() handler {
	return func(h *harness, in contract.Input, out string) string {
		rulings := map[string]contract.FindingStatus{}
		for _, id := range in.Review.RuleFindings {
			rulings[id] = contract.StatusAddressed
		}
		return reviewer(rulings, nil)(h, in, out)
	}
}

// fixing is an address run that answers every finding fixed with a new
// commit, whose required gate then passes.
func fixing(branch string) handler {
	address := addresser(contract.ReplyFixed, "", branch)
	return func(h *harness, in contract.Input, out string) string {
		res := address(h, in, out)
		if err := h.f.SetGate(h.head(branch), "ci", ports.GatePass); err != nil {
			h.t.Errorf("gate: %v", err)
		}
		return res
	}
}

// nth runs first for a handler's first n runs, then rest.
func nth(n int, first, rest handler) handler {
	var mu sync.Mutex
	runs := 0
	return func(h *harness, in contract.Input, out string) string {
		mu.Lock()
		runs++
		k := runs
		mu.Unlock()
		if k <= n {
			return first(h, in, out)
		}
		return rest(h, in, out)
	}
}

// escalation is the item's escalation reason, from its workflow.
func (u *upgrade) escalation(item ports.ItemRef) string {
	var v ItemView
	if q, err := u.c.QueryWorkflow(u.ctx, u.itemID(item), "", QueryState); err == nil && q.Get(&v) == nil && v.State.Escalation != nil {
		return v.State.Escalation.Reason
	}
	return ""
}

// merges waits, after the move, for the item to merge (review R2: an item
// on an unchanged base must reach merge on the new build).
func (u *upgrade) merges(item ports.ItemRef) func() {
	return func() {
		u.t.Helper()
		u.until(fmt.Sprintf("item %s merges after the upgrade", item), 3*time.Minute, func() bool {
			it, err := u.w.f.Tracker().Item(u.ctx, item)
			return err == nil && it.CloseReason == ports.CloseCompleted
		})
	}
}

// settled checks, at the end, that an item that settled by escalating did
// so on its base updates, the one escalation this harness can't avoid
// (work plan #531 D13).
func (u *upgrade) settled(items ...ports.ItemRef) func() {
	return func() {
		u.t.Helper()
		for _, item := range items {
			if it, err := u.w.f.Tracker().Item(u.ctx, item); err == nil && it.CloseReason == ports.CloseCompleted {
				continue
			}
			if r := u.escalation(item); r != core.ReasonBaseUpdateLimit {
				u.t.Errorf("item %s escalated with %q after the upgrade, want a merge or %s; %s", item, r, core.ReasonBaseUpdateLimit, u.stalled())
			}
		}
	}
}

// The first project: on the old build, item A waits for its review
// (in_review), B is paused, C is escalated for the owner (needs_owner), D
// waits for its gate (checking), E's implement runs (implementing), F's
// address runs (addressing), G waits for its gate after an approving
// review (merging), H is blocked on an open dependency, and a mint runs.
// After the move A, released first on an unchanged base, must merge; the
// others merge, or escalate on their base updates once A has merged.
type itemsAndMint struct {
	a, b, cc, d, e, f, g, h, dep       ports.ItemRef
	review, implB, implE, addrF, mintG *gate
}

func itemsAndMintBefore(u *upgrade) {
	w := u.w
	s := &itemsAndMint{a: w.item(), b: w.item(), cc: w.item(), d: w.item(), e: w.item(), f: w.item(), g: w.item(), h: w.item(),
		review: u.newGate(), implB: u.newGate(), implE: u.newGate(), addrF: u.newGate(), mintG: u.newGate()}
	// H's dependency: an item nobody marked ready, so it stays open.
	dep, err := w.f.NewItem(fake.Owner, "dependency", "body", ports.MarkerTypeFeature)
	if err != nil {
		u.t.Fatal(err)
	}
	s.dep = dep
	u.items = s
	w.cfg.Pick.WIP = 8
	w.cfg.AgentRuns = 16
	branch := func(it ports.ItemRef) string { return "agent/" + string(it) }
	needsOwnerOnce := nth(1, func(h *harness, in contract.Input, out string) string {
		write(h.t, out, "q.md", "Which API?")
		return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
	}, passing(branch(s.cc)))
	blockedOnce := nth(1, func(h *harness, in contract.Input, out string) string {
		return resultJSON(in, "blocked", map[string]any{"reason_file": write(h.t, out, "why.md", "needs the other item"), "dependency": string(dep)})
	}, passing(branch(s.h)))
	// G's review approves, and its gate is then pending again, so the
	// merge check waits for it.
	approveG := func(h *harness, in contract.Input, out string) string {
		res := approving()(h, in, out)
		if err := h.f.SetGate(h.head(branch(s.g)), "ci", ports.GatePending); err != nil {
			h.t.Errorf("gate: %v", err)
		}
		return res
	}
	w.handle(contract.StageImplement, byItem(map[ports.ItemRef]handler{
		s.a:  passing(branch(s.a)),
		s.b:  s.implB.hold(passing(branch(s.b))),
		s.cc: needsOwnerOnce,
		s.d:  implementer(branch(s.d)),
		s.e:  s.implE.hold(passing(branch(s.e))),
		s.f:  passing(branch(s.f)),
		s.g:  passing(branch(s.g)),
		s.h:  blockedOnce,
	}))
	w.handle(contract.StageReview, byItem(map[ports.ItemRef]handler{
		s.a:  s.review.hold(approving()),
		s.b:  approving(),
		s.cc: approving(),
		s.e:  approving(),
		s.f:  nth(1, reviewer(nil, []newF{{score: 4}}), clearing()),
		s.g:  nth(1, approveG, approving()),
		s.h:  approving(),
	}))
	w.handle(contract.StageAddress, byItem(map[ports.ItemRef]handler{
		s.f: s.addrF.hold(fixing(branch(s.f))),
	}))
	w.handle(contract.StageMint, s.mintG.hold(minter("004-next", validPlan("plans/004-next", "004-next"))))
	u.startProject(nil)
	u.expectMoved = []string{u.itemID(s.a), u.itemID(s.b), u.itemID(s.cc), u.itemID(s.d), u.itemID(s.e), u.itemID(s.f), u.itemID(s.g), u.itemID(s.h)}

	u.wait(s.implB, "B's implement")
	u.owner(s.b, core.CommandPause)
	s.implB.open()
	u.in(s.b, core.StatePaused)
	u.wait(s.review, "A's review")
	u.in(s.a, core.StateInReview)
	u.in(s.cc, core.StateEscalated)
	u.in(s.d, core.StateChecking)
	u.wait(s.implE, "E's implement")
	u.in(s.e, core.StateImplementing)
	u.wait(s.addrF, "F's address")
	u.in(s.f, core.StateAddressing)
	u.in(s.g, core.StateMerging)
	u.in(s.h, core.StateBlocked)

	h, err := u.c.UpdateWorkflow(u.ctx, client.UpdateWorkflowOptions{WorkflowID: u.pid, UpdateName: UpdateMint, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err != nil {
		u.t.Fatal(err)
	}
	var reply MintReply
	if err := h.Get(u.ctx, &reply); err != nil || reply.Refused != "" {
		u.t.Fatalf("mint = %+v, %v", reply, err)
	}
	u.wait(s.mintG, "the mint")
	u.expectMoved = append(u.expectMoved, MintWorkflowID(u.name))
}

func itemsAndMintAfter(u *upgrade) {
	s := u.items
	settleB, settleC, settleE, settleF, settleG, settleH := u.settles(s.b), u.settles(s.cc), u.settles(s.e), u.settles(s.f), u.settles(s.g), u.settles(s.h)
	s.review.open()
	u.waits = append(u.waits,
		u.merges(s.a),
		func() {
			u.owner(s.b, core.CommandResume)
			if err := u.w.f.SetMarker(fake.Owner, s.cc, ports.MarkerNeedsOwner, false); err != nil {
				u.t.Fatal(err)
			}
			u.owner(s.d, core.CommandPause)
			s.implE.open()
			s.addrF.open()
			if err := u.w.f.SetGate(u.w.head("agent/"+string(s.g)), "ci", ports.GatePass); err != nil {
				u.t.Fatal(err)
			}
			if err := u.w.f.CloseItem(fake.Owner, s.dep, ports.CloseCompleted); err != nil {
				u.t.Fatal(err)
			}
			s.mintG.open()
		},
		settleB, settleC, settleE, settleF, settleG, settleH,
		u.settled(s.b, s.cc, s.e, s.f, s.g, s.h),
		func() {
			u.in(s.d, core.StatePaused)
			u.owner(s.d, core.CommandAbort)
			u.in(s.d, core.StateAborted)
		},
		u.ends(MintWorkflowID(u.name)),
	)
}

// The third project: escalations and waits under a tighter policy, with
// items continuing as new every few decisions. On the old build R is
// escalated at the round limit, X escalated on a failed gate, and W waits
// for its provider's limit to end. After the move the owner resumes R and
// fixes X's gate and resumes it, W's wait ends; each merges, or escalates
// on its base updates, and R's workflow continues as new on the new build.
type escalations struct {
	r, x, w ports.ItemRef
	runR    string
	moved   atomic.Bool // R's reviews find a blocking issue until the move
}

func escalationsBefore(u *upgrade) {
	w := u.w
	s := &escalations{r: w.item(), x: w.item(), w: w.item()}
	implW := u.newGate()
	u.esc = s
	w.cfg.Pick.WIP = 3
	w.cfg.AgentRuns = 6
	w.cfg.Item.Policy.MaxRounds = 1
	w.cfg.Item.Policy.NoGateFixes = true
	w.cfg.Item.EventLimit = 4
	branch := func(it ports.ItemRef) string { return "agent/" + string(it) }
	w.handle(contract.StageImplement, byItem(map[ports.ItemRef]handler{
		s.r: passing(branch(s.r)),
		s.x: failingCI(branch(s.x)),
		// W's implement waits until R and X are escalated, since its
		// provider's limit holds the project's agent runs; the limit ends
		// two and a half minutes on, after the move.
		s.w: implW.hold(limitedThen(1, 150*time.Second, "claude:w", passing(branch(s.w)))),
	}))
	w.handle(contract.StageReview, byItem(map[ports.ItemRef]handler{
		s.r: func(h *harness, in contract.Input, out string) string {
			if s.moved.Load() {
				return clearing()(h, in, out)
			}
			return reviewer(nil, []newF{{score: 4}})(h, in, out)
		},
		s.x: approving(),
		s.w: approving(),
	}))
	w.handle(contract.StageAddress, byItem(map[ports.ItemRef]handler{
		s.r: fixing(branch(s.r)),
	}))
	u.startProject(nil)
	u.expectMoved = []string{u.itemID(s.r), u.itemID(s.x), u.itemID(s.w)}
	u.in(s.r, core.StateEscalated)
	u.in(s.x, core.StateEscalated)
	implW.open()
	u.in(s.w, core.StateWaitingLimit)
	if r := u.escalation(s.r); r != core.ReasonRoundLimit {
		u.t.Fatalf("R escalated with %q, want %s", r, core.ReasonRoundLimit)
	}
	if r := u.escalation(s.x); r != core.ReasonGateFailed {
		u.t.Fatalf("X escalated with %q, want %s", r, core.ReasonGateFailed)
	}
	if u.lastState(s.w) != core.StateWaitingLimit {
		u.t.Fatal("W's provider wait ended before the upgrade")
	}
}

func escalationsAfter(u *upgrade) {
	s := u.esc
	s.runR = u.runOf(u.itemID(s.r))
	s.moved.Store(true)
	settleR, settleX, settleW := u.settles(s.r), u.settles(s.x), u.settles(s.w)
	if err := u.w.f.SetMarker(fake.Owner, s.r, ports.MarkerNeedsOwner, false); err != nil {
		u.t.Fatal(err)
	}
	if err := u.w.f.SetGate(u.w.head("agent/"+string(s.x)), "ci", ports.GatePass); err != nil {
		u.t.Fatal(err)
	}
	if err := u.w.f.SetMarker(fake.Owner, s.x, ports.MarkerNeedsOwner, false); err != nil {
		u.t.Fatal(err)
	}
	u.waits = append(u.waits, settleR, settleX, settleW, u.settled(s.r, s.x, s.w), u.anyMerged(s.r, s.x, s.w),
		func() {
			if run := u.runOf(u.itemID(s.r)); run == s.runR {
				u.t.Errorf("R's workflow didn't continue as new on the new build (run %s)", run)
			}
		})
}

// The fourth project: agent-run slots through the deployment workflow. On
// the old build, with one slot, S's implement holds it and T waits for a
// slot. After the move S's run ends, T gets the slot, and both merge or
// escalate on their base updates.
type slotsCase struct {
	s, t ports.ItemRef
	impl *gate
}

func slotsBefore(u *upgrade) {
	w := u.w
	sc := &slotsCase{s: w.item(), t: w.item(), impl: u.newGate()}
	u.slots = sc
	w.cfg.Pick.WIP = 2
	w.cfg.AgentRuns = 1
	if _, err := u.c.SignalWithStartWorkflow(u.ctx, DeploymentID, SignalLimits, LimitsSignal{AgentRuns: 1},
		client.StartWorkflowOptions{ID: DeploymentID, TaskQueue: CoreQueue}, DeploymentWorkflow, DeploymentState{}); err != nil {
		u.t.Fatal(err)
	}
	u.t.Cleanup(func() { u.c.TerminateWorkflow(context.Background(), DeploymentID, "", "live test done") })
	var mu sync.Mutex
	var holder ports.ItemRef
	w.handle(contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		it := ports.ItemRef(in.Item.Ref)
		mu.Lock()
		held := holder == ""
		if held {
			holder = it
		}
		mu.Unlock()
		if held {
			sc.impl.once.Do(func() { close(sc.impl.started) })
			<-sc.impl.release
		}
		return passing("agent/"+string(it))(h, in, out)
	})
	w.handle(contract.StageReview, approving())
	u.startProject(nil)
	u.expectMoved = []string{u.itemID(sc.s), u.itemID(sc.t)}
	u.wait(sc.impl, "the first implement")
	u.until("the other item waits for a slot", 2*time.Minute, func() bool {
		var v ProjectView
		if q, err := u.c.QueryWorkflow(u.ctx, u.pid, "", QueryState); err == nil && q.Get(&v) == nil {
			return len(v.State.Slots.Held) == 1 && len(v.State.Slots.Waiting) == 1 && v.State.Slots.Waiting[0].Told
		}
		return false
	})
}

func slotsAfter(u *upgrade) {
	sc := u.slots
	settleS, settleT := u.settles(sc.s), u.settles(sc.t)
	sc.impl.open()
	u.waits = append(u.waits, settleS, settleT, u.settled(sc.s, sc.t), u.anyMerged(sc.s, sc.t))
}

// anyMerged fails unless at least one of the items merged.
func (u *upgrade) anyMerged(items ...ports.ItemRef) func() {
	return func() {
		u.t.Helper()
		for _, item := range items {
			if it, err := u.w.f.Tracker().Item(u.ctx, item); err == nil && it.CloseReason == ports.CloseCompleted {
				return
			}
		}
		u.t.Errorf("none of %v merged after the upgrade; %s", items, u.stalled())
	}
}

// runOf is a workflow's current run ID, or "".
func (u *upgrade) runOf(id string) string {
	d, err := u.c.DescribeWorkflowExecution(u.ctx, id, "")
	if err != nil {
		return ""
	}
	return d.GetWorkflowExecutionInfo().GetExecution().GetRunId()
}

// The second project: a plan whose proposal someone else merged waits in
// materialise_escalated on the old build; after the upgrade the owner
// abandons it.
func planBefore(u *upgrade) {
	w := u.w
	w.cfg.Pick.Types = []string{"bug"}
	other := ports.Actor{ID: "777", Login: "someone", Kind: ports.ActorHuman}
	if err := w.f.AddAdmin(other); err != nil {
		u.t.Fatal(err)
	}
	if _, err := w.f.PushFiles(fake.Owner, "plan-003-auth", twoTaskPlan("plans/003-auth", "003-auth")); err != nil {
		u.t.Fatal(err)
	}
	prop, err := w.f.OpenChange(fake.Owner, "", "plan-003-auth")
	if err != nil {
		u.t.Fatal(err)
	}
	u.startProject(&ProjectState{Plans: []core.PlanState{{State: core.StatePlanProposed, WorkflowID: MintWorkflowID(u.name), MintID: "mint-1", PlanKey: "003-auth", Proposal: string(prop)}}})
	time.Sleep(3 * time.Second) // the project's first poll sets its cursors; the merge comes after
	if err := w.f.MergeChange(other, prop); err != nil {
		u.t.Fatal(err)
	}
	planID := PlanWorkflowID(u.name, "003-auth")
	u.until("the plan escalates", 2*time.Minute, func() bool {
		var v PlanView
		if q, err := u.c.QueryWorkflow(u.ctx, planID, "", QueryState); err == nil {
			_ = q.Get(&v)
		}
		return v.State.State == core.StateMaterialiseEscalated
	})
	u.expectMoved = []string{planID}
}

func planAfter(u *upgrade) {
	planID := PlanWorkflowID(u.name, "003-auth")
	u.waits = append(u.waits, func() {
		ctx, cancel := context.WithTimeout(u.ctx, 3*time.Minute)
		defer cancel()
		h, err := u.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{WorkflowID: planID, UpdateName: UpdatePlanAbandon, WaitForStage: client.WorkflowUpdateStageCompleted})
		if err != nil {
			u.t.Fatalf("abandoning the plan after the upgrade: %v; %s", err, u.stalled())
		}
		var reply PlanAbandonReply
		if err := h.Get(ctx, &reply); err != nil || !reply.Abandoned {
			u.t.Fatalf("abandon = %+v, %v; %s", reply, err, u.stalled())
		}
	}, u.ends(planID))
}

// The fifth project: work the previous release left on the shared queues.
// Its worker stops, so a run of the item waits on cap:agent and a poll of
// the project waits on core, when the server stops too. After the
// upgrade this build's worker runs both from there, and what the workflows
// schedule next goes to the project's own queues (TECHNICAL-SPEC §6.4 "The
// shared queues of 0.6.0", 0.7.0 plan D2).
type queuedCase struct {
	item ports.ItemRef
}

func queuedBefore(u *upgrade) {
	w := u.w
	q := &queuedCase{item: w.item()}
	u.queued = q
	w.handle(contract.StageImplement, passing("agent/"+string(q.item)))
	w.handle(contract.StageReview, approving())
	// The worker on core stops between two polls, since an activity it had
	// just taken would wait for its time limit, not for a worker.
	w.cfg.PollInterval = 15 * time.Second
	u.stopOldStages()
	u.startProject(nil)
	id := u.itemID(q.item)
	u.expectMoved = []string{id}
	u.until("the implement waits on cap:agent", 2*time.Minute, func() bool {
		return slices.Equal(u.pendingActivities(id), []string{"RunStage Scheduled"}) && len(u.pendingActivities(u.pid)) == 0
	})
	u.stopOldCore()
	u.until("a poll waits on core", 2*time.Minute, func() bool {
		return slices.Equal(u.pendingActivities(u.pid), []string{"Poll Scheduled"})
	})
	if n := w.runs(contract.StageImplement); n != 0 {
		u.t.Fatalf("%d implements ran before the upgrade", n)
	}
}

// pendingActivities are the workflow's unfinished activities, each with its
// type and state: Scheduled while it waits for a worker, then Started.
func (u *upgrade) pendingActivities(id string) []string {
	d, err := u.c.DescribeWorkflowExecution(u.ctx, id, "")
	if err != nil {
		return []string{err.Error()}
	}
	var out []string
	for _, a := range d.GetPendingActivities() {
		out = append(out, a.GetActivityType().GetName()+" "+a.GetState().String())
	}
	return out
}

func queuedAfter(u *upgrade) {
	item := u.queued.item
	u.waits = append(u.waits, u.merges(item), func() {
		// The implement ran from the queue it waited on, once, and the
		// review from the project's own.
		want := []string{CapabilityQueue(nil), ProjectQueue(u.name, CapabilityQueue(nil))}
		if got := u.queuesOf(u.itemID(item), func(typ string) bool { return typ == "RunStage" }); !slices.Equal(got, want) {
			u.t.Errorf("the stage runs' queues %v, want %v", got, want)
		}
		if n := u.w.runs(contract.StageImplement); n != 1 {
			u.t.Errorf("%d implements, want one", n)
		}
		// The project went on past the poll that waited on core.
		qs := u.queuesOf(u.pid, func(string) bool { return true })
		if first, last := qs[0], qs[len(qs)-1]; first != CoreQueue || last != ProjectQueue(u.name, CoreQueue) {
			u.t.Errorf("the project's activities went from %s to %s, want from %s to its own queue", first, last, CoreQueue)
		}
	})
}

// queuesOf are the task queues of the workflow's activities whose type is
// wanted, in the order they were scheduled.
func (u *upgrade) queuesOf(id string, wanted func(typ string) bool) []string {
	u.t.Helper()
	h, err := FetchHistory(u.ctx, u.c, id, u.runOf(id))
	if err != nil {
		u.t.Fatal(err)
	}
	var out []string
	for _, e := range h.Events {
		if a := e.GetActivityTaskScheduledEventAttributes(); a != nil && wanted(a.GetActivityType().GetName()) {
			out = append(out, a.GetTaskQueue().GetName())
		}
	}
	return out
}
