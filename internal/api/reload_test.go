package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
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
}

func (f *fakeReloader) Reload(context.Context, string) (Reload, error) {
	f.calls++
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
		{Config: next, WorkerChanges: []string{"stages.implement.command"},
			Problems: []Problem{{Code: "no_gates", Message: "gates = []"}}},
		{Config: next},
	}}
	s := &Service{Workflows: wf, Projects: []string{"p"}, Reloader: rl, Running: map[string]workflows.ProjectConfig{"p": start}}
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
		{Config: reloadConfig(9, nil), WorkerChanges: []string{"caches"}, Problems: []Problem{
			{Error: true, Code: "profile", Message: "wip: 99 is out of range", Hint: "fix the value"},
			{Code: "no_gates", Message: "gates = []"},
		}},
		{Config: reloadConfig(3, nil)},
	}}
	s := &Service{Workflows: wf, Projects: []string{"p"}, Reloader: rl, Running: map[string]workflows.ProjectConfig{"p": start}}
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
		{"unregistered", "nope", &configWorkflows{}, &fakeReloader{}, codes.NotFound},
		{"not running", "p", &configWorkflows{down: true}, &fakeReloader{results: []Reload{{Config: reloadConfig(3, nil)}}}, codes.FailedPrecondition},
		{"reloader fails", "p", &configWorkflows{}, &fakeReloader{err: errors.New("disk")}, codes.Internal},
		{"no reloader", "p", &configWorkflows{}, nil, codes.Unimplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Service{Workflows: tc.wf, Projects: []string{"p"}, Reloader: tc.rl, Running: map[string]workflows.ProjectConfig{"p": start}}
			_, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: tc.project})
			if status.Code(err) != tc.code {
				t.Fatalf("error %v, want %s", err, tc.code)
			}
			if !reflect.DeepEqual(s.Running["p"], start) || len(tc.wf.sent) != 0 {
				t.Fatalf("running %+v, signals %+v: want both unchanged", s.Running["p"], tc.wf.sent)
			}
		})
	}
}

// FR-14 AC2, TECHNICAL-SPEC §6.4, §11: the board's capability set follows
// a reload. A review waiting for agent,x stops waiting once a reload drops
// x, and an agent host is healthy.
func TestFR14AC2_BoardCapabilitiesFollowAReload(t *testing.T) {
	s, db := hostsService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	if err := db.StartRun(context.Background(), projection.StageRun{RunID: "r42", Project: "p", Item: "42", Stage: contract.StageReview, Attempt: 1, Started: hostsNow.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got := boardRow(t, s, "42").GetWaitReason(); got != "capable_host agent,x" {
		t.Fatalf("before the reload: wait %q", got)
	}
	s.Workflows = &configWorkflows{}
	s.Reloader = &fakeReloader{results: []Reload{{Config: reloadConfig(2, []string{"agent"})}}}
	if _, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p"}); err != nil {
		t.Fatal(err)
	}
	if got := boardRow(t, s, "42").GetWaitReason(); got != "" {
		t.Fatalf("after a reload to agent only: wait %q, want none", got)
	}
}

// TECHNICAL-SPEC §11: the gateway serves ProjectReload, with the token.
func TestFR12AC5_GatewayServesProjectReload(t *testing.T) {
	wf := &configWorkflows{}
	s := &Service{Workflows: wf, Projects: []string{"p"}, Running: map[string]workflows.ProjectConfig{"p": reloadConfig(2, nil)},
		Reloader: &fakeReloader{results: []Reload{{Config: reloadConfig(4, nil)}}}}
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
