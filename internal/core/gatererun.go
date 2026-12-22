package core

import (
	"slices"
	"time"

	"github.com/mayusuk/agent-loop/contract"
)

// A gate whose job never started, such as one no runner took, says nothing
// about the code: the loop asks the code host to run the job again, with no
// agent run and no gate fix (TECHNICAL-SPEC §8.4 rule 4a, §8.1 cause 5a).

// GateReruns counts the reruns done on one head. A new head starts again.
type GateReruns struct {
	Head  string
	Gates []GateRerunCount
}

// GateRerunCount is one gate's reruns: how many, and the RerunRef of the
// last job run again. While the code host still reports that job, its new
// run hasn't shown yet.
type GateRerunCount struct {
	Name string
	Ref  string
	N    int
}

// RerunGate asks the workflow to run a never-started gate's job again. Its
// outcome is GateRerun. Head and URL come back with it.
type RerunGate struct {
	Key    string
	Change string
	Head   string
	Gate   string
	Ref    string
	URL    string `json:",omitempty"`
}

// GateRerun is the workflow's answer to RerunGate: the job Ref runs again,
// or with Refused, the code host won't let the loop run it.
type GateRerun struct {
	At
	Head    string
	Gate    string
	Ref     string
	URL     string `json:",omitempty"`
	Refused bool   `json:",omitempty"`
	// Moved is the change's head when the code host was not asked, because
	// it is no longer the job's commit.
	Moved string `json:",omitempty"`
}

// RerunStop is why the loop doesn't run a never-started gate's job again.
type RerunStop string

// The causes, which the escalation's comment explains.
const (
	RerunUsedUp    RerunStop = "used_up"   // max_gate_reruns reruns done
	RerunRefused   RerunStop = "refused"   // the code host refused the rerun
	RerunCancelled RerunStop = "cancelled" // its run was cancelled
	RerunDeadline  RerunStop = "deadline"  // the wait's time limit was reached
)

// rerunsOf is the gate's count on the change's current head.
func (s ItemState) rerunsOf(gate string) GateRerunCount {
	if r := s.GateReruns; r != nil && s.Change != nil && r.Head == s.Change.Head {
		if i := slices.IndexFunc(r.Gates, func(g GateRerunCount) bool { return g.Name == gate }); i >= 0 {
			return r.Gates[i]
		}
	}
	return GateRerunCount{Name: gate}
}

// notStarted acts on the gates whose job never started, and reports whether
// it decided. A gate whose rerun was asked for and hasn't shown yet is left
// to the caller, as one with no result. One job is run again at a time: the
// code host can't rerun a second job of a run that is under way. So while a
// rerun hasn't shown yet, no other gate is chosen: its job may be of the
// same run, whose new attempt hides that it wasn't run again.
func (d *decision) notStarted(gates []Gate, stage contract.Stage, deadline time.Time) bool {
	var next *Gate
	awaited := false
	esc := Escalation{Reason: ReasonGateNotStarted, Stage: stage}
	for _, g := range gates {
		if g.State != GateNotStarted {
			continue
		}
		r := d.s.rerunsOf(g.Name)
		var stop RerunStop
		switch {
		case g.RerunRef == "":
			stop = RerunCancelled
		case r.N >= d.p.maxGateReruns():
			stop = RerunUsedUp
		case !d.at.Before(deadline):
			stop = RerunDeadline
		}
		switch {
		case g.RerunRef != "" && g.RerunRef == r.Ref:
			awaited = true
		case stop != "":
			if !slices.Contains(esc.RerunStops, stop) {
				esc.RerunStops = append(esc.RerunStops, stop)
			}
			esc.Gates = append(esc.Gates, g.Name)
			if g.URL != "" {
				esc.Links = append(esc.Links, g.URL)
			}
			esc.Attempt = max(esc.Attempt, r.N)
		case next == nil:
			next = &g
		}
	}
	switch {
	case len(esc.Gates) > 0:
		d.escalate(esc, "TECHNICAL-SPEC §8.4 rule 4a: a required gate's job never started and the loop can't run it again")
	case next != nil && !awaited:
		d.emit(RerunGate{Key: d.key("rerun_gate"), Change: d.s.Change.Ref, Head: d.s.Change.Head,
			Gate: next.Name, Ref: next.RerunRef, URL: next.URL})
		d.rule = "TECHNICAL-SPEC §8.4 rule 4a: a required gate's job never started: run it again"
	default:
		return false
	}
	return true
}

// gateRerun records a rerun and reads the gates again after a poll
// interval, or escalates a refused one. The count is made here, once the
// code host has taken the rerun, so a rerun a hold cancelled isn't counted.
func (d *decision) gateRerun(e GateRerun, stage contract.Stage) {
	if stage == StageMerge && (d.s.Merge == nil || d.s.Merge.Calling) || stage != StageMerge && d.s.GateWait == nil {
		return
	}
	// Nothing was sent when the code host found another head. That head is
	// news only while the core still has the job's.
	if e.Moved != "" && e.Head == d.s.Change.Head {
		d.headMoved(HeadMoved{At: e.At, Commit: e.Moved})
	}
	head := d.s.Change.Head
	moved := e.Head != head
	r := d.s.rerunsOf(e.Gate)
	switch {
	case moved:
		d.rule = "TECHNICAL-SPEC §8.4 head moved while a gate's job was run again: read the new head's gates"
	case e.Moved != "":
		// Moved away and back again before the head was read.
		d.rule = "TECHNICAL-SPEC §8.4 rule 4a: the rerun was not sent: check the gates again"
	case e.Refused:
		esc := Escalation{Reason: ReasonGateNotStarted, Stage: stage, Gates: []string{e.Gate}, Attempt: r.N, RerunStops: []RerunStop{RerunRefused}}
		if e.URL != "" {
			esc.Links = []string{e.URL}
		}
		d.escalate(esc, "TECHNICAL-SPEC §8.4 rule 4a: a required gate's job never started and the code host refused the rerun")
		return
	default:
		if d.s.GateReruns == nil || d.s.GateReruns.Head != head {
			d.s.GateReruns = &GateReruns{Head: head}
		}
		gs := slices.DeleteFunc(d.s.GateReruns.Gates, func(g GateRerunCount) bool { return g.Name == e.Gate })
		d.s.GateReruns.Gates = append(gs, GateRerunCount{Name: e.Gate, Ref: e.Ref, N: r.N + 1})
		d.rule = "TECHNICAL-SPEC §8.4 rule 4a: a never-started gate's job runs again: check the gates again"
	}
	if stage == StageMerge {
		d.emit(CheckMerge{Change: d.s.Change.Ref, Head: head, Recheck: !moved})
	} else {
		d.emit(CheckGates{Change: d.s.Change.Ref, Head: head, Recheck: !moved})
	}
	if !moved {
		d.emit(Wait{Reason: "required gate pending"})
	}
}
