package github_test

import (
	"testing"

	"github.com/mayusuk/agent-loop/conformance"
	"github.com/mayusuk/agent-loop/internal/adapters/github/githubtest"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// stubJobs scripts never-started GitHub Actions jobs on the stub (C28).
type stubJobs struct {
	srv  *githubtest.Server
	runs []int64
}

func (j *stubJobs) SetGateNotStarted(c ports.Commit, gate string, cancelled bool) error {
	conclusion := "failure"
	if cancelled {
		conclusion = "cancelled"
	}
	j.runs = append(j.runs, j.srv.AddNeverStartedJobs(string(c), conclusion, gate))
	return nil
}

func (j *stubJobs) Reruns() []string {
	var out []string
	for _, r := range j.runs {
		for range j.srv.RerunsOf(r) {
			out = append(out, itoa(r))
		}
	}
	return out
}

func (p *stubProject) env() conformance.Env {
	return conformance.Env{
		Tracker: p.tracker, Host: p.host, Driver: p.driver, Jobs: &stubJobs{srv: p.srv},
		Owner: actorOf(p.owner), Human: actorOf(p.human), Bot: actorOf(p.bot),
		Coder: actorOf(p.coder), Reviewer: actorOf(p.reviewer), Loop: actorOf(p.loop),
		BaseBranch: "main", BranchPrefix: "agent/", Gates: []string{"ci"}, FeedPage: 5,
	}
}

// TestConformance runs every case against the stub GitHub, with a feed
// page of 5 so C12 crosses pages (work plan #14 D14, #16).
func TestConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Env { return newStub(t, 5).env() })
}

// TestConformanceTrackerOnly runs the tracker cases with no code host, as
// T9 did.
func TestConformanceTrackerOnly(t *testing.T) {
	conformance.RunTracker(t, func(t *testing.T) conformance.Env {
		e := newStub(t, 5).env()
		e.Host = nil
		return e
	})
}
