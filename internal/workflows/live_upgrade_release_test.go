package workflows

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
// The old build stops items in in_review, paused, escalated (needs-owner)
// and checking, and a mint in progress; in a second project, a plan in
// materialise_escalated. Then the old build stops and this build's
// workers start and become current, and server start's move
// (MovePinned with the Temporal mover) moves every pinned workflow. The
// owner resumes, removes needs-owner, pauses and aborts, and abandons the
// plan, and the held agent runs finish: every item merges, escalates or ends, the
// mint finishes and the plan ends. A workflow that gets no workflow task
// (left on the stopped build) fails the test, naming it; with
// AGENT_LOOP_UPGRADE_NO_MOVE=1 the move is skipped, to show that.
func TestLiveTemporal_Upgrade(t *testing.T) {
	c, addr, ns := liveDevServer(t)
	prev := previousRelease(t)
	bin := buildPreviousWorker(t, "v"+prev)
	t.Run("items_and_mint", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradeItemsAndMint)
	})
	t.Run("plan", func(t *testing.T) {
		runUpgrade(t, c, upgradeEnv{bin: bin, addr: addr, ns: ns, prev: prev}, upgradePlan)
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
	gates              []*gate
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
	stopOldActs := liveWorkersWith(t, c, w.a, u.oldBuild, false, CoreQueue, CapabilityQueue(nil))
	defer stopOldActs()
	var stopNew func()
	defer func() {
		for _, g := range u.gates {
			g.open()
		}
		if stopNew != nil {
			stopNew()
		}
	}()
	setCurrentBuild(t, c, u.oldBuild)
	uc.before(u)

	// The upgrade: the old build stops; this build starts and becomes
	// current, and server start moves what the old build left open.
	stopOld()
	stopNew = liveWorkers(t, c, w.a, u.newBuild)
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
		u.until(fmt.Sprintf("item %s merges or escalates after the upgrade", item), 3*time.Minute, func() bool {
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

// The first project: on the old build, item A waits for its review
// (in_review), B is paused, C is escalated for the owner, D waits for its
// gate (checking), and a mint runs.
type itemsAndMint struct {
	a, b, cc, d          ports.ItemRef
	review, implB, mintG *gate
}

func itemsAndMintBefore(u *upgrade) {
	w := u.w
	s := &itemsAndMint{a: w.item(), b: w.item(), cc: w.item(), d: w.item(), review: u.newGate(), implB: u.newGate(), mintG: u.newGate()}
	u.items = s
	w.cfg.Pick.WIP = 4
	w.cfg.AgentRuns = 8
	asked := false
	var mu sync.Mutex
	implC := passing("agent/" + string(s.cc))
	w.handle(contract.StageImplement, byItem(map[ports.ItemRef]handler{
		s.a: passing("agent/" + string(s.a)),
		s.b: s.implB.hold(passing("agent/" + string(s.b))),
		s.cc: func(h *harness, in contract.Input, out string) string {
			mu.Lock()
			first := !asked
			asked = true
			mu.Unlock()
			if first {
				write(h.t, out, "q.md", "Which API?")
				return resultJSON(in, "needs_owner", map[string]any{"question_file": "q.md"})
			}
			return implC(h, in, out)
		},
		s.d: implementer("agent/" + string(s.d)),
	}))
	w.handle(contract.StageReview, byItem(map[ports.ItemRef]handler{
		s.a:  s.review.hold(approving()),
		s.b:  approving(),
		s.cc: approving(),
	}))
	w.handle(contract.StageMint, s.mintG.hold(minter("004-next", validPlan("plans/004-next", "004-next"))))
	u.startProject(nil)

	u.wait(s.implB, "B's implement")
	u.owner(s.b, core.CommandPause)
	s.implB.open()
	u.in(s.b, core.StatePaused)
	u.wait(s.review, "A's review")
	u.in(s.a, core.StateInReview)
	u.in(s.cc, core.StateEscalated)
	u.in(s.d, core.StateChecking)

	h, err := u.c.UpdateWorkflow(u.ctx, client.UpdateWorkflowOptions{WorkflowID: u.pid, UpdateName: UpdateMint, WaitForStage: client.WorkflowUpdateStageCompleted})
	if err != nil {
		u.t.Fatal(err)
	}
	var reply MintReply
	if err := h.Get(u.ctx, &reply); err != nil || reply.Refused != "" {
		u.t.Fatalf("mint = %+v, %v", reply, err)
	}
	u.wait(s.mintG, "the mint")
	u.expectMoved = []string{u.itemID(s.a), u.itemID(s.b), u.itemID(s.cc), u.itemID(s.d), MintWorkflowID(u.name)}
}

func itemsAndMintAfter(u *upgrade) {
	s := u.items
	settleA, settleB, settleC := u.settles(s.a), u.settles(s.b), u.settles(s.cc)
	s.review.open()
	u.owner(s.b, core.CommandResume)
	if err := u.w.f.SetMarker(fake.Owner, s.cc, ports.MarkerNeedsOwner, false); err != nil {
		u.t.Fatal(err)
	}
	u.owner(s.d, core.CommandPause)
	s.mintG.open()
	u.waits = append(u.waits,
		settleA, settleB, settleC,
		func() {
			u.in(s.d, core.StatePaused)
			u.owner(s.d, core.CommandAbort)
			u.in(s.d, core.StateAborted)
		},
		u.ends(MintWorkflowID(u.name)),
	)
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
