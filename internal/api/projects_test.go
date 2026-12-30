package api

import (
	"context"
	"errors"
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

// noHosts is a projection with no hosts, and nothing else.
type noHosts struct{ Projection }

func (noHosts) Hosts(context.Context) ([]projection.Host, error) { return nil, nil }

// withProject registers a project on s and returns s, with a projection that
// has no hosts when it has none.
func withProject(s *Service, name string, p Project) *Service {
	if s.Projection == nil {
		s.Projection = noHosts{}
	}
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
	s.Reloader = &fakeReloader{results: []Reload{{Config: reloadConfig(5, nil)}}}
	withProject(s, "a", Project{Config: reloadConfig(2, nil)})
	withProject(s, "b", Project{Config: reloadConfig(3, nil)})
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
	if !reflect.DeepEqual(heldConfig(s, "b"), reloadConfig(3, nil)) || heldConfig(s, "a").Pick.WIP != 5 {
		t.Errorf("held a %+v, b %+v; want only a changed", heldConfig(s, "a"), heldConfig(s, "b"))
	}
}

// TestFR15AC6_ReloadLoadsAProjectTheServerDoesntRun: a reload of a new project,
// or of one the server skipped, starts its workflow and puts it on the board. A
// dry run only says so, and a refused or failed reload leaves things as they
// were, so that it can be tried again (TECHNICAL-SPEC §11, #665 D6).
func TestFR15AC6_ReloadLoadsAProjectTheServerDoesntRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		held map[string]Project
	}{
		{"new", nil},
		{"skipped", map[string]Project{"b": {NotLoaded: "b.toml: no such file"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wf := &projectWorkflows{}
			good := Reload{Config: reloadConfig(3, nil), WorkerSettings: map[string]string{"gates": "x"}}
			rl := &fakeReloader{results: []Reload{{Problems: []Problem{{Error: true, Message: "wip out of range"}}}, good, good, good}}
			s := withProject(&Service{Workflows: wf, Reloader: rl}, "a", Project{Config: reloadConfig(2, nil)})
			for name, p := range tc.held {
				s.SetProject(name, p)
			}
			reload := func(dry bool) (*apiv1.ProjectReloadReply, error) {
				return s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "b", DryRun: dry})
			}
			unchanged := func(after string) {
				t.Helper()
				p, ok := s.projects.get("b")
				if ok != (tc.held != nil) || p.NotLoaded != tc.held["b"].NotLoaded || len(rl.started) != 0 {
					t.Fatalf("after %s: held %+v (%v), started %+v; want nothing changed", after, p, ok, rl.started)
				}
			}
			if r, err := reload(false); err != nil || !r.GetRefused() || len(r.GetProblems()) != 1 {
				t.Fatalf("a profile with errors: %v, %v; want a refusal", r, err)
			}
			unchanged("a refusal")
			if r, err := reload(true); err != nil || !r.GetLoaded() || r.GetWorkflowId() != "" || len(r.GetServerChanges())+len(r.GetWorkerChanges()) != 0 {
				t.Fatalf("dry run: %v, %v; want that it would load", r, err)
			}
			unchanged("a dry run")
			rl.startErr = errors.New("temporal is down")
			if _, err := reload(false); status.Code(err) != codes.Unavailable {
				t.Fatalf("a failed start: %v, want Unavailable", err)
			}
			unchanged("a failed start")
			rl.startErr = nil
			r, err := reload(false)
			if err != nil || !r.GetLoaded() || r.GetWorkflowId() != "project/b" || len(rl.started) != 1 {
				t.Fatalf("reload: %v, %v, started %+v; want b started", r, err, rl.started)
			}
			if p, ok := s.projects.get("b"); !ok || p.NotLoaded != "" || p.Config.Pick.WIP != 3 || p.WorkerSettings["gates"] != "x" {
				t.Errorf("held %+v (%v), want b loaded", p, ok)
			}
			if len(wf.sent) != 0 || heldConfig(s, "a").Pick.WIP != 2 || slices.Contains(rl.loaded, true) {
				t.Errorf("signals %q, a held %+v, loaded %v; want a left alone and b never taken for a loaded one", wf.sent, heldConfig(s, "a"), rl.loaded)
			}
		})
	}
}

// TestFR15AC6_ReloadDropsAProjectWhoseEntryIsGone: it goes from the server,
// also when the server had skipped it, and the reply names its workflows that
// still run. The other project stays, and a second reload says it is unknown.
func TestFR15AC6_ReloadDropsAProjectWhoseEntryIsGone(t *testing.T) {
	for name, held := range map[string]Project{"loaded": {Config: reloadConfig(2, nil)}, "skipped": {NotLoaded: "broken"}} {
		t.Run(name, func(t *testing.T) {
			wf := &projectWorkflows{}
			gone := Reload{Gone: true, Running: []string{"project/b", "item/b/1"}}
			s := withProject(&Service{Workflows: wf, Reloader: &fakeReloader{results: []Reload{gone, gone, gone}}}, "a", Project{})
			s.SetProject("b", held)
			for _, dry := range []bool{true, false} {
				r, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "b", DryRun: dry})
				if err != nil || !r.GetDropped() || !slices.Equal(r.GetRunning(), gone.Running) {
					t.Fatalf("dry run %v: %v, %v; want b dropped, with what runs", dry, r, err)
				}
				if _, ok := s.projects.get("b"); ok != dry {
					t.Fatalf("dry run %v: b on the server %v", dry, ok)
				}
			}
			if _, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "b"}); status.Code(err) != codes.NotFound {
				t.Errorf("a second reload: %v, want NotFound", err)
			}
			if !slices.Equal(s.projects.names(), []string{"a"}) || len(wf.sent) != 0 {
				t.Errorf("projects %q, signals %q; want a left alone", s.projects.names(), wf.sent)
			}
		})
	}
}

// TestFR15AC6_ReloadNamesHostsWithOlderSettings (#665 D22, R18 of #677): a
// healthy host is named when any worker under its name serves the project with
// other settings, whichever worker wrote its heartbeat last. A stopped host, one
// with the profile's settings and one that serves another project aren't.
func TestFR15AC6_ReloadNamesHostsWithOlderSettings(t *testing.T) {
	now := time.Now()
	db := projectsDB(t)
	settings := map[string]string{"stages.implement.command": "new"}
	newer, older := projection.SettingsHash(settings), projection.SettingsHash(map[string]string{"stages.implement.command": "old"})
	beat := func(host, worker, project, hash string, at time.Time) {
		t.Helper()
		upsertHost(t, db, projection.Host{Name: host, Worker: worker, LastSeen: at, Projects: map[string]projection.HostProject{project: {Served: at, Settings: hash}}})
	}
	for host, last := range map[string][2]string{"new-last": {older, newer}, "old-last": {newer, older}} {
		beat(host, "w1", "p", last[0], now.Add(-10*time.Second))
		beat(host, "w2", "p", last[1], now)
	}
	beat("same", "w", "p", newer, now)
	beat("stopped", "w", "p", older, now.Add(-2*time.Minute))
	beat("elsewhere", "w", "q", older, now)
	reload := Reload{Config: reloadConfig(2, nil), WorkerSettings: settings}
	rl := &fakeReloader{results: []Reload{reload, reload, reload}}
	s := &Service{Workflows: &projectWorkflows{}, Projection: db, Reloader: rl, Now: func() time.Time { return now }}
	for _, what := range []string{"a dry run of the first load", "the first load", "a reload"} {
		r, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "p", DryRun: strings.HasPrefix(what, "a dry")})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"new-last", "old-last"}; !slices.Equal(r.GetOlderHosts(), want) {
			t.Errorf("%s names %q, want %q", what, r.GetOlderHosts(), want)
		}
	}
}

// badHosts is a projection whose hosts can't be read.
type badHosts struct{ Projection }

func (badHosts) Hosts(context.Context) ([]projection.Host, error) {
	return nil, errors.New("disk full")
}

// TestFR15AC6_AReloadThatCantBeDoneChangesNothing: no reloader, and hosts that
// can't be read.
func TestFR15AC6_AReloadThatCantBeDoneChangesNothing(t *testing.T) {
	rl := &fakeReloader{results: []Reload{{Config: reloadConfig(3, nil)}}}
	for _, tc := range []struct {
		name string
		s    *Service
		want codes.Code
	}{
		{"no reloader", &Service{}, codes.Unimplemented},
		{"the hosts can't be read", &Service{Reloader: rl, Projection: badHosts{}}, codes.Internal},
	} {
		wf := &projectWorkflows{}
		tc.s.Workflows = wf
		s := withProject(tc.s, "a", Project{Config: reloadConfig(2, nil)})
		if _, err := s.ProjectReload(context.Background(), &apiv1.ProjectReloadRequest{Project: "a"}); status.Code(err) != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if len(wf.sent) != 0 || heldConfig(s, "a").Pick.WIP != 2 {
			t.Errorf("%s: signals %q, held %+v; want nothing changed", tc.name, wf.sent, heldConfig(s, "a"))
		}
	}
}

// TestFR15AC6_ProjectsChangeWhileTheServiceServes: projects are added,
// replaced and dropped while boards are read (run with -race), and a
// dropped one is unknown afterwards.
func TestFR15AC6_ProjectsChangeWhileTheServiceServes(t *testing.T) {
	s := withProject(&Service{Workflows: &projectWorkflows{}, Projection: projectsDB(t), Now: time.Now,
		Reloader: &fakeReloader{results: []Reload{{Gone: true}}}}, "a", Project{})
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
	rl := &fakeReloader{results: []Reload{{Gone: true}}}
	s := withProject(&Service{Workflows: wf, Reloader: rl}, "b", Project{Config: reloadConfig(2, nil)})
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
	if _, ok := s.projects.get("b"); ok || len(rl.started) != 0 || len(wf.sent) != 0 {
		t.Errorf("b on the server %v, started %+v, signals %q; want it gone and untouched", ok, rl.started, wf.sent)
	}
}
