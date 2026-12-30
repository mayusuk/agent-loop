package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/api"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/releasegate"
	"github.com/mayusuk/agent-loop/internal/runners"
)

// The real-delivery harness: delivery's outcome checks and its one-retry
// rule, against the GitHub stand-in (githubtest) and a stand-in loop whose
// agent is the fake claude (handlers/internal/testing/fakeclaude). No test
// here calls Claude or GitHub.

// behave is what the stand-in loop does for one attempt.
type behave struct {
	stall        bool // nothing merges
	noReview     bool
	ciFails      bool                     // ci is red on the merged head
	openFinding  bool                     // a review finding at or above the threshold, never answered
	lowFinding   bool                     // an open finding below the threshold
	badBoard     bool                     // the board row has no state
	noRow        bool                     // the item never appears on the board
	escalate     string                   // the board shows this state (escalated or blocked) and nothing merges
	closeNoMerge bool                     // the issue is closed as not done, with no merge
	rounds       []contract.FindingStatus // two review rounds: F1 (score 5) has these statuses, in order
}

type deliveryHarness struct {
	t        *testing.T
	srv      *githubtest.Server
	d        *delivery
	claude   string
	script   []behave // by attempt, then the last one repeats
	mu       sync.Mutex
	rows     map[string]*apiv1.BoardItem
	coder    ports.Actor
	reviewer ports.Actor
	attempts int
	wg       sync.WaitGroup
	boardErr bool // every board read fails
	seen     int  // board reads that returned a row
}

func actorOfUser(u *githubtest.User) ports.Actor {
	k := ports.ActorHuman
	if u.Type == "Bot" {
		k = ports.ActorBot
	}
	return ports.Actor{ID: strconv.FormatInt(u.ID, 10), Login: u.Login, Kind: k}
}

var (
	fakeClaudeOnce sync.Once
	fakeClaudePath string
	fakeClaudeErr  error
)

// fakeClaudeBinary builds the fake claude once for the package and runs it
// once, so the first exec of a fresh binary (which macOS assesses, about
// 0.15s, longer under a loaded full suite) never lands inside a test's
// attempt. The directory is removed by TestMain.
func fakeClaudeBinary(t *testing.T) string {
	t.Helper()
	fakeClaudeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fakeclaude")
		if err != nil {
			fakeClaudeErr = err
			return
		}
		fakeClaudeDir = dir
		fakeClaudePath = filepath.Join(dir, "claude")
		if out, err := exec.Command("go", "build", "-o", fakeClaudePath, "github.com/mayusuk/agent-loop/handlers/internal/testing/fakeclaude").CombinedOutput(); err != nil {
			fakeClaudeErr = fmt.Errorf("building the fake claude: %v\n%s", err, out)
			return
		}
		exec.Command(fakeClaudePath).Run() // warm-up; its exit status does not matter
	})
	if fakeClaudeErr != nil {
		t.Fatal(fakeClaudeErr)
	}
	return fakeClaudePath
}

var fakeClaudeDir string

func TestMain(m *testing.M) {
	// The local runner starts these commands of the running binary, which is
	// the test's here.
	if len(os.Args) > 1 && (os.Args[1] == runners.SuperviseCommand || os.Args[1] == runners.CredentialHelperCommand) {
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
	// init and project remove call the server on the deployment's socket. A test
	// that kept the default socket would reach the one the owner runs.
	home, _ := os.UserHomeDir()
	owners := filepath.Join(home, ".config", "agent-loop", "api.sock")
	serverListens = func(path string) (bool, error) {
		if path == owners {
			panic("a test would call the owner's own server on " + path)
		}
		return api.Listening(path)
	}
	code := m.Run()
	if fakeClaudeDir != "" {
		os.RemoveAll(fakeClaudeDir)
	}
	os.Exit(code)
}

func newDeliveryHarness(t *testing.T, script ...behave) *deliveryHarness {
	t.Helper()
	claude := fakeClaudeBinary(t)
	srv := githubtest.New("acme", "e2e")
	t.Cleanup(srv.Close)
	owner := srv.AddUser(1001, "owner", "User")
	coder := srv.AddUser(9001, "e2e-coder[bot]", "Bot")
	reviewer := srv.AddUser(9002, "e2e-reviewer[bot]", "Bot")
	loop := srv.AddUser(9003, "e2e-loop[bot]", "Bot")
	for _, l := range github.DefaultLabels {
		srv.CreateLabel(l)
	}
	srv.SetPermission(owner, "admin")
	srv.SetPermission(reviewer, "read")
	srv.SetAppID(coder, 501)
	srv.SetAppID(reviewer, 502)
	srv.SetAppID(loop, 503)
	srv.RequireChecks("ci")
	c, err := github.NewClient(github.ClientConfig{BaseURL: srv.URL, Repo: "acme/e2e", Now: srv.Now,
		Tokens: map[ports.Identity]github.TokenSource{ports.IdentityLoop: github.StaticToken(loop.Token),
			ports.IdentityCoder: github.StaticToken(coder.Token), ports.IdentityReviewer: github.StaticToken(reviewer.Token)}})
	if err != nil {
		t.Fatal(err)
	}
	ids := github.Identities{Coder: actorOfUser(coder), Reviewer: actorOfUser(reviewer), Loop: actorOfUser(loop)}
	tr, err := github.NewTracker(c, github.TrackerConfig{Identities: ids})
	if err != nil {
		t.Fatal(err)
	}
	host, err := github.NewHost(c, github.HostConfig{Identities: ids, Owners: []string{"1001"},
		Apps: github.AppIDs{Coder: 501, Reviewer: 502, Loop: 503}})
	if err != nil {
		t.Fatal(err)
	}
	drv := &githubtest.Driver{BaseURL: srv.URL, Repo: "acme/e2e", Owner: actorOfUser(owner), Tokens: map[string]string{}}
	for _, u := range []*githubtest.User{owner, coder, reviewer, loop} {
		drv.Tokens[strconv.FormatInt(u.ID, 10)] = u.Token
	}
	h := &deliveryHarness{t: t, srv: srv, claude: claude, script: script, rows: map[string]*apiv1.BoardItem{},
		coder: actorOfUser(coder), reviewer: actorOfUser(reviewer)}
	h.d = &delivery{project: "e2e", tracker: tr, host: host, drv: drv, owner: actorOfUser(owner), threshold: 4, gate: "ci",
		deadline: 30 * time.Second, poll: 20 * time.Millisecond, settle: time.Second, logf: t.Logf,
		board: func(context.Context) (*apiv1.BoardReply, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.boardErr {
				return nil, errors.New("the API socket is down")
			}
			var items []*apiv1.BoardItem
			for _, r := range h.rows {
				if it, err := h.d.tracker.Item(context.Background(), ports.ItemRef(r.Item)); err == nil && it.CloseReason != ports.CloseOpen {
					continue // a closed item leaves the board
				}
				items = append(items, &apiv1.BoardItem{Item: r.Item, State: r.State, NextAction: r.NextAction, WaitReason: r.WaitReason})
			}
			if len(items) > 0 {
				h.seen++
			}
			return &apiv1.BoardReply{Projects: []*apiv1.ProjectBoard{{Items: items}}}, nil
		}}
	h.d.filed = func(item ports.ItemRef, title string, n int) {
		h.mu.Lock()
		h.attempts++
		b := h.script[min(h.attempts, len(h.script))-1]
		h.mu.Unlock()
		h.wg.Add(1)
		go func() { defer h.wg.Done(); h.loop(item, b) }()
	}
	t.Cleanup(h.wg.Wait)
	return h
}

func (h *deliveryHarness) row(item ports.ItemRef, state, next string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if state == "gone" {
		delete(h.rows, string(item))
		return
	}
	h.rows[string(item)] = &apiv1.BoardItem{Item: string(item), State: state, NextAction: next}
}

// waitSeen blocks until a board read has returned a row since this call, so
// a fast stand-in never merges before the delivery has looked.
func (h *deliveryHarness) waitSeen() {
	h.mu.Lock()
	from := h.seen
	h.mu.Unlock()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		n, down := h.seen, h.boardErr
		h.mu.Unlock()
		if n > from || down { // an unreadable board never shows a row
			return
		}
	}
}

// loop is the stand-in loop for one item: the fake claude "implements" it,
// then the reviewer, ci and the merge follow as the behaviour says.
func (h *deliveryHarness) loop(item ports.ItemRef, b behave) {
	t, drv := h.t, h.d.drv
	state := "implementing"
	if b.badBoard {
		state = ""
	}
	if b.escalate != "" {
		h.mu.Lock()
		h.rows[string(item)] = &apiv1.BoardItem{Item: string(item), State: b.escalate, WaitReason: "the owner must decide"}
		h.mu.Unlock()
		return
	}
	if b.closeNoMerge {
		h.row(item, "implementing", "wait for the agent")
		h.waitSeen()
		if err := drv.CloseItem(h.d.owner, item, ports.CloseNotDone); err != nil {
			t.Errorf("close: %v", err)
		}
		return
	}
	if !b.noRow {
		h.row(item, state, "wait for the agent")
		h.waitSeen()
	}
	if b.stall {
		return
	}
	work := t.TempDir()
	cmd := exec.Command(h.claude, "-p", "implement #"+string(item))
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "FAKECLAUDE_SHELL=printf 'package main\\n// fix for "+string(item)+"\\n' > fix.go")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("fake claude: %v %s", err, out)
		return
	}
	src, err := os.ReadFile(filepath.Join(work, "fix.go"))
	if err != nil {
		t.Errorf("fake claude wrote no fix.go: %v", err)
		return
	}
	branch := "agent/" + string(item)
	head, err := drv.PushFiles(h.coder, branch, map[string]string{"fix.go": string(src)})
	if err != nil {
		t.Errorf("push: %v", err)
		return
	}
	ref, err := drv.OpenChange(h.coder, item, branch)
	if err != nil {
		t.Errorf("open change: %v", err)
		return
	}
	if !b.noRow {
		h.row(item, "in_review", "review")
	}
	if !b.noReview {
		round := 1
		rec := contract.Record{Type: contract.RecordReview, V: 1, Key: "r1-" + string(item), Kind: "round", Round: &round, Commit: string(head)}
		if b.openFinding {
			rec.Findings = []contract.ReviewFindingState{{ID: "F1", Score: 5, Status: contract.StatusOpen}}
		}
		if b.lowFinding {
			rec.Findings = []contract.ReviewFindingState{{ID: "F2", Score: 2, Status: contract.StatusOpen}}
		}
		recs := []contract.Record{rec}
		for i, st := range b.rounds {
			r := rec
			n := i + 1
			r.Round, r.Key = &n, "r"+strconv.Itoa(n)+"-"+string(item)
			r.Findings = []contract.ReviewFindingState{{ID: "F1", Score: 5, Status: st}}
			if i == 0 {
				recs = nil
			}
			recs = append(recs, r)
		}
		for _, rec := range recs {
			data, _ := json.Marshal(rec)
			if _, err := drv.SubmitReview(h.reviewer, ref, "COMMENT", "reviewed", &ports.Record{Type: ports.RecordReview, Key: ports.IdemKey(rec.Key), Data: data}); err != nil {
				t.Errorf("review: %v", err)
				return
			}
		}
	}
	if err := drv.SetGate(head, "ci", ports.GatePass); err != nil {
		t.Errorf("gate: %v", err)
		return
	}
	if err := drv.MergeChange(h.d.owner, ref); err != nil {
		t.Errorf("merge: %v", err)
		return
	}
	if b.ciFails {
		// The stand-in's ci turns red after the merge: only the check
		// can tell (the stub refuses a merge on a red required check). It
		// is set before the close, which the delivery waits for, so it
		// never reads the gate first.
		drv.SetGate(head, "ci", ports.GateFail)
	}
	// GitHub closes the issue the change names; the stub's merge does not.
	if err := drv.CloseItem(h.d.owner, item, ports.CloseCompleted); err != nil {
		t.Errorf("close: %v", err)
		return
	}
	if !b.badBoard && !b.noRow {
		h.row(item, "gone", "")
	}
}

var oneSeed = []releasegate.SeedIssue{{Title: "Add a --version flag", Body: "body", Check: "c"}}

func (h *deliveryHarness) run(seeds []releasegate.SeedIssue) []releasegate.DeliveryIssue {
	return h.d.run(context.Background(), seeds)
}

// A clean first attempt: merged, ci green, reviewed with its finding
// answered, and one attempt in the record.
func TestRealDeliveryHarness_CleanRunPassesFirstTime(t *testing.T) {
	h := newDeliveryHarness(t, behave{})
	got := h.run(oneSeed)
	if len(got) != 1 || !got[0].Passed || len(got[0].Attempts) != 1 {
		t.Fatalf("%+v", got)
	}
	a := got[0].Attempts[0]
	if !a.Merged || a.Rounds != 1 || a.Duration <= 0 || len(a.Failures) != 0 {
		t.Fatalf("attempt %+v", a)
	}
}

// D3: a first failure followed by a success passes. The failed attempt's
// issue is closed, its change closed and its branch deleted.
func TestRealDeliveryHarness_FailThenPassPasses(t *testing.T) {
	h := newDeliveryHarness(t, behave{stall: true}, behave{})
	h.d.deadline = 400 * time.Millisecond
	// A stalled attempt still opens no change, so give it one to reset.
	got := h.run(oneSeed)
	if !got[0].Passed || len(got[0].Attempts) != 2 {
		t.Fatalf("%+v", got)
	}
	first, second := got[0].Attempts[0], got[0].Attempts[1]
	if first.Merged || len(first.Failures) == 0 || !strings.Contains(first.Failures[0], "not merged within") {
		t.Fatalf("first attempt %+v", first)
	}
	if !second.Merged || len(second.Failures) != 0 || first.Item == second.Item {
		t.Fatalf("second attempt %+v", second)
	}
	it, err := h.d.tracker.Item(context.Background(), ports.ItemRef(first.Item))
	if err != nil || it.CloseReason != ports.CloseNotDone {
		t.Fatalf("the failed issue: %+v %v", it, err)
	}
}

// D3: two failures fail the issue, with no third attempt.
func TestRealDeliveryHarness_TwoFailuresFail(t *testing.T) {
	h := newDeliveryHarness(t, behave{stall: true})
	h.d.deadline = 300 * time.Millisecond
	got := h.run(oneSeed)
	if got[0].Passed || len(got[0].Attempts) != 2 {
		t.Fatalf("%+v", got)
	}
	if h.attempts != 2 {
		t.Fatalf("filed %d times, want 2", h.attempts)
	}
}

// Each outcome check fails the attempt for its own reason, and a failed
// attempt that opened a change has its change closed and branch deleted.
func TestRealDeliveryHarness_OutcomeChecks(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    behave
		want string
	}{
		{"never reviewed", behave{noReview: true}, "never reviewed"},
		{"ci not green on the merged head", behave{ciFails: true}, "ci is fail on the merged head"},
		{"an open finding at the threshold", behave{openFinding: true}, "finding F1 (score 5, at or above 4)"},
		{"a board row with no state", behave{badBoard: true}, "state \"\""},
		{"a finding left partially addressed", behave{rounds: []contract.FindingStatus{contract.StatusOpen, contract.StatusPartiallyAddressed}}, "finding F1 (score 5, at or above 4) is partially_addressed"},
		{"the item never on the board", behave{noRow: true}, "the board showed the item in 0 reads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDeliveryHarness(t, tc.b)
			h.d.deadline = 30 * time.Second
			a := h.d.attempt(context.Background(), oneSeed[0], 1)
			if len(a.Failures) == 0 || !strings.Contains(strings.Join(a.Failures, "|"), tc.want) {
				t.Fatalf("failures %v, want one with %q", a.Failures, tc.want)
			}
		})
	}
	t.Run("a finding below the threshold is not required", func(t *testing.T) {
		h := newDeliveryHarness(t, behave{lowFinding: true})
		a := h.d.attempt(context.Background(), oneSeed[0], 1)
		if len(a.Failures) != 0 {
			t.Fatalf("failures %v", a.Failures)
		}
	})
}

// The gate's profile check: both runners need agent-loop-claude and the
// agent secret on all three stages.
func TestRealDeliveryHarness_ProfileCheck(t *testing.T) {
	stage := func(runner string, cmd string, secrets ...string) profileStage {
		return profileStage{runner: runner, cmd: cmd, secrets: secrets}
	}
	for _, tc := range []struct {
		name string
		s    profileStage
		want string
		skip bool
	}{
		{"fine", stage("local", "/x/agent-loop-claude", "ANTHROPIC_API_KEY"), "", false},
		{"other runner", stage("docker", "agent-loop-claude", "ANTHROPIC_API_KEY"), "needs \"local\"", true},
		{"other handler", stage("local", "scripthandler", "ANTHROPIC_API_KEY"), "not agent-loop-claude", false},
		{"no secret", stage("local", "agent-loop-claude"), "agent_secrets", false},
	} {
		got, skip := checkDeliveryProfile(tc.s.profile(), "local")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) || skip != tc.skip {
			t.Errorf("%s: got %q skip %v, want %q skip %v", tc.name, got, skip, tc.want, tc.skip)
		}
	}
	// No gate is a failure, never a skip (issue #386).
	p := stage("local", "agent-loop-claude", "ANTHROPIC_API_KEY").profile()
	p.Gates = nil
	if got, skip := checkDeliveryProfile(p, "local"); !strings.Contains(got, "no gate") || skip {
		t.Errorf("no gates: got %q skip %v", got, skip)
	}
}

type profileStage struct {
	runner, cmd string
	secrets     []string
}

func (p profileStage) profile() *profile.Profile {
	st := profile.Stage{Runner: p.runner, Command: []string{p.cmd, "x"}, AgentSecrets: p.secrets}
	return &profile.Profile{Gates: []string{"ci"}, Stages: map[string]profile.Stage{"implement": st, "review": st, "address": st}}
}

// A blocking finding open in round 1 and answered in round 2 passes, with two
// rounds recorded (D4: the last review that lists the finding decides).
func TestRealDeliveryHarness_FindingAnsweredInALaterRoundPasses(t *testing.T) {
	for _, st := range []contract.FindingStatus{contract.StatusAddressed, contract.StatusWithdrawn} {
		h := newDeliveryHarness(t, behave{rounds: []contract.FindingStatus{contract.StatusOpen, st}})
		a := h.d.attempt(context.Background(), oneSeed[0], 1)
		if len(a.Failures) != 0 || a.Rounds != 2 || !a.Merged {
			t.Fatalf("%s: %+v", st, a)
		}
	}
}

// The early stops end an attempt long before the deadline (work plan #274 D13).
func TestRealDeliveryHarness_EarlyStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    behave
		want string
	}{
		{"escalated", behave{escalate: "escalated"}, "the loop left the issue escalated: the owner must decide"},
		{"blocked", behave{escalate: "blocked"}, "the loop left the issue blocked"},
		{"closed without a merge", behave{closeNoMerge: true}, "closed as not_done without a merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDeliveryHarness(t, tc.b)
			h.d.deadline = time.Minute
			start := time.Now()
			a := h.d.attempt(context.Background(), oneSeed[0], 1)
			if time.Since(start) > 30*time.Second || a.Merged || len(a.Failures) == 0 || !strings.Contains(a.Failures[0], tc.want) {
				t.Fatalf("%s: %v after %s", tc.name, a.Failures, time.Since(start))
			}
		})
	}
	t.Run("the deadline", func(t *testing.T) {
		h := newDeliveryHarness(t, behave{stall: true})
		h.d.deadline = 200 * time.Millisecond
		if a := h.d.attempt(context.Background(), oneSeed[0], 1); len(a.Failures) == 0 || !strings.Contains(a.Failures[0], "not merged within 200ms") {
			t.Fatalf("%v", a.Failures)
		}
	})
}

// D5: a board that cannot be read is not a pass, and a reset does not take
// an unreadable board for an empty one.
func TestRealDeliveryHarness_UnreadableBoardFails(t *testing.T) {
	h := newDeliveryHarness(t, behave{})
	h.boardErr = true
	h.d.settle = 100 * time.Millisecond
	a := h.d.attempt(context.Background(), oneSeed[0], 1)
	all := strings.Join(a.Failures, "|")
	if !strings.Contains(all, "the board showed the item in 0 reads") || !strings.Contains(all, "board is unreadable") {
		t.Fatalf("%v", a.Failures)
	}
}

// D11: a change found only by mergedChange has its texts read by the
// credential check (the delivery keeps it).
func TestRealDeliveryHarness_MergedChangeIsKept(t *testing.T) {
	h := newDeliveryHarness(t, behave{})
	a := h.d.attempt(context.Background(), oneSeed[0], 1)
	if len(a.Failures) != 0 || len(h.d.changes[ports.ItemRef(a.Item)]) != 1 {
		t.Fatalf("%v %v", a.Failures, h.d.changes)
	}
	h.d.changes = nil // as if no poll saw the change open
	if _, ok := h.d.mergedChange(context.Background(), ports.ItemRef(a.Item)); !ok || len(h.d.changes[ports.ItemRef(a.Item)]) != 1 {
		t.Fatalf("not kept: %v", h.d.changes)
	}
}

// R8: an issue closed as completed by hand, with no change, is not merged.
func TestRealDeliveryHarness_ClosedWithoutAChangeIsNotMerged(t *testing.T) {
	h := newDeliveryHarness(t)
	item, err := h.d.drv.NewItem(h.d.owner, "t", "b", ports.MarkerReady, ports.MarkerTypeFeature)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.d.drv.CloseItem(h.d.owner, item, ports.CloseCompleted); err != nil {
		t.Fatal(err)
	}
	var a releasegate.DeliveryAttempt
	fails := h.d.check(context.Background(), item, "", &a)
	if a.Merged || !strings.Contains(strings.Join(fails, "|"), "no merged change") {
		t.Fatalf("%+v %v", a, fails)
	}
}

// Issue #358 (R2): a worker that dies while an issue is in hand fails that
// attempt at the next poll, with the worker's output, not at the deadline;
// the reset does not wait for a board the dead loop can't clear (D2), and no
// further issue is filed (D1).
func TestIssue358_AWorkerThatDiesMidAttemptFailsItPromptlyAndFilesNoMore(t *testing.T) {
	h := newDeliveryHarness(t, behave{stall: true})
	h.d.deadline = time.Minute
	h.d.settle = time.Minute
	h.boardErr = true // without D2 the reset would wait out settle
	h.d.workerDied = func() error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.attempts == 0 {
			return nil
		}
		return errors.New("agent-loop exited early (exit status 1); its output:\ninstance lock: permission denied")
	}
	start := time.Now()
	got := h.run(oneSeed)
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("took %s, want well before the deadline", took)
	}
	if got[0].Passed || len(got[0].Attempts) != 2 {
		t.Fatalf("%+v", got)
	}
	first, second := got[0].Attempts[0], got[0].Attempts[1]
	if first.Item == "" || !strings.Contains(first.Failures[0], "the worker stopped: ") || !strings.Contains(first.Failures[0], "instance lock: permission denied") {
		t.Fatalf("first attempt %+v", first)
	}
	if second.Item != "" || !strings.Contains(second.Failures[0], "the worker is not running: ") {
		t.Fatalf("second attempt %+v", second)
	}
	if h.attempts != 1 {
		t.Fatalf("filed %d issues, want 1", h.attempts)
	}
	it, err := h.d.tracker.Item(context.Background(), ports.ItemRef(first.Item))
	if err != nil || it.CloseReason != ports.CloseNotDone {
		t.Fatalf("the failed issue was not closed: %+v %v", it, err)
	}
}

// A worker process that exits at start, watched with procwatch: no issue is
// filed and each attempt carries the worker's output.
func TestIssue358_AWorkerThatExitsAtStartFilesNoIssue(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "worker-*.log")
	if err != nil {
		t.Fatal(err)
	}
	p, err := startWatched(exec.Command("sh", "-c", "echo 'instance lock: permission denied' >&2; exit 1"), f)
	if err != nil {
		t.Fatal(err)
	}
	<-p.done
	h := newDeliveryHarness(t, behave{})
	h.d.workerDied = p.diedEarly
	got := h.run(oneSeed)
	if got[0].Passed || len(got[0].Attempts) != 2 || h.attempts != 0 {
		t.Fatalf("filed %d: %+v", h.attempts, got)
	}
	for _, a := range got[0].Attempts {
		if a.Item != "" || len(a.Failures) != 1 || !strings.Contains(a.Failures[0], "instance lock: permission denied") {
			t.Fatalf("attempt %+v", a)
		}
	}
}

// A watched worker that is running changes nothing.
func TestIssue358_ARunningWorkerDoesNotStopTheDelivery(t *testing.T) {
	h := newDeliveryHarness(t, behave{})
	h.d.workerDied = func() error { return nil }
	if got := h.run(oneSeed); !got[0].Passed || len(got[0].Attempts) != 1 {
		t.Fatalf("%+v", got)
	}
}
