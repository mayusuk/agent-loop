package api

import (
	"context"
	"path/filepath"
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

// withProject registers a project on s and returns s.
func withProject(s *Service, name string, p Project) *Service {
	s.SetProject(name, p)
	return s
}

// heldConfig is the config s holds of a project.
func heldConfig(s *Service, name string) workflows.ProjectConfig {
	p, _ := s.projects.get(name)
	return p.Config
}

// setCaps gives a project's stage its capabilities, and registers the
// project if it isn't yet.
func setCaps(s *Service, name string, st contract.Stage, caps []string) {
	p, _ := s.projects.get(name)
	m := map[contract.Stage][]string{st: caps}
	for k, v := range p.Config.Item.StageCaps {
		if k != st {
			m[k] = v
		}
	}
	p.Config.Item.StageCaps = m
	s.SetProject(name, p)
}

func setReloader(s *Service, name string, r Reloader) {
	p, _ := s.projects.get(name)
	p.Reloader = r
	s.SetProject(name, p)
}

// projectWorkflows answers each project's query with its view, records
// every signal by workflow ID, and says that a project it has no view of
// isn't running.
type projectWorkflows struct {
	stubWorkflows
	views map[string]workflows.ProjectView
	sent  []string
}

func (w *projectWorkflows) QueryProject(_ context.Context, p string) (workflows.ProjectView, error) {
	v, ok := w.views[p]
	if !ok {
		return v, ErrNotRunning
	}
	return v, nil
}

func (w *projectWorkflows) Signal(_ context.Context, id, name string, _ any) error {
	w.sent = append(w.sent, id+" "+name)
	return nil
}

func projectsDB(t *testing.T) *projection.DB {
	t.Helper()
	db, err := projection.Open(context.Background(), filepath.Join(shortDir(t), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestFR15AC5_BoardListsAProjectTheServerCouldntLoad: a project the server
// skipped is on the board with the error, beside the ones it loaded. While
// its workflow still runs, its config and items are shown as for any
// project; when it doesn't, the board doesn't advise starting the server,
// which is what skipped it (FR-11 AC1, TECHNICAL-SPEC §10, work plan #667
// D1, D2).
func TestFR15AC5_BoardListsAProjectTheServerCouldntLoad(t *testing.T) {
	db := projectsDB(t)
	if err := db.RecordDecision(context.Background(), projection.Decision{
		WorkflowID: "item/b/42", Claim: 1,
		Record: core.DecisionRecord{Seq: 1, At: hostsNow.Add(-time.Hour), Event: "started", To: core.StateInReview},
		Item:   projection.ItemRow{Project: "b", Item: "42", State: core.StateInReview, RoundsAllowed: 3},
	}); err != nil {
		t.Fatal(err)
	}
	wf := &projectWorkflows{views: map[string]workflows.ProjectView{
		"a": {}, "b": {State: workflows.ProjectState{ConfigHash: "0123456789ab", ConfigApplied: hostsNow}},
	}}
	s := &Service{Workflows: wf, Projection: db, Now: func() time.Time { return hostsNow }}
	s.SetProject("c", Project{NotLoaded: "c.toml: wip: 99 is out of range"})
	s.SetProject("b", Project{NotLoaded: "b.toml: no such file"})
	s.SetProject("a", Project{Config: reloadConfig(2, nil)})
	r, err := s.Board(context.Background(), &apiv1.BoardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	ps := r.GetProjects()
	if len(ps) != 3 || ps[0].GetName() != "a" || ps[1].GetName() != "b" || ps[2].GetName() != "c" {
		t.Fatalf("projects %v, want a, b and c", ps)
	}
	if ps[0].GetNotLoaded() != "" || ps[0].GetUnknown() {
		t.Errorf("a: %v, want it loaded", ps[0])
	}
	if b := ps[1]; b.GetNotLoaded() != "b.toml: no such file" || b.GetUnknown() || b.GetConfigHash() != "0123456789ab" ||
		len(b.GetItems()) != 1 || b.GetItems()[0].GetItem() != "42" {
		t.Errorf("b: %v, want its error with the running workflow's config and item 42", b)
	}
	if c := ps[2]; c.GetNotLoaded() != "c.toml: wip: 99 is out of range" || !c.GetUnknown() || c.GetError() != "project c isn't running" {
		t.Errorf("c: %v, want its error and not running, with no hint to start the server", c)
	}
	if r, err = s.Board(context.Background(), &apiv1.BoardRequest{Project: "b"}); err != nil || len(r.GetProjects()) != 1 || r.GetProjects()[0].GetNotLoaded() == "" {
		t.Errorf("board b: %v, %v; want b alone with its error", r, err)
	}
}

// TestFR15AC5_SkippedProjectsItemsKeepTheirCapableHostWait: an item queued
// with agent, whose stage now needs docker too, waits for a docker host on a
// skipped project's board as on a loaded one's, when the capabilities are
// known. Without them it is judged by its recorded set alone (TECHNICAL-SPEC
// §6.4, §10, work plan #667 D1).
func TestFR15AC5_SkippedProjectsItemsKeepTheirCapableHostWait(t *testing.T) {
	s, db := hostsService(t)
	upsertHost(t, db, projection.Host{Name: "mac", Capabilities: []string{"agent"}, LastSeen: hostsNow})
	startReview(t, db, "r42", "42", []string{"agent"})
	startReview(t, db, "r7", "7", []string{"agent", "x"})
	known := reloadConfig(2, []string{"agent", "docker"})
	for _, tc := range []struct {
		name    string
		p       Project
		w42, w7 string
	}{
		{"loaded", Project{Config: known}, "capable_host agent,docker", "capable_host agent,docker,x"},
		{"skipped, profile read", Project{Config: known, NotLoaded: "stale items"}, "capable_host agent,docker", "capable_host agent,docker,x"},
		{"skipped, profile unreadable", Project{NotLoaded: "no such file"}, "", "capable_host agent,x"},
	} {
		s.SetProject("p", tc.p)
		if got := boardRow(t, s, "42").GetWaitReason(); got != tc.w42 {
			t.Errorf("%s: item 42 waits %q, want %q", tc.name, got, tc.w42)
		}
		if got := boardRow(t, s, "7").GetWaitReason(); got != tc.w7 {
			t.Errorf("%s: item 7 waits %q, want %q", tc.name, got, tc.w7)
		}
	}
}

// TestFR15AC5_MintOfASkippedProjectSaysWhy: a mint of a skipped project
// whose workflow doesn't run names the server's error (work plan #667 D2).
func TestFR15AC5_MintOfASkippedProjectSaysWhy(t *testing.T) {
	s := withProject(&Service{Workflows: &projectWorkflows{}}, "b", Project{NotLoaded: "b.toml: no such file"})
	_, err := s.Mint(context.Background(), &apiv1.MintRequest{Project: "b"})
	want := "project b isn't running, because the server couldn't load it: b.toml: no such file"
	if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != want {
		t.Fatalf("mint: %v, want FailedPrecondition %q", err, want)
	}
}

// TestFR15AC2_ReloadOfOneProjectLeavesTheOther: a reload signals only its
// own project and changes only what the server holds of it, and each
// project is read by its own reloader (TECHNICAL-SPEC §11 "Project
// reload").
func TestFR15AC2_ReloadOfOneProjectLeavesTheOther(t *testing.T) {
	wf := &projectWorkflows{}
	s := &Service{Workflows: wf}
	ra, rb := &fakeReloader{results: []Reload{{Config: reloadConfig(5, nil)}}}, &fakeReloader{}
	s.SetProject("a", Project{Config: reloadConfig(2, nil), Reloader: ra})
	s.SetProject("b", Project{Config: reloadConfig(3, nil), Reloader: rb})
	r, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if r.GetWorkflowId() != "project/a" || !slices.Equal(r.GetServerChanges(), []string{"wip"}) {
		t.Errorf("reply %v, want wip applied to project/a", r)
	}
	if want := []string{"project/a " + workflows.SignalConfig}; !slices.Equal(wf.sent, want) {
		t.Errorf("signals %q, want %q", wf.sent, want)
	}
	if rb.calls != 0 || !reflect.DeepEqual(heldConfig(s, "b"), reloadConfig(3, nil)) || heldConfig(s, "a").Pick.WIP != 5 {
		t.Errorf("b read %d time(s), held a %+v, b %+v; want only a changed", rb.calls, heldConfig(s, "a"), heldConfig(s, "b"))
	}
}

// TestFR15AC5_ReloadOfASkippedProjectIsRefused: a skipped project has no
// config to compare with, so a reload or a dry run of it is refused with
// the server's error, and its workflow gets no signal (work plan #667 D5).
func TestFR15AC5_ReloadOfASkippedProjectIsRefused(t *testing.T) {
	wf := &projectWorkflows{views: map[string]workflows.ProjectView{"b": {}}}
	s := withProject(&Service{Workflows: wf}, "b", Project{NotLoaded: "b.toml: no such file"})
	for _, dry := range []bool{false, true} {
		_, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "b", DryRun: dry})
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "project b isn't loaded: b.toml: no such file") {
			t.Errorf("dry run %v: %v, want FailedPrecondition with the error", dry, err)
		}
	}
	if len(wf.sent) != 0 {
		t.Errorf("signals %q, want none", wf.sent)
	}
}

// TestFR15AC6_ProjectsChangeWhileTheServiceServes: projects are added,
// replaced and dropped while boards are read (run with -race), and a
// dropped one is unknown afterwards.
func TestFR15AC6_ProjectsChangeWhileTheServiceServes(t *testing.T) {
	s := withProject(&Service{Workflows: &projectWorkflows{}, Projection: projectsDB(t), Now: time.Now}, "a", Project{})
	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 50 {
			s.SetProject("b", Project{NotLoaded: "broken"})
			s.SetProject("b", Project{Config: reloadConfig(2, []string{"agent"})})
			s.RemoveProject("b")
		}
	})
	wg.Go(func() {
		for range 20 {
			r, err := s.Board(ctx, &apiv1.BoardRequest{})
			if err != nil || len(r.GetProjects()) == 0 || r.GetProjects()[0].GetName() != "a" {
				t.Errorf("board %v, %v; want a always on it", r, err)
				return
			}
		}
	})
	wg.Wait()
	if _, err := s.Board(ctx, &apiv1.BoardRequest{Project: "b"}); status.Code(err) != codes.NotFound {
		t.Errorf("board of the dropped project: %v, want NotFound", err)
	}
	if _, err := s.ProjectReload(ctx, &apiv1.ProjectReloadRequest{Project: "b"}); status.Code(err) != codes.NotFound {
		t.Errorf("reload of the dropped project: %v, want NotFound", err)
	}
}

// TestFR15AC6_AReloadThatWaitedSeesTheProjectGone: a reload that waited for
// another one, in which its project was dropped, is refused as unknown and
// neither signals the project nor puts it back.
func TestFR15AC6_AReloadThatWaitedSeesTheProjectGone(t *testing.T) {
	wf := &projectWorkflows{}
	rl := &fakeReloader{results: []Reload{{Config: reloadConfig(3, nil)}}}
	s := withProject(&Service{Workflows: wf}, "b", Project{Config: reloadConfig(2, nil), Reloader: rl})
	s.reloading.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "b"})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond) // let it reach the lock; the answer is the same if it didn't
	s.RemoveProject("b")
	s.reloading.Unlock()
	if err := <-done; status.Code(err) != codes.NotFound {
		t.Errorf("reload: %v, want NotFound", err)
	}
	if _, ok := s.projects.get("b"); ok || rl.calls != 0 || len(wf.sent) != 0 {
		t.Errorf("b on the server %v, read %d time(s), signals %q; want it gone and untouched", ok, rl.calls, wf.sent)
	}
}
