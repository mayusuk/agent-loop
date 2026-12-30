package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// xProfile is testProfile with a review stage that needs agent and x.
var xProfile = strings.Replace(testProfile, "[stages.review]\n", "[stages.review]\ncapabilities = [\"x\", \"agent\"]\n", 1)

func xStageCaps(t *testing.T) map[contract.Stage][]string {
	t.Helper()
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": xProfile}))
	if err != nil {
		t.Fatal(err)
	}
	_, prof, err := loadOnly(dep)
	if err != nil {
		t.Fatal(err)
	}
	return stageCaps(prof)
}

// TestFR14AC1_ProfileStageCapabilitiesMapToWorkerQueues: a stage that needs
// x is on cap:agent+x, which only a worker with agent and x polls; a
// worker with agent alone polls the other stages' queue. A second worker
// joins by its capability list alone (TECHNICAL-SPEC §6.4).
func TestFR14AC1_ProfileStageCapabilitiesMapToWorkerQueues(t *testing.T) {
	caps := xStageCaps(t)
	if q := workflows.CapabilityQueue(caps[contract.StageReview]); q != "cap:agent+x" {
		t.Fatalf("review queue %s", q)
	}
	if q := workflows.CapabilityQueue(caps[contract.StageImplement]); q != "cap:agent" {
		t.Fatalf("implement queue %s", q)
	}
	for _, c := range []struct {
		caps string
		want []string
	}{
		{"agent", []string{"project/widgets/core", "project/widgets/cap:agent"}},
		{"agent,x", []string{"project/widgets/core", "project/widgets/cap:agent", "project/widgets/cap:agent+x"}},
		{"x", []string{"project/widgets/core"}},
		{"x,agent,docker", []string{"project/widgets/core", "project/widgets/cap:agent", "project/widgets/cap:agent+x"}},
	} {
		if got := workflows.WorkerQueues("widgets", parseCapabilities(c.caps), caps, false); !reflect.DeepEqual(got, c.want) {
			t.Errorf("worker --capabilities %s polls %v, want %v", c.caps, got, c.want)
		}
	}
}

// TestFR14AC1_WorkerName: --name names the host, trimmed; without it the
// OS host name does (plan D3). An empty name is refused (work plan #162
// D1).
func TestFR14AC1_WorkerName(t *testing.T) {
	osHost := func() (string, error) { return "mac-mini.local", nil }
	noHost := func() (string, error) { return "", errors.New("no host name") }
	for _, c := range []struct {
		flag   string
		given  bool
		osHost func() (string, error)
		want   string
		err    bool
	}{
		{" h2 ", true, noHost, "h2", false},
		{"", false, osHost, "mac-mini.local", false},
		{"", true, osHost, "", true},
		{"  ", true, osHost, "", true},
		{"", false, noHost, "", true},
		{"", false, func() (string, error) { return " ", nil }, "", true},
	} {
		got, err := workerName(c.flag, c.given, c.osHost)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("workerName(%q, %v) = %q, %v; want %q, error %v", c.flag, c.given, got, err, c.want, c.err)
		}
	}
	code, _, errs := cli(t, "worker", "--capabilities", "agent", "--name", " ")
	if code != 2 || !strings.Contains(errs, "--name is empty") || !strings.Contains(errs, "usage: agent-loop worker --capabilities <list> [--name <name>]") {
		t.Fatalf("empty --name: exit %d, %q", code, errs)
	}
}

// TestFR14AC5_AWorkerKnowsWhetherItHasDocker (#650): the activities of a worker
// whose capabilities lack docker, given or found, hand back a docker run.
func TestFR14AC5_AWorkerKnowsWhetherItHasDocker(t *testing.T) {
	for _, up := range []bool{true, false} {
		caps, err := withDocker([]string{"agent"}, func() bool { return up })
		if err != nil {
			t.Fatal(err)
		}
		acts := &workflows.Activities{}
		onHost(acts, "mac", caps)
		if acts.HostName != "mac" || acts.NoDocker != !up {
			t.Errorf("Docker answers %v: host %q, no docker %v", up, acts.HostName, acts.NoDocker)
		}
	}
}

// TestFR11AC4_WorkerHeartbeatKeepsTheLastCheck: each heartbeat records
// the worker's name, capabilities, build, projects and time, and keeps the
// host's last check result (TECHNICAL-SPEC §6.4 "Build wait", §10).
func TestFR11AC4_WorkerHeartbeatKeepsTheLastCheck(t *testing.T) {
	old := version
	version = "0.5.0"
	t.Cleanup(func() { version = old })
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	if err := db.UpsertHost(ctx, projection.Host{Name: "h2", Capabilities: []string{"agent"}, LastSeen: testNow.Add(-time.Hour), LastCheck: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := recordHost(ctx, db, "h2", []string{"agent", "x"}, projectLoads{"p": {}, "q": {reason: "no key"}}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := recordHost(ctx, db, "mac", []string{"agent"}, nil, testNow.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := db.Hosts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []projection.Host{
		// h2's earlier row, written with no build, was a worker of unknown
		// build an hour ago (work plan #529 D9).
		{Name: "h2", Capabilities: []string{"agent", "x"}, LastSeen: testNow, LastCheck: "ok", Builds: map[string]time.Time{"0.5.0": testNow}, UnknownBuildSeen: testNow.Add(-time.Hour),
			Projects: map[string]projection.HostProject{"p": {Served: testNow}, "q": {Failed: testNow, Reason: "no key",
				Workers: map[string]projection.WorkerLoad{workerID: {Reason: "no key", Seen: testNow}}}}},
		{Name: "mac", Capabilities: []string{"agent"}, LastSeen: testNow.Add(-time.Second), Builds: map[string]time.Time{"0.5.0": testNow.Add(-time.Second)}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts:\n got %+v\nwant %+v", got, want)
	}
	if heartbeatInterval >= projection.HostHealthWindow/2 {
		t.Fatalf("heartbeat every %v can't keep a host healthy within %v", heartbeatInterval, projection.HostHealthWindow)
	}
}

// TestFR14AC2_BoardShowsHostsAndTheCapableHostWait: the board lists a
// second worker, h2 with agent,x, beside mac, with health and last seen
// (FR-14 AC1, FR-11 AC4). While h2 is down, the review that needs x waits
// in its state and the board names the capability set; when h2 is back,
// the wait is gone (FR-14 AC2).
func TestFR14AC2_BoardShowsHostsAndTheCapableHostWait(t *testing.T) {
	cfg, _, db := testServerCaps(t, map[string]map[contract.Stage][]string{"widgets": xStageCaps(t)}, "widgets")
	ctx := context.Background()
	onBoard(t, db, "widgets", "42", testNow.Add(-time.Hour), projection.ItemRow{State: core.StateInReview, RoundsAllowed: 3, NextAction: "run_stage"})
	if err := db.StartRun(ctx, projection.StageRun{RunID: "r1", Project: "widgets", Item: "42", Stage: contract.StageReview, Attempt: 1, Started: testNow.Add(-5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := recordHost(ctx, db, "mac", []string{"agent"}, projectLoads{"widgets": {}}, testNow.Add(-5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := recordHost(ctx, db, "h2", []string{"agent", "x"}, projectLoads{"widgets": {}}, testNow.Add(-90*time.Second)); err != nil {
		t.Fatal(err)
	}
	line := func(out, prefix string) string {
		for _, l := range strings.Split(out, "\n") {
			if f := strings.Fields(l); len(f) > 0 && f[0] == prefix {
				return strings.Join(f, " ")
			}
		}
		t.Fatalf("no %s line:\n%s", prefix, out)
		return ""
	}
	code, out, errs := cli(t, "board", "--config", cfg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(out, "\nHosts\n") || !strings.Contains(out, "NAME") || !strings.Contains(out, "CAPABILITIES") ||
		!strings.Contains(out, "HEALTH") || !strings.Contains(out, "LAST SEEN") {
		t.Fatalf("no hosts section:\n%s", out)
	}
	if got := line(out, "h2"); got != "h2 agent,x unhealthy 1m30s ago" {
		t.Errorf("h2 line %q", got)
	}
	if got := line(out, "mac"); got != "mac agent healthy 5s ago" {
		t.Errorf("mac line %q", got)
	}
	if got := line(out, "42"); !strings.Contains(got, "in_review") || !strings.HasSuffix(got, "run_stage capable_host agent,x") {
		t.Errorf("waiting item line %q", got)
	}

	// h2 returns.
	if err := recordHost(ctx, db, "h2", []string{"agent", "x"}, projectLoads{"widgets": {}}, testNow); err != nil {
		t.Fatal(err)
	}
	_, out, _ = cli(t, "board", "--config", cfg, "widgets")
	if got := line(out, "h2"); got != "h2 agent,x healthy 0s ago" {
		t.Errorf("h2 back: line %q", got)
	}
	if got := line(out, "42"); strings.Contains(got, "capable_host") {
		t.Errorf("h2 back: item still waits: %q", got)
	}
}

// TestFR11AC4_BoardLineOfAProjectThatHostsCantLoad: the project line has the
// server's error first, then each host's reason, then that no healthy host has
// loaded the project, and then the other waits (TECHNICAL-SPEC §10). The other
// project's line has none of them.
func TestFR11AC4_BoardLineOfAProjectThatHostsCantLoad(t *testing.T) {
	ctx := context.Background()
	cfg, wf, db := testServer(t, "p", "q")
	wf.projects["p"] = workflows.ProjectView{State: workflows.ProjectState{Paused: true}}
	wf.projects["q"] = workflows.ProjectView{}
	line := func() []string {
		t.Helper()
		_, out, _ := cli(t, "board", "--config", cfg)
		var got []string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "Project ") {
				got = append(got, l)
			}
		}
		return got
	}
	want := []string{"Project p: no healthy host has loaded the project; paused", "Project q: no healthy host has loaded the project"}
	if got := line(); !slices.Equal(got, want) {
		t.Errorf("no worker runs:\n got %q\nwant %q", got, want)
	}
	for _, host := range []string{"mac", "box"} {
		if err := recordHost(ctx, db, host, []string{"agent"}, projectLoads{"p": {reason: "no key on " + host}, "q": {}}, testNow); err != nil {
			t.Fatal(err)
		}
	}
	want = []string{"Project p: not loaded on host box: no key on box; not loaded on host mac: no key on mac; no healthy host has loaded the project; paused", "Project q"}
	if got := line(); !slices.Equal(got, want) {
		t.Errorf("two hosts can't load p:\n got %q\nwant %q", got, want)
	}
}

// TestFR11AC4_BoardWithNoHosts: with no worker recorded, the hosts
// section says so (work plan #162 D5).
func TestFR11AC4_BoardWithNoHosts(t *testing.T) {
	cfg, _, _ := testServer(t, "p")
	_, out, _ := cli(t, "board", "--config", cfg)
	if !strings.HasSuffix(out, "\nHosts\n  no workers have started\n") {
		t.Fatalf("board:\n%s", out)
	}
	if slices.Contains(strings.Split(out, "\n"), "NAME") {
		t.Fatalf("header with no hosts:\n%s", out)
	}
}

// TestFR11AC4_HeartbeatOnlyWhileTemporalAnswers: a heartbeat whose health
// check fails records nothing and says why; one whose check passes records
// the host (work plan #162 D2).
func TestFR11AC4_HeartbeatOnlyWhileTemporalAnswers(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	var errOut strings.Builder
	heartbeat(ctx, func(context.Context) error { return errors.New("unavailable") }, db, "mac", []string{"agent"}, nil, testNow, &errOut)
	if got, err := db.Hosts(ctx); err != nil || len(got) != 0 {
		t.Fatalf("hosts after a failed check: %+v, %v; want none", got, err)
	}
	if !strings.Contains(errOut.String(), "Temporal isn't answering") {
		t.Fatalf("stderr %q doesn't say why", errOut.String())
	}
	heartbeat(ctx, func(context.Context) error { return nil }, db, "mac", []string{"agent"}, nil, testNow, &errOut)
	got, err := db.Hosts(ctx)
	if err != nil || len(got) != 1 || !got[0].LastSeen.Equal(testNow) {
		t.Fatalf("hosts after a passing check: %+v, %v; want mac seen at %v", got, err, testNow)
	}
}

// TestFR14AC2_FatalWorkerErrorStopsTheHeartbeat: when a Temporal worker
// stops with a fatal error, the loop records no more heartbeats and exits
// 1, so the host turns unhealthy and the board shows the wait; a signal
// ends it with 0 (FR-11 AC4, work plan #162 D2).
func TestFR14AC2_FatalWorkerErrorStopsTheHeartbeat(t *testing.T) {
	onFatal, fatal := fatalSink()
	tick := make(chan time.Time, 1)
	beats := 0
	tick <- testNow
	var errOut strings.Builder
	beat := func() error {
		beats++
		onFatal(errors.New("namespace not found"))
		onFatal(errors.New("a second worker")) // doesn't block
		return nil
	}
	if code := heartbeatLoop(context.Background(), tick, fatal, beat, &errOut); code != 1 {
		t.Fatalf("exit %d after a fatal error, want 1", code)
	}
	if beats != 1 || !strings.Contains(errOut.String(), "namespace not found") {
		t.Fatalf("beats %d, stderr %q; want one beat, then the fatal error", beats, errOut.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := heartbeatLoop(ctx, make(chan time.Time), make(chan error), func() error { t.Error("beat after the signal"); return nil }, &errOut); code != 0 {
		t.Fatalf("exit %d after a signal, want 0", code)
	}
}

// TestFR14AC1_WorkerNameInUseWithOtherCapabilities: a worker can't start
// under a name that a healthy host uses with other capabilities; the same
// capabilities, or a host that is unhealthy or has another name, are fine
// (plan D3, work plan #162 D7).
func TestFR14AC1_WorkerNameInUseWithOtherCapabilities(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	if err := recordHost(ctx, db, "mac", []string{"agent", "x"}, nil, testNow.Add(-10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := recordHost(ctx, db, "old", []string{"agent", "x"}, nil, testNow.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	err := claimName(ctx, db, "mac", []string{"agent"}, nil, testNow)
	if err == nil || !strings.Contains(err.Error(), "--name") || !strings.Contains(err.Error(), "agent,x") {
		t.Fatalf("claimName(mac, agent) = %v, want a refusal naming agent,x and --name", err)
	}
	for _, tc := range []struct {
		name string
		caps []string
	}{
		{"mac", []string{"agent", "x"}}, // same host, same queues
		{"old", []string{"agent"}},      // unhealthy: its worker has stopped
		{"h2", []string{"agent"}},       // a new host
	} {
		if err := claimName(ctx, db, tc.name, tc.caps, nil, testNow); err != nil {
			t.Errorf("claimName(%s, %v) = %v, want nil", tc.name, tc.caps, err)
		}
	}
}

// TestFR14AC2_BoardJudgesWaitsByTheItemsCapabilities: the board's stage
// capabilities are the ones the project workflow gives its items, for
// every stage, so it judges a wait by the queue the stage is on (work plan
// #162 D3).
func TestFR14AC2_BoardJudgesWaitsByTheItemsCapabilities(t *testing.T) {
	dep, err := profile.LoadDeployment(writeDeployment(t, map[string]string{"widgets": xProfile}))
	if err != nil {
		t.Fatal(err)
	}
	p := loadServer(t, dep, 0)[0]
	got := p.apiProject().Config.Item.StageCaps
	if len(got) == 0 || !reflect.DeepEqual(got, p.cfg.Item.StageCaps) {
		t.Fatalf("board stage caps %v, want %v", got, p.cfg.Item.StageCaps)
	}
	if q := workflows.CapabilityQueue(got[contract.StageReview]); q != "cap:agent+x" {
		t.Fatalf("review on %s, want cap:agent+x", q)
	}
}

// TestFR14AC1_HeartbeatDoesntTakeAHealthyName: a heartbeat for a name
// that another healthy worker holds with other capabilities writes
// nothing and says why, so two same-name workers can't flip the hosts row
// between their capability sets (work plan #162 D7, review R8).
func TestFR14AC1_HeartbeatDoesntTakeAHealthyName(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	if err := claimName(ctx, db, "mac", []string{"agent", "x"}, nil, testNow); err != nil {
		t.Fatal(err)
	}
	var errOut strings.Builder
	beatErr := heartbeat(ctx, func(context.Context) error { return nil }, db, "mac", []string{"agent"}, nil, testNow.Add(15*time.Second), &errOut)
	got, err := db.Hosts(ctx)
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Capabilities, []string{"agent", "x"}) || !got[0].LastSeen.Equal(testNow) {
		t.Fatalf("hosts after a conflicting heartbeat: %+v, %v; want mac [agent x] seen at %v", got, err, testNow)
	}
	if beatErr == nil || !strings.Contains(beatErr.Error(), "already running with capabilities agent,x") {
		t.Fatalf("heartbeat = %v, want a refusal saying why", beatErr)
	}
}

// TestFR14AC1_RefusedHeartbeatClaimStopsTheWorker: a worker whose
// heartbeat finds its name taken by another healthy worker with other
// capabilities stops polling and exits 1, naming that host's
// capabilities, as on a fatal poller error; it records nothing more
// (issue #197, work plan #197 D1, #162 D7).
func TestFR14AC1_RefusedHeartbeatClaimStopsTheWorker(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	// h1 (agent) claimed the name, then missed its heartbeats for over a
	// minute; a new worker took the name with agent,x.
	if err := claimName(ctx, db, "h1", []string{"agent"}, nil, testNow.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := claimName(ctx, db, "h1", []string{"agent", "x"}, nil, testNow); err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context) error { return nil }
	tick := make(chan time.Time, 2)
	tick <- testNow.Add(time.Second)
	tick <- testNow.Add(2 * time.Second)
	beats := 0
	var errOut strings.Builder
	beat := func() error {
		beats++
		return heartbeat(ctx, ok, db, "h1", []string{"agent"}, nil, testNow.Add(time.Duration(beats)*time.Second), &errOut)
	}
	if code := heartbeatLoop(ctx, tick, make(chan error), beat, &errOut); code != 1 {
		t.Fatalf("exit %d after a refused heartbeat claim, want 1", code)
	}
	if beats != 1 || !strings.Contains(errOut.String(), "another worker took") || !strings.Contains(errOut.String(), "host h1 ") || !strings.Contains(errOut.String(), "agent,x") {
		t.Fatalf("beats %d, stderr %q; want one beat, then a stop naming h1 and agent,x", beats, errOut.String())
	}
	got, err := db.Hosts(ctx)
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Capabilities, []string{"agent", "x"}) || !got[0].LastSeen.Equal(testNow) {
		t.Fatalf("hosts: %+v, %v; want h1 [agent x] seen at %v", got, err, testNow)
	}
}

// TestFR11AC4_PassingHeartbeatFailuresKeepTheWorkerPolling: a heartbeat
// that fails because Temporal isn't answering, or because the write
// fails, is logged and the worker goes on polling (work plan #197 D1).
func TestFR11AC4_PassingHeartbeatFailuresKeepTheWorkerPolling(t *testing.T) {
	_, _, db := testServer(t, "p")
	ctx := context.Background()
	var errOut strings.Builder
	if err := heartbeat(ctx, func(context.Context) error { return errors.New("unavailable") }, db, "mac", []string{"agent"}, nil, testNow, &errOut); err != nil {
		t.Fatalf("heartbeat with Temporal down = %v, want nil (keep polling)", err)
	}
	if err := heartbeat(ctx, func(context.Context) error { return nil }, failingHosts{}, "mac", []string{"agent"}, nil, testNow, &errOut); err != nil {
		t.Fatalf("heartbeat with a failed write = %v, want nil (keep polling)", err)
	}
	if !strings.Contains(errOut.String(), "disk I/O error") {
		t.Fatalf("stderr %q doesn't log the failed write", errOut.String())
	}
	tick := make(chan time.Time, 2)
	tick <- testNow
	tick <- testNow
	ctx2, cancel := context.WithCancel(ctx)
	beats := 0
	beat := func() error {
		if beats++; beats == 2 {
			cancel()
		}
		return heartbeat(ctx2, func(context.Context) error { return nil }, failingHosts{}, "mac", []string{"agent"}, nil, testNow, &errOut)
	}
	if code := heartbeatLoop(ctx2, tick, make(chan error), beat, &errOut); code != 0 || beats != 2 {
		t.Fatalf("exit %d after %d beats, want 0 after 2: a failed write doesn't stop the worker", code, beats)
	}
}

// failingHosts is a hosts table whose writes fail.
type failingHosts struct{}

func (failingHosts) ClaimHost(context.Context, projection.Host, time.Time) (bool, projection.Host, error) {
	return false, projection.Host{}, errors.New("disk I/O error")
}

// TestFR6AC11_GateFixesFollowTheAddressContract: the item policy takes
// max_gate_fixes, and allows gate fixes only when the address stage
// declares contract 1.1 or later (INTEGRATION-SPEC §2, plan #481 D3).
func TestFR6AC11_GateFixesFollowTheAddressContract(t *testing.T) {
	for _, c := range []struct {
		contract string
		stage    bool
		no       bool
	}{{"1.0", true, true}, {"1.1", true, false}, {"1.2", true, false}, {"", false, true}} {
		p := &profile.Profile{MaxGateFixes: 4, Stages: map[string]profile.Stage{}}
		if c.stage {
			p.Stages["address"] = profile.Stage{Contract: c.contract}
		}
		pol := projectConfig("w", p).Item.Policy
		if pol.NoGateFixes != c.no || pol.MaxGateFixes != 4 {
			t.Errorf("address contract %q (stage %t): NoGateFixes %t, MaxGateFixes %d", c.contract, c.stage, pol.NoGateFixes, pol.MaxGateFixes)
		}
	}
}

// TestFR3AC6_EnvironmentReachesThePolicyAndTheInput: the item policy says
// whether the project has an environment and how many fixes it allows, and
// the worker's config holds what a handler's input names (TECHNICAL-SPEC
// §8.5, §13, INTEGRATION-SPEC §3.6).
func TestFR3AC6_EnvironmentReachesThePolicyAndTheInput(t *testing.T) {
	p := &profile.Profile{Location: time.UTC, Stages: map[string]profile.Stage{"implement": {Command: []string{"x"}, Contract: "1.2"}}}
	none := projectConfig("w", p)
	if none.Item.Policy.Environment || none.Item.Policy.MaxEnvironmentFixes != 0 || activityConfig("w", p, github.Identities{}, false, "").Environment != nil {
		t.Errorf("a project with no environment: %+v", none.Item.Policy)
	}
	p.Environment = profile.Environment{Dockerfile: "agent/Dockerfile", Context: "agent", Check: []string{"x"}, MaxFixes: 3}
	cfg := projectConfig("w", p)
	if pol := cfg.Item.Policy; !pol.Environment || pol.MaxEnvironmentFixes != 3 || !slices.Equal(pol.EnvironmentFixStages, []contract.Stage{contract.StageImplement}) {
		t.Errorf("policy %+v", cfg.Item.Policy)
	}
	if got := workflows.ConfigChanges(none, cfg); !slices.Equal(got, []string{"environment.dockerfile", "environment.max_fixes", "stages.implement.contract"}) {
		t.Errorf("server changes %v", got)
	}
	ac := activityConfig("w", p, github.Identities{}, false, "")
	if e := ac.Environment; e == nil || e.Dockerfile != "agent/Dockerfile" || e.Context != "agent" || !slices.Equal(e.Check, []string{"x"}) || ac.Stages["implement"].Contract != "1.2" {
		t.Errorf("worker config: environment %+v, stages %+v", ac.Environment, ac.Stages)
	}
}

// TestFR6AC2_AddressThresholdReachesTheItemPolicy: projectConfig copies the
// profile's address_threshold and blocking_threshold into the item policy,
// so the owner's setting decides the review table (D50, work plan #564 D8).
func TestFR6AC2_AddressThresholdReachesTheItemPolicy(t *testing.T) {
	for _, c := range []struct{ address, blocking int }{{1, 4}, {2, 4}, {4, 4}, {3, 5}} {
		p := &profile.Profile{AddressThreshold: c.address, BlockingThreshold: c.blocking, Stages: map[string]profile.Stage{}}
		pol := projectConfig("w", p).Item.Policy
		if pol.AddressThreshold != c.address || pol.BlockingThreshold != c.blocking {
			t.Errorf("profile %d/%d: policy AddressThreshold %d, BlockingThreshold %d", c.address, c.blocking, pol.AddressThreshold, pol.BlockingThreshold)
		}
	}
}

// TestT7_3_ConnectorsReachTheWorker: the worker config carries the
// profile's connectors in name order (TECHNICAL-SPEC §7.3).
func TestT7_3_ConnectorsReachTheWorker(t *testing.T) {
	p := &profile.Profile{Connectors: map[string]profile.Connector{
		"circle":    {BuildSystems: []string{"circleci"}, AgentSecrets: []string{}, Egress: []string{"circleci.com"}, Hint: "c"},
		"buildkite": {BuildSystems: []string{"buildkite"}, AgentSecrets: []string{"BUILDKITE_API_TOKEN"}, Egress: []string{"api.buildkite.com"}, Hint: "b"},
	}}
	got := connectors(p)
	want := []workflows.Connector{
		{BuildSystems: []string{"buildkite"}, AgentSecrets: []string{"BUILDKITE_API_TOKEN"}, Egress: []string{"api.buildkite.com"}, Hint: "b"},
		{BuildSystems: []string{"circleci"}, AgentSecrets: []string{}, Egress: []string{"circleci.com"}, Hint: "c"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("connectors = %+v, want %+v", got, want)
	}
	if got := connectors(&profile.Profile{}); got != nil {
		t.Errorf("no connectors = %+v", got)
	}
}
