package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/profile"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/releasegate"
)

// PRODUCT-SPEC §11.3 step 12, live (TECHNICAL-SPEC §14 "Several projects", work
// plan #671): one server and one worker take the e2e project's first seed issue
// to its merge with the real handlers. While its implement run is in progress,
// the owner's commands add the sandbox as a second project and pause it. The
// release gate runs it as tier 4's last run (`--tiers 4projects`), resets both
// repositories after it, and reports what it writes. docs/LIVE-SCENARIO.md
// describes it.

const (
	// firstRunWait is how long the seed issue may take to its implement run.
	firstRunWait = 10 * time.Minute
	// secondWait bounds each wait for the second project: that the worker
	// serves it, and that the board shows the pause.
	secondWait = 5 * time.Minute
	// pickWait lets a pick that was in flight at the pause end before the second
	// project gets a ready item.
	pickWait = 30 * time.Second
)

func TestScenario11_3_Live_Step12(t *testing.T) {
	if os.Getenv("AGENT_LOOP_LIVE") != "1" {
		t.Skip("the live scenario runs only with AGENT_LOOP_LIVE=1")
	}
	ctx := context.Background()
	secondDir := liveEnv(t, "AGENT_LOOP_LIVE_SECOND_DIR")
	serverPID, err := strconv.Atoi(liveEnv(t, "AGENT_LOOP_LIVE_SERVER_PID"))
	if err != nil {
		t.Fatal(err)
	}
	// The implement run ends only once this file is there: Claude can be done
	// before the second project is added (releasegate.holdScript).
	releaseFile := liveEnv(t, "AGENT_LOOP_LIVE_RELEASE")
	seeds, err := releasegate.SeedIssues()
	if err != nil {
		t.Fatal(err)
	}
	ld := openDelivery(t, releasegate.DeliveryLocal)
	second, err := profile.LoadProfile(filepath.Join(secondDir, profile.ProfileFileName), ld.dep)
	if err != nil {
		t.Fatal(err)
	}
	drv2 := &githubtest.Driver{BaseURL: ld.drv.BaseURL, Repo: second.CodeHost.Repo, Owner: ld.owner, Base: second.BaseBranch, Tokens: ld.drv.Tokens}
	rec := &releasegate.ProjectsRun{First: ld.project, Second: second.CodeHost.Repo[strings.LastIndex(second.CodeHost.Repo, "/")+1:]}
	// Also when the test stops early, so the report says how far it got.
	defer writeProjectsReport(t, rec)

	await := func(what string, timeout time.Duration, cond func() bool) {
		t.Helper()
		if err := awaitUntil(what, timeout, 2*time.Second, cond, ld.worker.diedEarly); err != nil {
			t.Fatal(err)
		}
	}
	runs := func(project, item string) []projection.StageRun {
		t.Helper()
		rs, err := ld.db.Runs(ctx, project, item)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	board := func() *apiv1.ProjectBoard {
		b, err := ld.client.Board(ctx, &apiv1.BoardRequest{Project: rec.Second})
		if err != nil {
			t.Logf("board: %v", err)
			return nil
		}
		for _, p := range b.GetProjects() {
			if p.GetName() == rec.Second && !p.GetUnknown() {
				return p
			}
		}
		return nil
	}
	// command runs one of the owner's commands. init asks gh for the owner's
	// login, and gh gives the token in GH_TOKEN.
	command := func(args ...string) {
		t.Helper()
		c := exec.Command(ld.bin, args...)
		c.Env = append(os.Environ(), "GH_TOKEN="+ld.tokens[0])
		out, err := c.CombinedOutput()
		text := releasegate.Redact(string(out), ld.tokens)
		if err != nil {
			t.Fatalf("agent-loop %s: %v\n%s", strings.Join(args[:2], " "), err, text)
		}
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "Loaded ") || strings.HasPrefix(l, "Sent ") {
				t.Logf("agent-loop %s: %s", strings.Join(args[:2], " "), l)
			}
		}
	}

	// inProgress fails the test when the first project's run has ended.
	inProgress := func(when string) {
		t.Helper()
		for _, r := range runs(rec.First, rec.Item) {
			if r.RunID == rec.Run && !r.Ended.IsZero() {
				t.Fatalf("run %s ended %q before %s", rec.Run, r.Result, when)
			}
		}
	}

	var item2 ports.ItemRef
	ld.filed = func(item ports.ItemRef, _ string, _ int) {
		rec.Item = string(item)
		await("the first project's implement run", firstRunWait, func() bool {
			for _, r := range runs(rec.First, rec.Item) {
				if r.Stage == contract.StageImplement && r.Host != "" && r.Ended.IsZero() {
					rec.Run = r.RunID
				}
			}
			return rec.Run != ""
		})
		for name, pid := range map[string]int{"server": serverPID, "worker": ld.worker.cmd.Process.Pid} {
			started, err := processStarted(pid)
			if err != nil {
				t.Fatalf("the %s: %v", name, err)
			}
			rec.Processes = append(rec.Processes, releasegate.ProcessSeen{Name: name, PID: pid, Started: started})
		}
		slices.SortFunc(rec.Processes, func(a, b releasegate.ProcessSeen) int { return strings.Compare(a.Name, b.Name) })

		// The second project's repository, as init needs it: its origin and its
		// profile.
		for _, args := range [][]string{{"init", "--quiet"}, {"remote", "add", "origin", "https://github.com/" + second.CodeHost.Repo + ".git"}} {
			if out, err := exec.Command("git", append([]string{"-C", secondDir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		command("init", "--yes", "--repo-dir", secondDir, "--config", ld.cfgPath)
		await("the worker to serve "+rec.Second, secondWait, func() bool {
			hosts, err := ld.db.Hosts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(hosts, func(h projection.Host) bool { return !h.Projects[rec.Second].Served.IsZero() })
		})
		rec.Added = time.Now().UTC()
		inProgress("the worker served " + rec.Second)
		command("project", "pause", "--config", ld.cfgPath, rec.Second)
		await("the board to show "+rec.Second+" paused", secondWait, func() bool { p := board(); return p != nil && p.GetPaused() })
		rec.Paused = time.Now().UTC()
		time.Sleep(pickWait)
		if item2, err = drv2.NewItem(ld.owner, "The paused project's ready item", "The release gate checks that nobody works on this while the project is paused.\n",
			ports.MarkerReady, ports.MarkerTypeFeature); err != nil {
			t.Fatal(err)
		}
		rec.SecondItem = string(item2)
		inProgress(rec.Second + " was paused")
		t.Logf("%s is paused, with its ready item #%s; run %s of %s is in progress", rec.Second, item2, rec.Run, rec.First)
		if err := os.WriteFile(releaseFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	a := ld.attempt(ctx, seeds[0], 1)
	rec.Merged, rec.Rounds = a.Merged, a.Rounds
	for _, f := range a.Failures {
		t.Errorf("%s's item #%s: %s", rec.First, a.Item, f)
	}
	for _, r := range runs(rec.First, rec.Item) {
		if r.RunID == rec.Run {
			rec.RunResult = r.Result
		}
	}

	// The second project, as the first one's item merged.
	texts := postedTextsOf(ctx, t, drv2, ld.owner, item2, nil)
	var issue struct {
		State    string `json:"state"`
		Comments int    `json:"comments"`
		Labels   []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := drv2.Call(ld.owner, "GET", "/issues/"+rec.SecondItem, nil, &issue); err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, l := range issue.Labels {
		labels = append(labels, l.Name)
	}
	p := board()
	rec.Ended = time.Now().UTC()
	if p == nil {
		t.Fatalf("the board doesn't show %s", rec.Second)
	}
	seen := pausedProject{Paused: p.GetPaused(), Running: p.GetRunningItems(), DailyRuns: p.GetDailyRuns(), Runs: len(runs(rec.Second, rec.SecondItem)),
		State: issue.State, Comments: issue.Comments, Ready: slices.Contains(labels, second.Markers[string(ports.MarkerReady)].Label)}
	for _, bad := range seen.problems() {
		t.Errorf("%s: %s", rec.Second, bad)
	}

	for i := range rec.Processes {
		x := &rec.Processes[i]
		x.PIDAfter = x.PID
		if x.StartedAfter, err = processStarted(x.PID); err != nil {
			x.PIDAfter = 0
			t.Errorf("the %s: %v", x.Name, err)
		}
	}
	for _, bad := range rec.Problems() {
		t.Error(bad)
	}

	for k, v := range postedTextsOf(ctx, t, ld.drv, ld.owner, ports.ItemRef(a.Item), ld.changes[ports.ItemRef(a.Item)]) {
		texts[rec.First+" "+k] = v
	}
	// Only the two projects' own run directories: a worker of the owner's keeps
	// other projects' beside them.
	var dirs []string
	for _, name := range []string{rec.First, rec.Second} {
		ds, err := filepath.Glob(filepath.Join(ld.results, "item_"+name+"_*"))
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, ds...)
	}
	n := credentialCheck{Files: ld.logs, Dirs: dirs, Tokens: ld.tokens, MinTokens: 2, Texts: texts, TooFew: "the check knows too few tokens"}.run(t)
	t.Logf("checked %d logs and posted texts, and %d board reads", n, ld.reads)
}

// pausedProject is what the paused project looked like at the end.
type pausedProject struct {
	Paused    bool
	Running   []string // items with a workflow
	DailyRuns int64
	Runs      int    // handler runs of its ready item
	State     string // of its ready item, as GitHub has it
	Ready     bool   // it still has the ready label
	Comments  int
}

// problems are the signs that something worked on the paused project.
func (p pausedProject) problems() []string {
	var out []string
	if !p.Paused {
		out = append(out, "it isn't paused any more")
	}
	if len(p.Running) > 0 {
		out = append(out, fmt.Sprintf("items %v are running", p.Running))
	}
	if p.DailyRuns != 0 || p.Runs != 0 {
		out = append(out, fmt.Sprintf("it had %d agent runs today, %d of its ready item", p.DailyRuns, p.Runs))
	}
	if p.State != "open" || !p.Ready || p.Comments != 0 {
		out = append(out, fmt.Sprintf("its ready item was touched: %s, ready label %v, %d comments", p.State, p.Ready, p.Comments))
	}
	return out
}

func TestScenario11_3_Step12_APausedProjectIsUntouched(t *testing.T) {
	ok := pausedProject{Paused: true, State: "open", Ready: true}
	if bad := ok.problems(); len(bad) != 0 {
		t.Errorf("an untouched project has problems %q", bad)
	}
	for name, change := range map[string]func(*pausedProject){
		"resumed":        func(p *pausedProject) { p.Paused = false },
		"an item runs":   func(p *pausedProject) { p.Running = []string{"9"} },
		"an agent ran":   func(p *pausedProject) { p.DailyRuns = 1 },
		"the item ran":   func(p *pausedProject) { p.Runs = 1 },
		"closed":         func(p *pausedProject) { p.State = "closed" },
		"claimed":        func(p *pausedProject) { p.Ready = false },
		"commented upon": func(p *pausedProject) { p.Comments = 1 },
	} {
		p := ok
		change(&p)
		if len(p.problems()) != 1 {
			t.Errorf("%s: problems %q, want one", name, p.problems())
		}
	}
}

// processStarted is when the process started, as ps prints it. It fails for a
// process that isn't there.
func processStarted(pid int) (string, error) {
	c := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	c.Env = append(os.Environ(), "LC_ALL=C")
	out, err := c.Output()
	if s := strings.Join(strings.Fields(string(out)), " "); err == nil && s != "" {
		return s, nil
	}
	return "", fmt.Errorf("process %d isn't running (ps: %v)", pid, err)
}

func TestScenario11_3_Step12_AProcessIsKnownByItsStart(t *testing.T) {
	a, err := processStarted(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if b, err := processStarted(os.Getpid()); err != nil || a != b {
		t.Errorf("the start went from %q to %q (%v)", a, b, err)
	}
	c := exec.Command("true")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if s, err := processStarted(c.Process.Pid); err == nil {
		t.Errorf("a process that ended has the start %q", s)
	}
}

// writeProjectsReport writes the file that the gate reads
// (AGENT_LOOP_LIVE_PROJECTS_REPORT), if it asked for one.
func writeProjectsReport(t *testing.T, rec *releasegate.ProjectsRun) {
	t.Helper()
	path := os.Getenv("AGENT_LOOP_LIVE_PROJECTS_REPORT")
	if path == "" {
		return
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Error(err)
		return
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Error(err)
	}
}
