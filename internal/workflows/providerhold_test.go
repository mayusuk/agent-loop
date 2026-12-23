package workflows

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
)

// replies records the project's whole admission replies to stand-in stage
// runs, keyed "<item> <run>".
type replies struct {
	mu  sync.Mutex
	got []string
	rep map[string]AdmissionReply
}

func (r *replies) watch(w *wfHarness) {
	r.rep = map[string]AdmissionReply{}
	w.env.OnSignalExternalWorkflow(mock.Anything, mock.MatchedBy(func(id string) bool { return strings.HasPrefix(id, "fake/") }), "", SignalAdmission, mock.Anything).Return(
		func(_, id, _, _ string, arg any) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			a := arg.(AdmissionReply)
			k := fmt.Sprintf("%s %s", strings.TrimPrefix(id, "fake/"), a.RunID)
			r.got = append(r.got, k+" "+string(a.Admission))
			r.rep[k] = a
			return nil
		}).Maybe()
}

func (r *replies) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

func holdState(w *wfHarness, until time.Time) *ProjectState {
	return &ProjectState{
		Daily:         today(w),
		ProviderHolds: map[string]time.Time{"claude:me": until},
		StageScopes:   map[contract.Stage]string{contract.StageImplement: "claude:me"},
	}
}

func implementReq(item, run string, slots bool) AdmitRequest {
	r := agentReq(item, run)
	r.Slots, r.Stage = slots, contract.StageImplement
	return r
}

// D13, FR-16 AC5, work plan #178 D9: while the project's hold of a scope is
// live, another item's agent stage asking for admission is answered
// waiting_limit with reason provider_limit, the scope and the hold's end,
// and takes no daily-limit unit; a stage that isn't an agent run is
// admitted.
func TestD13_LiveHoldRefusesAnotherItemsAgentStage(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 2
	w.cfg.SupervisorInterval = 6 * time.Hour
	var r replies
	r.watch(w)
	until := w.f.Now().Add(2 * time.Hour)
	w.signalAt(30*time.Minute, SignalAdmit, implementReq("b", "b1", false))
	w.signalAt(31*time.Minute, SignalAdmit, AdmitRequest{WorkflowID: "fake/c", Item: "c", RunID: "c1"})
	end := w.runProjectFrom(holdState(w, until))
	if got, want := r.list(), []string{"b b1 waiting_limit", "c c1 granted"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	rep := r.rep["b b1"]
	if rep.Reason != core.WaitProviderLimit || rep.Scope != "claude:me" || !rep.Until.Equal(until) {
		t.Fatalf("reply %+v, want provider_limit claude:me until %v", rep, until)
	}
	if end.Daily.Runs != 0 {
		t.Fatalf("a refused stage took a daily-limit unit: %+v", end.Daily)
	}
	// The reply, as the item gets it, is the provider-limit event.
	if e, ok := rep.event(until).(core.ProviderLimitReached); !ok || e.RunID != "b1" || !e.Until.Equal(until) {
		t.Fatalf("event %+v", rep.event(until))
	}
}

// D13, work plan #178 D9: a stage waiting for an agent-run slot that is
// granted while a hold is live is refused with waiting_limit and doesn't
// keep the slot.
func TestD13_SlotGrantedDuringHoldIsRefused(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 1
	w.cfg.SupervisorInterval = 30 * time.Minute
	var r replies
	r.watch(w)
	w.dep = &fakeDeployment{w: w}
	w.env.OnSignalExternalWorkflow(mock.Anything, DeploymentID, "", SignalSlotRequest, mock.Anything).Return(errors.New("no deployment"))
	st := holdState(w, w.f.Now().Add(2*time.Hour))
	st.Slots = SlotState{
		Waiting: []SlotWaiter{{AdmitRequest: implementReq("b", "b1", true), Told: true}},
		Asking:  "project/p#1", Queued: true, Seq: 1,
	}
	end := w.runProjectFrom(st)
	if got, want := r.list(), []string{"b b1 waiting_limit"}; !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if rep := r.rep["b b1"]; rep.Reason != core.WaitProviderLimit || rep.Scope != "claude:me" {
		t.Fatalf("reply %+v", rep)
	}
	if len(end.Slots.Held) != 0 || len(end.Slots.Waiting) != 0 {
		t.Fatalf("slots %+v: the refused stage must hold no slot", end.Slots)
	}
	if end.Daily.Runs != 0 {
		t.Fatalf("daily %+v", end.Daily)
	}
}

// FR-10 AC2, work plan #178 D7: an owner resume's bypass lets that item's
// next agent stage start despite the hold, once; the hold stays for every
// other item and for the same item's later stage. A request brings its own
// bypass; an item on code before #637 signals it.
func TestD13_BypassIsOnceForOneItem(t *testing.T) {
	w := newWF(t)
	w.cfg.AgentRuns = 2
	w.cfg.SupervisorInterval = 6 * time.Hour
	var r replies
	r.watch(w)
	until := w.f.Now().Add(2 * time.Hour)
	st := holdState(w, until)
	// b and the later a2 are refused after the bypass, so the hold stays.
	w.signalAt(time.Minute, SignalProviderWait, ProviderWaitSignal{WorkflowID: "fake/a", Item: "a", Bypass: true})
	w.signalAt(2*time.Minute, SignalAdmit, implementReq("b", "b1", false))
	w.signalAt(3*time.Minute, SignalAdmit, implementReq("a", "a1", false))
	w.signalAt(4*time.Minute, SignalAdmit, implementReq("a", "a2", false))
	own := implementReq("b", "b2", false)
	own.Bypass = true
	w.signalAt(5*time.Minute, SignalAdmit, own)
	w.signalAt(6*time.Minute, SignalAdmit, implementReq("b", "b3", false))
	end := w.runProjectFrom(st)
	want := []string{"b b1 waiting_limit", "a a1 granted", "a a2 waiting_limit", "b b2 granted", "b b3 waiting_limit"}
	if got := r.list(); !slices.Equal(got, want) {
		t.Fatalf("admissions %v, want %v", got, want)
	}
	if len(end.HoldBypass) != 0 {
		t.Fatalf("bypass kept: %v", end.HoldBypass)
	}
}
