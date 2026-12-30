package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mayusuk/agent-loop/contract"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// fakeReloader answers each reload with the next of its results.
type fakeReloader struct {
	results []Reload
	err     error
	calls   int
	loaded  []bool // what each call said of the project
	// started are the configs of the workflows it started; startErr fails that.
	started  []workflows.ProjectConfig
	startErr error
}

func (f *fakeReloader) Start(_ context.Context, cfg workflows.ProjectConfig) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.started = append(f.started, cfg)
	return nil
}

func (f *fakeReloader) Reload(_ context.Context, _ string, loaded bool) (Reload, error) {
	f.calls++
	f.loaded = append(f.loaded, loaded)
	if f.err != nil {
		return Reload{}, f.err
	}
	r := f.results[0]
	f.results = f.results[1:]
	return r, nil
}

// configWorkflows records the config signals; with down set, the project
// workflow isn't running.
type configWorkflows struct {
	stubWorkflows
	sent []workflows.ConfigSignal
	ids  []string
	down bool
}

func (c *configWorkflows) Signal(_ context.Context, id, name string, arg any) error {
	if c.down {
		return ErrNotRunning
	}
	if name != workflows.SignalConfig {
		return errors.New("unexpected signal " + name)
	}
	c.ids = append(c.ids, id)
	c.sent = append(c.sent, arg.(workflows.ConfigSignal))
	return nil
}

func reloadConfig(wip int, caps []string) workflows.ProjectConfig {
	return workflows.ProjectConfig{Name: "p", Timezone: "UTC", Pick: core.PickPolicy{WIP: wip},
		Item: workflows.ItemSettings{Project: "p", StageCaps: map[contract.Stage][]string{contract.StageReview: caps}}}
}

// FR-12 AC5, TECHNICAL-SPEC §11, #525: a reload after a wip change sends
// the new config to the project's workflow and reports the server settings
// that changed from the config it ran with, and the worker settings the
// reloader found changed. A second reload counts from the first one's
// config.
func TestFR12AC5_ReloadSendsTheNewConfig(t *testing.T) {
	wf := &configWorkflows{}
	start := reloadConfig(2, []string{"agent"})
	next := reloadConfig(3, []string{"agent"})
	rl := &fakeReloader{results: []Reload{
		{Config: next, WorkerSettings: map[string]string{"stages.implement.command": "new"},
			Problems: []Problem{{Code: "no_gates", Message: "gates = []"}}},
		{Config: next},
	}}
	s := withProject(&Service{Workflows: wf, Reloader: rl}, "p", Project{Config: start})
	r, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if r.GetRefused() || r.GetWorkflowId() != "project/p" {
		t.Fatalf("reply %+v, want an applied reload to project/p", r)
	}
	if !slices.Equal(r.GetServerChanges(), []string{"wip"}) || !slices.Equal(r.GetWorkerChanges(), []string{"stages.implement.command"}) {
		t.Fatalf("changes server %v, worker %v", r.GetServerChanges(), r.GetWorkerChanges())
	}
	if len(r.GetProblems()) != 1 || r.GetProblems()[0].GetSeverity() != "warning" {
		t.Fatalf("problems %v, want the warning passed on", r.GetProblems())
	}
	if len(wf.sent) != 1 || wf.ids[0] != "project/p" || wf.sent[0].Config.Pick.WIP != 3 {
		t.Fatalf("signals %v %+v, want the config with wip 3 sent to project/p", wf.ids, wf.sent)
	}
	r, err = s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.GetServerChanges()) != 0 || len(wf.sent) != 2 {
		t.Fatalf("second reload: server changes %v, %d signals; want none changed and the config sent again (work plan #525 D3)", r.GetServerChanges(), len(wf.sent))
	}
}

// FR-12 AC5, TECHNICAL-SPEC §11, #525 D2: a profile with an error is
// refused in the reply, with its problems; nothing is signalled and the
// running config is kept, so the next reload counts from it.
func TestFR12AC5_ReloadRefusesAnInvalidProfile(t *testing.T) {
	wf := &configWorkflows{}
	start := reloadConfig(2, nil)
	rl := &fakeReloader{results: []Reload{
		{Config: reloadConfig(9, nil), WorkerSettings: map[string]string{"caches": "new"}, Problems: []Problem{
			{Error: true, Code: "profile", Message: "wip: 99 is out of range", Hint: "fix the value"},
			{Code: "no_gates", Message: "gates = []"},
		}},
		{Config: reloadConfig(3, nil)},
	}}
	s := withProject(&Service{Workflows: wf, Reloader: rl}, "p", Project{Config: start})
	r, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"})
	if err != nil {
		t.Fatal(err)
	}
	want := []*apiv1.ValidationProblem{
		{Severity: "error", Code: "profile", Message: "wip: 99 is out of range", Hint: "fix the value"},
		{Severity: "warning", Code: "no_gates", Message: "gates = []"},
	}
	if !r.GetRefused() || r.GetWorkflowId() != "" || len(r.GetServerChanges())+len(r.GetWorkerChanges()) != 0 {
		t.Fatalf("reply %+v, want refused with no changes", r)
	}
	for i, p := range r.GetProblems() {
		if i >= len(want) || p.String() != want[i].String() {
			t.Fatalf("problems %v, want %v", r.GetProblems(), want)
		}
	}
	if len(wf.sent) != 0 {
		t.Fatalf("a refused reload signalled %+v", wf.sent)
	}
	if r, err = s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"}); err != nil || !slices.Equal(r.GetServerChanges(), []string{"wip"}) {
		t.Fatalf("next reload: %v, %v; want wip counted from the config kept", r.GetServerChanges(), err)
	}
}

// TECHNICAL-SPEC §11, #525 D3: an unregistered project, a project whose
// workflow isn't running, a reloader that fails and a server without one
// are refused with errors; none of them changes the running config.
func TestFR12AC5_ReloadErrors(t *testing.T) {
	start := reloadConfig(2, nil)
	for _, tc := range []struct {
		name    string
		project string
		wf      *configWorkflows
		rl      Reloader
		code    codes.Code
	}{
		{"unregistered", "nope", &configWorkflows{}, &fakeReloader{results: []Reload{{Gone: true}}}, codes.NotFound},
		{"not running", "p", &configWorkflows{down: true}, &fakeReloader{results: []Reload{{Config: reloadConfig(3, nil)}}}, codes.FailedPrecondition},
		{"no config", "p", &configWorkflows{}, &fakeReloader{err: fmt.Errorf("%w: no such file", ErrConfig)}, codes.FailedPrecondition},
		{"reloader fails", "p", &configWorkflows{}, &fakeReloader{err: errors.New("disk")}, codes.Internal},
		{"no reloader", "p", &configWorkflows{}, nil, codes.Unimplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := withProject(&Service{Workflows: tc.wf, Reloader: tc.rl}, "p", Project{Config: start})
			_, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: tc.project})
			if status.Code(err) != tc.code {
				t.Fatalf("error %v, want %s", err, tc.code)
			}
			if !reflect.DeepEqual(heldConfig(s, "p"), start) || len(tc.wf.sent) != 0 {
				t.Fatalf("running %+v, signals %+v: want both unchanged", heldConfig(s, "p"), tc.wf.sent)
			}
		})
	}
}

// startReview records item's queued review run, with caps as the item's
// own settings recorded them (nil: a run recorded without them).
func startReview(t *testing.T, db *projection.DB, id, item string, caps []string) {
	t.Helper()
	r := projection.StageRun{RunID: id, Project: "p", Item: item, Stage: contract.StageReview, Attempt: 1, Started: hostsNow.Add(-time.Minute), Caps: caps}
	if err := db.StartRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

// TestFR14AC2_BoardJudgesEachItemByItsOwnCapabilities: after a reload drops
// x from review, item 42, whose review started before it with agent,x in
// its own settings, still waits for an agent,x host, while item 7's
// review, started after it with agent, doesn't wait on an agent host
// (TECHNICAL-SPEC §6.4, #523 D-b, work plan #525 D9). A run recorded
// without its capabilities, by a build before 0.5.0, is judged against
// the project's current set.
func TestFR14AC2_BoardJudgesEachItemByItsOwnCapabilities(t *testing.T) {
	s, db := hostsService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	if err := db.RecordDecision(context.Background(), projection.Decision{
		WorkflowID: "item/p/9", Claim: 1,
		Record: core.DecisionRecord{Seq: 1, At: hostsNow.Add(-time.Hour), Event: "started", To: core.StateInReview},
		Item:   projection.ItemRow{Project: "p", Item: "9", State: core.StateInReview, RoundsAllowed: 3},
	}); err != nil {
		t.Fatal(err)
	}
	startReview(t, db, "r42", "42", []string{"x", "agent"})
	startReview(t, db, "r9", "9", nil)
	for it, want := range map[string]string{"42": "capable_host agent,x", "9": "capable_host agent,x"} {
		if got := boardRow(t, s, it).GetWaitReason(); got != want {
			t.Fatalf("before the reload: item %s waits %q, want %q", it, got, want)
		}
	}
	s.Workflows = &configWorkflows{}
	s.Reloader = &fakeReloader{results: []Reload{{Config: reloadConfig(2, []string{"agent"})}}}
	if _, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"}); err != nil {
		t.Fatal(err)
	}
	startReview(t, db, "r7", "7", []string{"agent"})
	for it, want := range map[string]string{
		"42": "capable_host agent,x", // started before: its own set
		"7":  "",                     // started after: the new set
		"9":  "",                     // not recorded: the project's set
	} {
		if got := boardRow(t, s, it).GetWaitReason(); got != want {
			t.Errorf("after a reload to agent only: item %s waits %q, want %q", it, got, want)
		}
	}
}

// TestFR14AC2_BoardKeepsAnItemsCapabilitiesAcrossARestart: a server
// restarted with a profile whose review needs only agent still shows item
// 42's review, recorded with agent,x before the restart, waiting for an
// agent,x host; an empty recorded set waits for an agent host only
// (TECHNICAL-SPEC §6.4, work plan #525 D9).
func TestFR14AC2_BoardKeepsAnItemsCapabilitiesAcrossARestart(t *testing.T) {
	s, db := hostsService(t)
	setCaps(s, "p", contract.StageReview, []string{"agent"}) // the restarted server's set
	startReview(t, db, "r42", "42", []string{"x", "agent"})
	startReview(t, db, "r7", "7", []string{})
	for it, want := range map[string]string{"42": "capable_host agent,x", "7": "capable_host agent"} {
		if got := boardRow(t, s, it).GetWaitReason(); got != want {
			t.Errorf("no host: item %s waits %q, want %q", it, got, want)
		}
	}
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	for it, want := range map[string]string{"42": "capable_host agent,x", "7": ""} {
		if got := boardRow(t, s, it).GetWaitReason(); got != want {
			t.Errorf("an agent host: item %s waits %q, want %q", it, got, want)
		}
	}
}

// TestFR14AC2_MintWaitUsesTheMintsOwnCapabilities: the mint row judges the
// mint's queued run against the capabilities recorded with it, not the
// project's set a reload or restart changed; a run recorded without them
// falls back to the project's set (TECHNICAL-SPEC §6.4, work plan #525
// D9).
func TestFR14AC2_MintWaitUsesTheMintsOwnCapabilities(t *testing.T) {
	_, db, reason := mintBoardService(t, []string{"agent"}, false)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	if err := db.StartRun(context.Background(), projection.StageRun{RunID: "m1", Project: "p", Item: "mint-1", Stage: contract.StageMint,
		Attempt: 1, Started: hostsNow.Add(-time.Minute), Caps: []string{"agent", "x"}}); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "capable_host agent,x" {
		t.Errorf("mint recorded with agent,x, project now agent: reason %q", got)
	}
	_, db2, reason2 := mintBoardService(t, []string{"agent", "x"}, false)
	upsertHost(t, db2, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	startMintRun(t, db2, "m1", "p", "mint-1", -time.Minute)
	if got := reason2(); got != "capable_host agent,x" {
		t.Errorf("mint recorded without capabilities, project agent,x: reason %q", got)
	}
}

// blockingReloader is a reloader each call of which waits on release; it
// records which calls are inside Reload at once.
type blockingReloader struct {
	fakeReloader
	mu      sync.Mutex
	entered chan int
	release chan struct{}
	configs []workflows.ProjectConfig
	calls   int
	inside  int
	overlap bool
}

func (b *blockingReloader) Reload(context.Context, string, bool) (Reload, error) {
	b.mu.Lock()
	n := b.calls
	b.calls++
	b.inside++
	if b.inside > 1 {
		b.overlap = true
	}
	b.mu.Unlock()
	b.entered <- n
	<-b.release
	b.mu.Lock()
	b.inside--
	b.mu.Unlock()
	return Reload{Config: b.configs[n]}, nil
}

// TestFR12AC5_ReloadsAreSerialised: two reloads at once run one after the
// other (work plan #525 D6). B's Reload isn't entered until A has sent its
// signal, the signals arrive in order, and B's server changes count from
// A's config, not the start's.
func TestFR12AC5_ReloadsAreSerialised(t *testing.T) {
	wf := &configWorkflows{}
	rl := &blockingReloader{entered: make(chan int, 2), release: make(chan struct{}),
		configs: []workflows.ProjectConfig{reloadConfig(3, nil), reloadConfig(4, nil)}}
	s := withProject(&Service{Workflows: wf, Reloader: rl}, "p", Project{Config: reloadConfig(2, nil)})
	type result struct {
		rep *apiv1.ProjectReloadReply
		err error
	}
	results := make(chan result, 2)
	reload := func() {
		r, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"})
		results <- result{r, err}
	}
	go reload()
	if n := <-rl.entered; n != 0 {
		t.Fatalf("first call %d", n)
	}
	go reload()
	select {
	case n := <-rl.entered:
		t.Fatalf("reload %d entered while the first was validating", n)
	case <-time.After(100 * time.Millisecond):
	}
	rl.release <- struct{}{}
	a := <-results
	if <-rl.entered != 1 {
		t.Fatal("second reload didn't start")
	}
	rl.release <- struct{}{}
	b := <-results
	for _, r := range []result{a, b} {
		if r.err != nil {
			t.Fatal(r.err)
		}
		if !slices.Equal(r.rep.GetServerChanges(), []string{"wip"}) {
			t.Errorf("server changes %q, want [wip]", r.rep.GetServerChanges())
		}
	}
	if rl.overlap || len(wf.sent) != 2 || wf.sent[0].Config.Pick.WIP != 3 || wf.sent[1].Config.Pick.WIP != 4 || heldConfig(s, "p").Pick.WIP != 4 {
		t.Fatalf("overlap %v, signals %+v, running %+v: want A (3) then B (4)", rl.overlap, wf.sent, heldConfig(s, "p"))
	}
}

// TestFR12AC5_BoardAnswersDuringAReload: while a reload validates (which
// can take minutes, D6), the board answers at once with the capability set
// in effect before the reload, and the reload's set after it (review R1).
func TestFR12AC5_BoardAnswersDuringAReload(t *testing.T) {
	s, db := hostsService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	startReview(t, db, "r42", "42", nil)
	rl := &blockingReloader{entered: make(chan int, 1), release: make(chan struct{}),
		configs: []workflows.ProjectConfig{reloadConfig(2, []string{"agent"})}}
	s.Workflows = &configWorkflows{}
	s.Reloader = rl
	done := make(chan error, 1)
	go func() {
		_, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"})
		done <- err
	}()
	<-rl.entered
	// The board runs in its own goroutine, so it reports its answer and
	// error here instead of failing there (review R5).
	type answer struct {
		rep *apiv1.BoardReply
		err error
	}
	board := make(chan answer, 1)
	go func() {
		rep, err := s.Board(context.Background(), &apiv1.BoardRequest{})
		board <- answer{rep, err}
	}()
	var a answer
	select {
	case a = <-board:
	case <-time.After(5 * time.Second):
		rl.release <- struct{}{} // let the reload end before failing
		t.Fatal("the board blocked while a reload validated")
	}
	rl.release <- struct{}{}
	if a.err != nil {
		t.Fatalf("board during the reload: %v", a.err)
	}
	got := ""
	for _, it := range a.rep.GetProjects()[0].GetItems() {
		if it.GetItem() == "42" {
			got = it.GetWaitReason()
		}
	}
	if got != "capable_host agent,x" {
		t.Errorf("during the reload: wait %q, want the set before it", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := boardRow(t, s, "42").GetWaitReason(); got != "" {
		t.Errorf("after the reload: wait %q, want none", got)
	}
}

// TECHNICAL-SPEC §11: the gateway serves ProjectReload, with the token.
func TestFR12AC5_GatewayServesProjectReload(t *testing.T) {
	wf := &configWorkflows{}
	s := withProject(&Service{Workflows: wf, Reloader: &fakeReloader{results: []Reload{{Config: reloadConfig(4, nil)}}}}, "p", Project{Config: reloadConfig(2, nil)})
	srv := httptest.NewServer(Gateway(s, "s3cret"))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/ProjectReload", strings.NewReader(`{"project":"p"}`))
	req.Header.Set("Authorization", "Bearer s3cret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(b), `"serverChanges":["wip"]`) || len(wf.sent) != 1 {
		t.Fatalf("status %d, body %s, signals %d", res.StatusCode, b, len(wf.sent))
	}
}

// TestFR12AC5_ReloadDryRunSendsNothing: a dry run answers with the server
// settings that differ from the running config and the worker settings
// that differ from the start, and sends no signal and changes no running
// config; a dry run of a profile with errors is refused the same way
// (TECHNICAL-SPEC §11, work plan #532 D6).
func TestFR12AC5_ReloadDryRunSendsNothing(t *testing.T) {
	wf := &configWorkflows{}
	start := reloadConfig(2, []string{"agent"})
	rl := &fakeReloader{results: []Reload{
		{Config: reloadConfig(3, []string{"agent", "x"}), WorkerSettings: map[string]string{"stages.implement.command": "new"}},
		{Config: reloadConfig(3, nil), Problems: []Problem{{Error: true, Code: "profile", Message: "wip out of range"}}, WorkerSettings: map[string]string{"types": "new"}},
	}}
	s := withProject(&Service{Workflows: wf, Reloader: rl}, "p", Project{Config: start})
	rep, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.GetRefused() || rep.GetWorkflowId() != "" ||
		!slices.Equal(rep.GetServerChanges(), []string{"stages.review.capabilities", "wip"}) ||
		!slices.Equal(rep.GetWorkerChanges(), []string{"stages.implement.command"}) {
		t.Fatalf("dry run reply %v", rep)
	}
	rep, err = s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.GetRefused() || len(rep.GetServerChanges()) != 0 || len(rep.GetWorkerChanges()) != 0 {
		t.Fatalf("refused dry run reply %v", rep)
	}
	if len(wf.sent) != 0 || !reflect.DeepEqual(heldConfig(s, "p"), start) {
		t.Fatalf("signals %+v, held %+v: a dry run changes nothing", wf.sent, heldConfig(s, "p"))
	}
}
