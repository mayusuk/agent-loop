package core

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/contract"
)

// Gates whose job never started (TECHNICAL-SPEC §8.4 rule 4a, §8.1 cause
// 5a, PRODUCT-SPEC FR-6 AC11, D52, #581).

func jobURL(job string) string { return "https://github.com/o/r/actions/runs/1/job/" + job }

// stuck is a gate whose job no runner took.
func stuck(name, job string) Gate {
	return Gate{Name: name, State: GateNotStarted, Conclusion: "cancelled", URL: jobURL(job),
		BuildSystem: "github-actions", RunRef: job, RerunRef: job}
}

func cancelledRun(name, job string) Gate {
	g := stuck(name, job)
	g.RerunRef = ""
	return g
}

// rerun asserts the decision only runs the gate's job again.
func (h *harness) rerun(gate, job string) RerunGate {
	h.t.Helper()
	h.noRunStage()
	for _, a := range h.acts {
		if r, ok := a.(RerunGate); ok {
			if r.Gate != gate || r.Ref != job || r.URL != jobURL(job) || r.Key == "" || r.Change != "57" || r.Head != h.s.Change.Head {
				h.t.Fatalf("rerun %+v, want %s job %s", r, gate, job)
			}
			if h.s.GateFixes != 0 || hasAction[PostStatus](h.acts) {
				h.t.Fatalf("a rerun must use no gate fix and post nothing: %v", h.record().Actions)
			}
			return r
		}
	}
	h.t.Fatalf("no RerunGate in %v (rule %q)", h.record().Actions, h.record().Rule)
	return RerunGate{}
}

func (h *harness) reran(r RerunGate) *harness {
	h.t.Helper()
	return h.do(GateRerun{At: h.at(), Head: r.Head, Gate: r.Gate, Ref: r.Ref, URL: r.URL})
}

// waits asserts the item reads the gates again after a poll interval.
func (h *harness) waits() *harness {
	h.t.Helper()
	h.state(StateChecking).noRunStage()
	if cg, ok := h.checkGates(); !ok || !cg.Recheck || !hasAction[Wait](h.acts) {
		h.t.Fatalf("actions %v, want a recheck after a poll interval", h.record().Actions)
	}
	return h
}

func (h *harness) notStartedEscalation(stage contract.Stage, reruns int, refused bool, jobs ...string) {
	h.t.Helper()
	ps := h.escalation(ReasonGateNotStarted)
	h.noRunStage()
	var links []string
	for _, j := range jobs {
		links = append(links, jobURL(j))
	}
	if ps.Stage != stage || ps.Attempt != reruns || ps.RerunRefused != refused || !slices.Equal(ps.Links, links) || len(ps.Gates) != len(jobs) {
		h.t.Fatalf("escalation %+v, want stage %s, %d reruns, refused %t, jobs %v", ps, stage, reruns, refused, jobs)
	}
	if h.s.GateFixes != 0 {
		h.t.Fatalf("%d gate fixes used", h.s.GateFixes)
	}
}

func checkingH1(t *testing.T, p Policy) *harness {
	t.Helper()
	return newHarness(t, p).manual().start(nil).implemented("h1").checking(contract.KindRound)
}

func TestFR6AC11_NeverStartedGateIsRerunThenPasses(t *testing.T) {
	h := checkingH1(t, Policy{})
	deadline := h.s.GateWait.Deadline
	h.gates("h1", stuck("test", "7"), pass("lint"))
	h.reran(h.rerun("test", "7")).waits()
	// The old job shows until the new attempt does: no second rerun.
	h.gates("h1", stuck("test", "7"), pass("lint")).waits()
	if hasAction[RerunGate](h.acts) {
		t.Fatal("the same job was run again twice")
	}
	h.gates("h1", pending("test"), pass("lint")).waits()
	if !h.s.GateWait.Deadline.Equal(deadline) {
		t.Fatal("a rerun moved the deadline")
	}
	h.gates("h1", pass("test"), pass("lint")).reviewKind(contract.KindRound)
	if h.s.GateFixes != 0 || h.s.RoundsUsed != 0 {
		t.Fatalf("gate fixes %d, rounds %d", h.s.GateFixes, h.s.RoundsUsed)
	}
}

func TestFR6AC11_GateRerunsAreLimited(t *testing.T) {
	h := checkingH1(t, Policy{})
	for _, job := range []string{"7", "8"} {
		h.gates("h1", stuck("test", job))
		h.reran(h.rerun("test", job))
	}
	h.gates("h1", stuck("test", "9"))
	h.notStartedEscalation(contract.StageReview, 2, false, "9")

	// An owner resume starts the count again.
	h.owner(MarkerNeedsOwner, false).checking(contract.KindRound)
	h.gates("h1", stuck("test", "9"))
	h.rerun("test", "9")

	h = checkingH1(t, Policy{MaxGateReruns: 1})
	h.gates("h1", stuck("test", "7"))
	h.reran(h.rerun("test", "7")).gates("h1", stuck("test", "8"))
	h.notStartedEscalation(contract.StageReview, 1, false, "8")
}

func TestFR6AC11_GateRerunsCountPerGateAndHead(t *testing.T) {
	h := checkingH1(t, Policy{MaxGateReruns: 1})
	// One job at a time; the second has a new ID in the new attempt.
	h.gates("h1", stuck("test", "7"), stuck("lint", "8"))
	h.reran(h.rerun("test", "7")).waits()
	h.gates("h1", pass("test"), stuck("lint", "10"))
	h.reran(h.rerun("lint", "10")).waits()

	// A real failure after the reruns is a gate fix, and its head counts anew.
	h.gates("h1", fail("test"), pass("lint")).addressMode(contract.ModeGateFailed)
	h.pushed("h2").checking(contract.KindRound)
	h.gates("h2", stuck("test", "20"), pass("lint"))
	found := false
	for _, a := range h.acts {
		_, ok := a.(RerunGate)
		found = found || ok
	}
	if !found {
		t.Fatalf("no rerun on the new head: %v", h.record().Actions)
	}
}

func TestFR6AC11_RefusedRerunEscalatesWithNoRun(t *testing.T) {
	h := checkingH1(t, Policy{})
	h.gates("h1", stuck("test", "7"))
	r := h.rerun("test", "7")
	h.do(GateRerun{At: h.at(), Head: r.Head, Gate: r.Gate, Ref: r.Ref, URL: r.URL, Refused: true})
	h.notStartedEscalation(contract.StageReview, 0, true, "7")
}

func TestFR6AC11_CancelledRunIsNotRerun(t *testing.T) {
	h := checkingH1(t, Policy{})
	h.gates("h1", cancelledRun("test", "7"), stuck("lint", "8"))
	h.notStartedEscalation(contract.StageReview, 0, false, "7")
}

func TestFR6AC11_NeverStartedGateAtTheDeadline(t *testing.T) {
	h := checkingH1(t, Policy{})
	at := At{h.s.GateWait.Deadline}
	h.do(GatesChecked{At: at, Head: "h1", Gates: []Gate{stuck("test", "7"), pending("lint")}})
	h.notStartedEscalation(contract.StageReview, 0, false, "7")

	// One already run again has no result yet: the time limit's own reason.
	h = checkingH1(t, Policy{})
	h.gates("h1", stuck("test", "7"))
	h.reran(h.rerun("test", "7"))
	h.do(GatesChecked{At: At{h.s.GateWait.Deadline}, Head: "h1", Gates: []Gate{stuck("test", "7")}})
	h.escalation(ReasonTimeLimit)
}

// A failed gate comes first, and a never-started one is neither the coder's
// to fix nor a failure of the base tip.
func TestFR6AC11_NeverStartedIsNotAFailure(t *testing.T) {
	h := checkingH1(t, Policy{})
	h.do(GatesChecked{At: h.at(), Head: "h1", Gates: []Gate{stuck("lint", "7"), failedCI("test", "8")},
		Base: []Gate{pass("lint"), stuck("test", "9")}})
	h.gateFix(1, "test")
}

func TestFR6AC11_HeadMovedDuringARerun(t *testing.T) {
	h := checkingH1(t, Policy{})
	h.gates("h1", stuck("test", "7"))
	h.rerun("test", "7")
	h.do(HeadMoved{At: h.at(), Commit: "h2"})
	h.do(GateRerun{At: h.at(), Head: "h1", Gate: "test", Ref: "7", Refused: true}).checking(contract.KindRound)
	if h.s.GateReruns != nil {
		t.Fatalf("counted on the old head: %+v", h.s.GateReruns)
	}
}

func TestFR6AC11_PauseDuringARerun(t *testing.T) {
	h := checkingH1(t, Policy{})
	h.gates("h1", stuck("test", "7"))
	r := h.rerun("test", "7")
	h.owner(MarkerPaused, true).state(StatePaused)
	h.reran(r).state(StatePaused)
	h.owner(MarkerPaused, false).checking(contract.KindRound)
	h.gates("h1", stuck("test", "7")) // asked again: the code host knows it ran
	h.rerun("test", "7")
}

func TestFR7AC6_NeverStartedGateInMerging(t *testing.T) {
	check := func(gs ...Gate) MergeChecked {
		c := clean()
		c.Gates = gs
		return c
	}
	h := merging(t, Policy{MaxGateReruns: 1})
	h.check(check(stuck("test", "7")))
	h.reran(h.rerun("test", "7")).state(StateMerging)
	if !slices.ContainsFunc(h.acts, func(a Action) bool { c, ok := a.(CheckMerge); return ok && c.Recheck && c.Head == "h1" }) {
		t.Fatalf("actions %v, want a recheck", h.record().Actions)
	}
	h.check(check(stuck("test", "7"))).state(StateMerging)
	if hasAction[RerunGate](h.acts) || hasAction[Merge](h.acts) {
		t.Fatalf("actions %v, want only a wait", h.record().Actions)
	}
	h.check(check(pass("test")))
	h.mergeAction()

	h = merging(t, Policy{MaxGateReruns: 1})
	h.check(check(stuck("test", "7")))
	h.reran(h.rerun("test", "7")).check(check(stuck("test", "8")))
	h.notStartedEscalation(StageMerge, 1, false, "8")

	h = merging(t, Policy{})
	h.check(check(stuck("test", "7")))
	r := h.rerun("test", "7")
	h.do(GateRerun{At: h.at(), Head: r.Head, Gate: r.Gate, Ref: r.Ref, URL: r.URL, Refused: true})
	h.notStartedEscalation(StageMerge, 0, true, "7")

	h = merging(t, Policy{})
	h.check(check(stuck("lint", "7"), fail("test"))).escalation(ReasonGateFailed)
}

// A late answer changes nothing.
func TestFR6AC11_StaleRerunAnswerIsIgnored(t *testing.T) {
	h := inReview(t, Policy{})
	h.do(GateRerun{At: h.at(), Head: "h1", Gate: "test", Ref: "7"}).state(StateInReview)
	if h.s.GateReruns != nil || h.record().Rule != "ignored" {
		t.Fatalf("%+v, rule %q", h.s.GateReruns, h.record().Rule)
	}
}

// State and events stored before #581 decode, and encode as they did.
func TestFR12AC5_GateRerunStateIsAdditive(t *testing.T) {
	h := checkingH1(t, Policy{})
	b, err := json.Marshal(h.s)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"GateReruns", "RerunRef", "Links", "RerunRefused"} {
		if strings.Contains(string(b), k) {
			t.Errorf("an unused %s is stored: %s", k, b)
		}
	}
	h.gates("h1", stuck("test", "7"))
	h.reran(h.rerun("test", "7"))
	if b, err = json.Marshal(h.s); err != nil {
		t.Fatal(err)
	}
	var back ItemState
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back.GateReruns, h.s.GateReruns) {
		t.Fatalf("%v: %+v, want %+v", err, back.GateReruns, h.s.GateReruns)
	}
	c := h.s.Clone()
	c.GateReruns.Gates[0].N = 9
	if h.s.GateReruns.Gates[0].N != 1 {
		t.Fatal("Clone shares the reruns")
	}
	// A recorded 0.5.0 read says fail, and is decided as it was.
	var old GatesChecked
	if err := json.Unmarshal([]byte(`{"Time":"2026-11-16T10:00:00Z","Head":"h1","Gates":[{"Name":"test","State":"fail","Conclusion":"cancelled"}]}`), &old); err != nil {
		t.Fatal(err)
	}
	checkingH1(t, Policy{}).do(old).addressMode(contract.ModeGateFailed)
}

// Whatever happens, one gate gets at most max_gate_reruns reruns on a head
// between owner resumes, and a job is never asked for twice in a row.
func TestFR6AC11_RerunsStayWithinTheLimit(t *testing.T) {
	reruns, limited := 0, 0
	for seed := int64(1); seed <= 2000; seed++ {
		r := rand.New(rand.NewSource(seed))
		p := Policy{MaxGateReruns: 1 + r.Intn(3)}
		h := newHarness(t, p).manual().start(nil).implemented("h1")
		n, last, job := 0, "", 1
		for range 25 {
			if h.s.State == StateEscalated {
				limited++
				h.owner(MarkerNeedsOwner, false)
				n, last = 0, ""
			}
			if h.s.State != StateChecking {
				break
			}
			if r.Intn(2) == 0 {
				job++
			}
			ref := strconv.Itoa(job)
			h.gates("h1", []Gate{stuck("test", ref), stuck("test", ref), pending("test")}[r.Intn(3)])
			if hasAction[RerunGate](h.acts) {
				if n++; n > p.MaxGateReruns || ref == last {
					t.Fatalf("seed %d: rerun %d of job %s (last %s), limit %d", seed, n, ref, last, p.MaxGateReruns)
				}
				last = ref
				reruns++
				h.reran(h.rerun("test", ref))
			}
		}
	}
	if reruns == 0 || limited == 0 {
		t.Fatalf("%d reruns, %d escalations: the test proves nothing", reruns, limited)
	}
}
