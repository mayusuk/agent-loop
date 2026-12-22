package github_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/adapters/github"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// GitHub Actions jobs that never got a runner (INTEGRATION-SPEC §9.7, #581).

// gate reads the one required gate, ci, on head.
func (p *stubProject) gate(t *testing.T, ref ports.ChangeRef, head ports.Commit) ports.GateResult {
	t.Helper()
	got, err := p.host.Gates(ctx, ref, head)
	must(t, err)
	if len(got) != 1 {
		t.Fatalf("gates %+v", got)
	}
	return got[0]
}

func rerunStub(t *testing.T) (*stubProject, ports.ChangeRef, ports.Commit) {
	t.Helper()
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	return p, ref, head
}

// rerunPosts counts the rerun calls sent.
func (p *stubProject) rerunPosts() int {
	n := 0
	for _, r := range p.srv.Requests() {
		if strings.Contains(fmt.Sprint(r), "/rerun") {
			n++
		}
	}
	return n
}

func TestFR6AC11_GatesTellsANeverStartedJobFromAFailure(t *testing.T) {
	p, ref, head := rerunStub(t)
	p.srv.AddCheckRun(string(head), "ci", "completed", "cancelled") // it had steps
	if g := p.gate(t, ref, head); g.State != ports.GateFail || g.RerunRef != "" {
		t.Errorf("cancelled after it started: %+v, want fail", g)
	}
	p.srv.AddNeverStartedJobs(string(head), "failure", "ci")
	if g := p.gate(t, ref, head); g.State != ports.GateNotStarted || g.RerunRef == "" || g.RerunRef != g.RunRef || g.Conclusion != "cancelled" || g.URL == "" {
		t.Errorf("no runner: %+v, want not_started with the job to rerun", g)
	}
	p.srv.AddNeverStartedJobs(string(head), "", "ci")
	if g := p.gate(t, ref, head); g.State != ports.GatePending || g.RerunRef != "" {
		t.Errorf("another job of the run still runs: %+v, want pending", g)
	}
	p.srv.AddNeverStartedJobs(string(head), "cancelled", "ci")
	if g := p.gate(t, ref, head); g.State != ports.GateNotStarted || g.RerunRef != "" {
		t.Errorf("cancelled run: %+v, want not_started and no rerun", g)
	}
	p.srv.AddCheckRunFrom(string(head), "ci", "completed", "failure", "circleci", "")
	if g := p.gate(t, ref, head); g.State != ports.GateFail {
		t.Errorf("another app's check: %+v, want fail", g)
	}
	// GitHub won't say: as before #581.
	p.srv.AddNeverStartedJobs(string(head), "failure", "ci")
	p.srv.RefuseJobStart()
	if g := p.gate(t, ref, head); g.State != ports.GateFail || g.RerunRef != "" {
		t.Errorf("unreadable job: %+v, want fail", g)
	}
}

// The jobs that didn't run again get new IDs in the new attempt, so a second
// never-started job is rerun by its new one.
func TestFR6AC11_RerunGateStartsANewAttempt(t *testing.T) {
	p, ref, head := rerunStub(t)
	p.srv.RequireChecks("ci", "lint")
	run := p.srv.AddNeverStartedJobs(string(head), "failure", "ci", "lint")
	read := func() (ci, lint ports.GateResult) {
		t.Helper()
		got, err := p.host.Gates(ctx, ref, head)
		must(t, err)
		return got[0], got[1]
	}
	ci, lint := read()
	must(t, p.host.RerunGate(ctx, ref, ci.RerunRef, "k1"))
	if a, b := read(); a.State != ports.GatePending || b.State != ports.GatePending {
		t.Errorf("during the new attempt: %+v, %+v, want both pending", a, b)
	}
	p.srv.FinishRun(run, "success")
	a, b := read()
	if a.State != ports.GatePass || b.State != ports.GateNotStarted || b.RerunRef == lint.RerunRef {
		t.Errorf("after it: %+v, %+v, want a pass and lint not started under a new ID", a, b)
	}
	// The old attempt's job was run again as far as anyone can: no call.
	must(t, p.host.RerunGate(ctx, ref, lint.RerunRef, "k2"))
	must(t, p.host.RerunGate(ctx, ref, b.RerunRef, "k3"))
	if n := p.srv.RerunsOf(run); n != 2 {
		t.Errorf("%d reruns, want 2", n)
	}
}

// A crash after GitHub took the rerun, or a lost answer, never runs the job
// twice, also once the new attempt has ended (TECHNICAL-SPEC §9).
func TestNFR2_RerunGateRepeatedRunsTheJobOnce(t *testing.T) {
	p, ref, head := rerunStub(t)
	run := p.srv.AddNeverStartedJobs(string(head), "failure", "ci")
	job := p.gate(t, ref, head).RerunRef
	p.srv.SetRerunFault(http.StatusBadGateway, true)
	if err := p.host.RerunGate(ctx, ref, job, "k"); !errors.Is(err, ports.ErrTransient) {
		t.Fatalf("a lost answer: %v, want it returned for a retry", err)
	}
	must(t, p.host.RerunGate(ctx, ref, job, "k"))
	p.srv.FinishRun(run, "")
	must(t, p.host.RerunGate(ctx, ref, job, "k"))
	if n := p.srv.RerunsOf(run); n != 1 || p.rerunPosts() != 1 {
		t.Errorf("%d reruns, %d calls, want 1 and 1", n, p.rerunPosts())
	}
	// 403 "already running" from a race is a success, not a refusal.
	job = p.gate(t, ref, head).RerunRef
	p.srv.SetRerunFault(http.StatusForbidden, true)
	must(t, p.host.RerunGate(ctx, ref, job, "k2"))
	if n := p.srv.RerunsOf(run); n != 2 {
		t.Errorf("%d reruns, want 2", n)
	}
}

func TestFR13AC4_RerunGateWithoutThePermission(t *testing.T) {
	p, ref, head := rerunStub(t)
	run := p.srv.AddNeverStartedJobs(string(head), "failure", "ci")
	job := p.gate(t, ref, head).RerunRef
	for _, level := range []string{"", "read"} {
		perms := goodPerms()[ports.IdentityLoop]
		if delete(perms, "actions"); level != "" {
			perms["actions"] = level
		}
		p.srv.SetInstallPermissions(loopApp, perms)
		if err := p.host.RerunGate(ctx, ref, job, "k"); !errors.Is(err, ports.ErrPermission) {
			t.Errorf("actions %q: %v, want ErrPermission", level, err)
		}
	}
	// Telling the job from a failure needs no such permission.
	if g := p.gate(t, ref, head); g.State != ports.GateNotStarted {
		t.Errorf("%+v, want not_started", g)
	}
	if p.srv.RerunsOf(run) != 0 {
		t.Error("the job ran again")
	}

	// A host with no rerun token (a local command) never tries.
	h, err := github.NewHost(p.client, github.HostConfig{
		Identities: github.Identities{Coder: actorOf(p.coder), Reviewer: actorOf(p.reviewer), Loop: actorOf(p.loop)}})
	must(t, err)
	if err := h.RerunGate(ctx, ref, job, "k"); !errors.Is(err, ports.ErrPermission) {
		t.Errorf("no rerun client: %v, want ErrPermission", err)
	}
}

func TestFR6AC11_RerunGateRefusals(t *testing.T) {
	p, ref, _ := rerunStub(t)
	if err := p.host.RerunGate(ctx, ref, "999999", "k"); !errors.Is(err, ports.ErrNotFound) {
		t.Errorf("unknown job: %v", err)
	}
	for _, bad := range []string{"", "x", "../1", "-1"} {
		if err := p.host.RerunGate(ctx, ref, bad, "k"); !errors.Is(err, ports.ErrConflict) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// #581: the loop app may lack actions: write. Validate warns, and doesn't
// report it as extra when it is there.
func TestNFR4AC1_ValidateWarnsWithoutTheRerunPermission(t *testing.T) {
	p := newStub(t, 100)
	p.cleanRepo(t)
	if got := problems(t, p.ownerHost(t).Validate(ctx, goodHostProfile())); got != "" {
		t.Errorf("with actions: write: %q", got)
	}
	for _, level := range []string{"", "read"} {
		p.perms[ports.IdentityLoop]["actions"] = level
		ps := p.ownerHost(t).Validate(ctx, goodHostProfile())
		if got := problems(t, ps); got != "warning:app_permission_optional" || !strings.Contains(ps[0].Message, "never got a runner") || !strings.Contains(ps[0].Hint, "actions: write") {
			t.Errorf("actions %q: %q %+v", level, got, ps)
		}
	}
	p.perms[ports.IdentityLoop]["actions"] = "write"
	p.perms[ports.IdentityCoder]["actions"] = "write"
	if got := problems(t, p.ownerHost(t).Validate(ctx, goodHostProfile())); got != "error:app_permission_extra" {
		t.Errorf("the coder app with actions: write: %q, want an error", got)
	}
}

// Review #599 R2: the rerun of a job of an older head is not sent, also
// while the pull request still shows that head after a push.
func TestFR6AC11_RerunGateOfAnOlderHeadIsNotSent(t *testing.T) {
	for _, lag := range []bool{false, true} {
		p, ref, head := rerunStub(t)
		run := p.srv.AddNeverStartedJobs(string(head), "failure", "ci")
		job := p.gate(t, ref, head).RerunRef
		p.srv.SetPullLag(lag)
		ch, err := p.host.Change(ctx, ref)
		must(t, err)
		_, err = p.driver.Push(actorOf(p.owner), ch.Branch)
		must(t, err)
		if err := p.host.RerunGate(ctx, ref, job, "k"); !errors.Is(err, ports.ErrHeadMoved) {
			t.Errorf("pull lag %t: %v, want ErrHeadMoved", lag, err)
		}
		if n := p.srv.RerunsOf(run); n != 0 || p.rerunPosts() != 0 {
			t.Errorf("pull lag %t: %d reruns, %d calls", lag, n, p.rerunPosts())
		}
	}
}
