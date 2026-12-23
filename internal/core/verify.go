package core

import (
	"slices"

	"github.com/mayusuk/agent-loop/contract"
)

// StageEnvironmentCheck names an environment check in run IDs and in the
// stage_runs table. It is not one of the contract's stages: no handler runs
// it (INTEGRATION-SPEC §4.1).
const StageEnvironmentCheck contract.Stage = "environment_check"

// Held is a coder run's valid result that waits for the environment check
// (TECHNICAL-SPEC §8.5). Its text stays in the run's directory.
type Held struct {
	// Stage is implement or address.
	Stage contract.Stage
	// Run is the coder run whose directory has the result: an implement
	// run's environment fix replaces it, an address run's doesn't.
	Run Run
	// Attempt is the last coder run's attempt, which its checks carry.
	Attempt int
	// Head is the branch's head as last read.
	Head string
	// Address is what a held address result replied.
	Address *AddressOutcome `json:",omitempty"`
	// Kept is set for a coder's unchecked commit (ItemState.Unchecked), which
	// has no result to post: the review that waits for its check.
	Kept *GateWait `json:",omitempty"`
	// Answered: the last coder run's result was checked and didn't pass, so
	// an abort or a release drops it without another check.
	Answered bool `json:",omitempty"`
	// Check is the check in flight, and Posting the key of the PostHeld in
	// flight.
	Check   *EnvironmentRun `json:",omitempty"`
	Posting string          `json:",omitempty"`
	// Fix is an environment fix that has its record and stopped at a limit:
	// the next failed check goes on with it, with no new record.
	Fix *FixRun `json:",omitempty"`
	// Bypass: the owner ended a provider-limit wait, so the next environment
	// fix starts despite the project's hold (FR-16 AC5). The check before it
	// is no agent stage and doesn't use that up.
	Bypass bool `json:",omitempty"`
}

func (h *Held) clone() *Held {
	if h == nil {
		return nil
	}
	c := *h
	c.Run = h.Run.clone()
	if h.Address != nil {
		c.Address = &AddressOutcome{Head: h.Address.Head, Replies: slices.Clone(h.Address.Replies), ManualReplies: slices.Clone(h.Address.ManualReplies)}
	}
	if h.Kept != nil {
		k := *h.Kept
		c.Kept = &k
	}
	if h.Check != nil {
		r := *h.Check
		c.Check = &r
	}
	if h.Fix != nil {
		f := *h.Fix
		c.Fix = &f
	}
	return &c
}

// EnvironmentRun is an environment check in flight. Crashes counts the checks
// before it that gave no answer.
type EnvironmentRun struct {
	RunID   string
	Crashes int `json:",omitempty"`
}

// FixRun is where an environment fix goes on.
type FixRun struct{ Attempt, Crashes int }

// FailedCheck is a failed environment check, as an environment fix's input,
// its record and an escalation name it (INTEGRATION-SPEC §3.6, §6.5).
type FailedCheck struct {
	// RunID is the check's run, whose directory has the log.
	RunID string
	Head  string
	Step  contract.EnvironmentStep
	// ExitCode is contract.NoExitCode when nothing exited. Reason then says
	// what failed.
	ExitCode int
	Reason   string `json:",omitempty"`
}

// CheckEnvironment asks the workflow to read the branch's remote head, make
// the trust check on it and run the environment check there. Its answer is
// EnvironmentChecked (TECHNICAL-SPEC §8.5).
type CheckEnvironment struct {
	RunID string
	// Stage and Attempt are the held result's stage and the last coder run's
	// attempt.
	Stage   contract.Stage
	Attempt int
	// Change is empty before implement opened one; Branch is then the
	// implement branch number.
	Change   string `json:",omitempty"`
	Branch   int    `json:",omitempty"`
	Approved []string
	// Passed is the last head that passed, which isn't checked again.
	Passed string `json:",omitempty"`
}

// PostHeld posts the held result for Head: it opens the change, or posts the
// replies. Its outcome is HeldPosted.
type PostHeld struct {
	Key   string
	Stage contract.Stage
	// RunID is the coder run whose directory has the result.
	RunID  string
	Mode   contract.AddressMode `json:",omitempty"`
	Change string               `json:",omitempty"`
	Branch int                  `json:",omitempty"`
	Head   string
}

// EnvironmentAnswer is how an environment check ended.
type EnvironmentAnswer string

// The answers. EnvironmentNoAnswer is a host fault or a lost worker, which
// says nothing about the change. EnvironmentNotStarted is a check that an
// owner hold came before.
const (
	EnvironmentPassed     EnvironmentAnswer = "passed"
	EnvironmentFailed     EnvironmentAnswer = "failed"
	EnvironmentTimedOut   EnvironmentAnswer = "timed_out"
	EnvironmentNoAnswer   EnvironmentAnswer = "no_answer"
	EnvironmentNotStarted EnvironmentAnswer = "not_started"
	EnvironmentUntrusted  EnvironmentAnswer = "untrusted"
)

// EnvironmentChecked is the answer to CheckEnvironment. Head is the checked
// head, and Moved the branch's head when the check ended if that was another
// one. Report belongs to an untrusted head; Step, ExitCode and Reason to a
// failed check.
type EnvironmentChecked struct {
	At
	RunID    string
	Answer   EnvironmentAnswer
	Head     string                   `json:",omitempty"`
	Moved    string                   `json:",omitempty"`
	Step     contract.EnvironmentStep `json:",omitempty"`
	ExitCode int                      `json:",omitempty"`
	Reason   string                   `json:",omitempty"`
	Report   TrustReport              `json:",omitzero"`
}

// HeldPosted is the outcome of PostHeld. Moved is the branch's head when it
// was no longer the checked one, Lost says the run's directory is gone, and
// Refused is why the code host refuses the post for good. With none of them
// the result is posted, and Change is an implement run's change.
type HeldPosted struct {
	At
	Key    string
	Change string `json:",omitempty"`
	// Head is an adopted change's head when it isn't the held one.
	Head    string `json:",omitempty"`
	Moved   string `json:",omitempty"`
	Lost    bool   `json:",omitempty"`
	Refused string `json:",omitempty"`
}

// Name, Kind and the marker methods.
func (EnvironmentChecked) Name() string { return "environment_checked" }
func (HeldPosted) Name() string         { return "held_posted" }
func (CheckEnvironment) Kind() string   { return "check_environment" }
func (PostHeld) Kind() string           { return "post_held" }
func (CheckEnvironment) isAction()      {}
func (PostHeld) isAction()              {}

// inFlight reports whether a check or a post of the held result runs.
func (h *Held) inFlight() bool { return h != nil && (h.Check != nil || h.Posting != "") }

// holdResult keeps a coder run's valid done until its head passes the
// environment check.
func (d *decision) holdResult(head string, o *AddressOutcome) {
	r := d.s.Run
	h := d.s.Held
	if h == nil || r.Stage == contract.StageImplement {
		h = &Held{Stage: r.Stage, Run: r.clone(), Address: o}
		// Run again, it is an ordinary run of its stage.
		h.Run.EnvironmentCheck, h.Run.EnvironmentFix, h.Run.EnvironmentFixKey = nil, 0, ""
	}
	h.Attempt, h.Head, h.Answered, h.Fix = r.Attempt, head, false, nil
	d.s.Held = h
	if head != r.StartHead {
		// The commit stays unchecked if the result is dropped.
		d.coderHead(head)
	}
	if d.s.Change != nil {
		// Known from now on, so a late feed event for it is no owner push.
		d.s.Change.Head = head
	}
	d.verify()
	d.rule = "TECHNICAL-SPEC §8.5 coder run done: hold its result and check the environment (FR-3 AC4)"
}

// CoderPush is a commit that a coder run left on the item's branch, and the
// attempt its environment check carries.
type CoderPush struct {
	Head    string
	Attempt int
}

// coderPushed takes note of the commit a coder run pushed before it ended
// with no held result. It is known from now on, so a late feed event for it is
// no owner push.
func (d *decision) coderPushed(r *Run, head string) {
	if head == "" || !d.p.Environment || r.Stage != contract.StageImplement && r.Stage != contract.StageAddress {
		return
	}
	d.coderHead(head)
	d.headMoved(HeadMoved{Commit: head})
}

// The one rule for a coder's commits (TECHNICAL-SPEC §8.5): coderHead notes
// each one wherever the core learns of it, checked forgets the one that
// passed, and check, run and gatesChecked send an unchecked head to verifying
// before its gates are read and its review starts. An owner's push (D47) is
// never noted.

// coderHead notes that head is a coder's commit, unless it is the last one
// that passed the environment check.
func (d *decision) coderHead(head string) {
	if !d.p.Environment || d.p.NoPushCheck || head == "" || head == d.s.PassedHead || d.uncheckedAt(head) >= 0 {
		return
	}
	attempt := 1
	if r := d.s.Run; r != nil && r.Stage != contract.StageReview {
		attempt = r.Attempt
	} else if h := d.s.Held; h != nil {
		attempt = h.Attempt
	}
	d.s.Unchecked = append(d.s.Unchecked, CoderPush{Head: head, Attempt: attempt})
}

// checked forgets head, which needs no environment check any more.
func (d *decision) checked(head string) {
	if i := d.uncheckedAt(head); i >= 0 {
		d.s.Unchecked = slices.Delete(d.s.Unchecked, i, i+1)
	}
}

func (d *decision) uncheckedAt(head string) int {
	return slices.IndexFunc(d.s.Unchecked, func(u CoderPush) bool { return u.Head == head })
}

// unchecked reports whether the change's head is a coder's commit that hasn't
// passed the environment check. A head the owner pushed on top of one isn't
// (work plan #640 D3).
func (d *decision) unchecked() bool {
	return d.s.Change != nil && d.uncheckedAt(d.s.Change.Head) >= 0
}

// coderStopped notes that closing the change stops a coder run on it.
func (d *decision) coderStopped() {
	if r := d.s.Run; d.p.Environment && !d.p.NoPushCheck && r.Stage != contract.StageReview && d.s.Change != nil {
		ch := *d.s.Change
		d.s.StoppedOn = &ch
	}
}

// stoppedReopened notes the head of a reopened change as the coder's when it
// isn't the one the stopped run left: the run can have pushed it, and nobody
// read the branch when it stopped (work plan #640 D15).
func (d *decision) stoppedReopened() {
	st, ch := d.s.StoppedOn, d.s.Change
	if st == nil || st.Ref != ch.Ref {
		return
	}
	d.s.StoppedOn = nil
	if ch.Head != st.Head {
		d.coderHead(ch.Head)
	}
}

// diverted reports whether a stage that was to start didn't: the item
// escalated, or its head is checked first. The decision's rule then says why.
func (d *decision) diverted() bool {
	return d.s.State == StateEscalated || d.s.State == StateVerifying
}

// checkPushed sends an unchecked head to verifying before the review of kind: it is
// held with nothing to post. The change exists, so a fix is an address run,
// whichever stage pushed the commit.
func (d *decision) checkPushed(kind contract.ReviewKind, attempt, crashes int) {
	u := d.s.Unchecked[d.uncheckedAt(d.s.Change.Head)]
	d.s.BaseUpdateFrom = nil // its review is the kept one
	d.s.Held = &Held{Stage: contract.StageAddress, Attempt: u.Attempt, Head: u.Head,
		Kept: &GateWait{Kind: kind, Attempt: attempt, Crashes: crashes}}
	d.verify()
	d.rule = "TECHNICAL-SPEC §8.5 a coder's head that passed no environment check: check it before the review (FR-3 AC4)"
}

// verify enters verifying with the held result and starts a check.
func (d *decision) verify() {
	d.s.State = StateVerifying
	d.s.Run, d.s.Merge, d.s.GateWait = nil, nil, nil
	d.checkEnvironment(0)
}

func (d *decision) checkEnvironment(crashes int) {
	h := d.s.Held
	h.Posting = ""
	h.Check = &EnvironmentRun{RunID: d.runID(StageEnvironmentCheck, h.Attempt), Crashes: crashes}
	a := CheckEnvironment{RunID: h.Check.RunID, Stage: h.Stage, Attempt: h.Attempt,
		Approved: slices.Clone(d.s.ApprovedCommits), Passed: d.s.PassedHead}
	a.Change, a.Branch = d.changeOrBranch()
	d.emit(a)
}

// changeOrBranch is the item's change, or the implement branch number while
// it has none.
func (d *decision) changeOrBranch() (string, int) {
	if d.s.Change != nil {
		return d.s.Change.Ref, 0
	}
	return "", d.s.ClosedChanges + 1
}

// headRead records the branch's head as the worker read it.
func (d *decision) headRead(head string) {
	if head == "" {
		return
	}
	d.s.Held.Head = head
	if d.s.Change == nil {
		d.coderHead(head) // the branch has only the held run's work and what came on top
	}
	d.headMoved(HeadMoved{Commit: head})
}

func (d *decision) environmentChecked(e EnvironmentChecked) {
	h := d.s.Held
	if d.s.State != StateVerifying || h == nil || h.Check == nil || h.Check.RunID != e.RunID {
		return
	}
	crashes := h.Check.Crashes
	h.Check = nil
	d.headRead(e.Head)
	if e.Moved != "" && e.Moved != e.Head {
		d.headRead(e.Moved)
		h.Answered = false
		d.checkEnvironment(0)
		d.rule = "TECHNICAL-SPEC §8.5 rule 1: the head moved during the environment check: check the new head"
		return
	}
	switch e.Answer {
	case EnvironmentPassed:
		h.Answered = false
		d.s.PassedHead = e.Head
		d.checked(e.Head)
		if k := h.Kept; k != nil {
			d.s.Held = nil
			d.check(k.Kind, k.Attempt, k.Crashes)
			if d.s.State != StateEscalated {
				d.rule = "TECHNICAL-SPEC §8.5 rule 2: the environment check passed, nothing to post: check the gates for the kept review"
			}
			return
		}
		h.Posting = d.key("post_held")
		p := PostHeld{Key: h.Posting, Stage: h.Stage, RunID: h.Run.RunID, Head: e.Head}
		if h.Run.Address != nil {
			p.Mode = h.Run.Address.Mode
		}
		p.Change, p.Branch = d.changeOrBranch()
		d.emit(p)
		d.rule = "TECHNICAL-SPEC §8.5 rule 2: the environment check passed: post the held result (FR-3 AC4)"
	case EnvironmentFailed:
		h.Answered = true
		d.environmentFailed(FailedCheck{RunID: e.RunID, Head: e.Head, Step: e.Step, ExitCode: e.ExitCode, Reason: e.Reason})
	case EnvironmentUntrusted:
		v := e.Report.Check(d.s.ApprovedCommits)
		if !v.Untrusted {
			d.checkEnvironment(0)
			d.rule = "FR-13 AC6 named commits approved: check the environment"
			return
		}
		h.Answered = true
		d.escalateUntrusted(v, e.Report.Causes, h.Stage, "FR-13 AC5 untrusted head before the environment check")
	case EnvironmentTimedOut:
		h.Answered = true
		d.escalate(Escalation{Reason: ReasonTimeLimit, Stage: h.Stage}, "TECHNICAL-SPEC §8.5 the environment check reached its time limit")
	case EnvironmentNotStarted:
		// Under the hold this start is dropped and the result stays held
		// (heldUnder); a hold that ended meanwhile, an abort or a release
		// gets it.
		d.checkEnvironment(crashes)
		d.rule = "TECHNICAL-SPEC §8.5 a hold came before the environment check started: no answer is counted"
	default:
		if crashes >= MaxCrashReruns {
			h.Answered = true
			d.escalate(Escalation{Reason: ReasonWorkerLost, Stage: h.Stage}, "TECHNICAL-SPEC §8.5 fourth environment check with no answer (D42)")
			return
		}
		d.checkEnvironment(crashes + 1)
		d.rule = "TECHNICAL-SPEC §8.5 the environment check gave no answer: run it again"
	}
}

// environmentFailed applies TECHNICAL-SPEC §8.5 rules 3 and 4.
func (d *decision) environmentFailed(c FailedCheck) {
	h := d.s.Held
	if d.holdState != "" {
		// The check runs again when the hold ends, so nothing is decided on
		// this answer. An abort or a release drops the result (heldUnder).
		d.rule = "TECHNICAL-SPEC §8.5 the environment check failed under a hold: no environment fix"
		return
	}
	fixes := slices.Contains(d.p.EnvironmentFixStages, h.Stage)
	if !fixes || (h.Fix == nil && d.s.EnvironmentFixes >= d.p.maxEnvironmentFixes()) {
		rule := "TECHNICAL-SPEC §8.5 rule 3: the environment check failed and the environment fixes are used up (FR-3 AC6)"
		if !fixes {
			rule = "TECHNICAL-SPEC §8.5 rule 3: the environment check failed and the coder stage's contract is below 1.2"
		}
		d.escalate(Escalation{Reason: ReasonEnvironmentCheckFailed, Stage: h.Stage, Commits: []string{c.Head},
			Attempt: d.s.EnvironmentFixes, EnvironmentCheck: &c, NoEnvironmentFixes: !fixes}, rule)
		return
	}
	pl := plan{stage: h.Stage, check: &c}
	if h.Stage == contract.StageAddress {
		pl.mode = contract.ModeEnvironmentFailed
	}
	d.rule = "TECHNICAL-SPEC §8.5 rule 4: the environment check failed: environment fix by the coder (FR-3 AC5)"
	if f := h.Fix; f != nil {
		h.Fix = nil
		d.run(pl, f.Attempt, f.Crashes)
		return
	}
	d.s.EnvironmentFixes++
	d.run(pl, 1, 0)
	// The record is posted when the run is admitted (RunStage.Status).
	r := d.s.Run
	r.EnvironmentFix, r.EnvironmentFixKey = d.s.EnvironmentFixes, d.key("environment_fix")
	d.actions[len(d.actions)-1] = d.runStageAction(r)
}

// keepFix takes note of an environment fix that a limit stopped. One refused
// before its first start has no record yet, so it isn't counted; any other
// goes on after the next failed check.
func (d *decision) keepFix(admitted bool) {
	r := d.s.Run
	if r == nil || r.EnvironmentCheck == nil || d.s.Held == nil {
		return
	}
	if r.EnvironmentFix > 0 && !admitted {
		d.s.EnvironmentFixes--
		r.EnvironmentFix, r.EnvironmentFixKey = 0, ""
		return
	}
	d.s.Held.Fix = &FixRun{Attempt: r.Attempt, Crashes: r.Crashes}
}

// fixMoved sends an environment fix whose tree isn't at the head its check
// failed on back to verifying: that failure says nothing about the new head.
// Its handler didn't start, so the next failed check goes on with it, under
// the record it has.
func (d *decision) fixMoved(head string) {
	h, r := d.s.Held, d.s.Run
	h.Fix = &FixRun{Attempt: r.Attempt, Crashes: r.Crashes}
	h.Answered = false
	d.headRead(head)
	d.verify()
	d.rule = "TECHNICAL-SPEC §8.5 the head moved before the environment fix started: check the new head"
}

// newFixCount starts the count of environment fixes again, on every owner
// resume that posts a record (TECHNICAL-SPEC §8.5).
func (d *decision) newFixCount() {
	d.s.EnvironmentFixes = 0
	if d.s.Held != nil {
		d.s.Held.Fix = nil
	}
}

func (d *decision) heldPosted(e HeldPosted) {
	h := d.s.Held
	if d.s.State != StateVerifying || h == nil || h.Posting == "" || h.Posting != e.Key {
		return
	}
	h.Posting = ""
	if e.Moved != "" {
		d.headRead(e.Moved)
		d.checkEnvironment(0)
		d.rule = "TECHNICAL-SPEC §8.5 rule 1: the head moved before the post: check the new head"
		return
	}
	d.s.Held = nil
	run := h.Run
	switch {
	case e.Lost:
		d.s.Run = &run
		d.rerunCrashed("TECHNICAL-SPEC §8.5 the held result is lost: the coder run counts as crashed")
	case e.Refused != "":
		d.s.Run = &run
		d.failed("TECHNICAL-SPEC §8.5 the held result can't be posted: failed")
	case h.Stage == contract.StageImplement:
		d.s.Change = &Change{Ref: e.Change, Head: h.Head}
		if e.Head != "" {
			d.s.Change.Head = e.Head
		}
		d.nextStage(false)
	default:
		d.addressPosted(run.Address, h.Address)
	}
}

// heldUnder settles the held result after an event under a hold. It reports
// whether its check or post goes on: a post always does, a check only when
// it already ran (before is its run ID), or when the hold is an abort or a
// release and there is a result to post, whose answer they wait for
// (TECHNICAL-SPEC §8.5).
func (d *decision) heldUnder(hold State, before string) bool {
	h := d.s.Held
	ending := hold == StateAborted || hold == StateReleased
	if d.s.State == StateVerifying && h != nil {
		if h.Posting != "" || h.Check != nil && (ending && h.Kept == nil || h.Check.RunID == before) {
			return true
		}
		h.Check = nil
	}
	if ending {
		d.s.Held = nil
	}
	return false
}

// owed reports whether an abort or a release checks the held result once: it
// has had no answer, and there is something to post on a pass.
func (h *Held) owed() bool { return h != nil && !h.Answered && h.Kept == nil }

// settleHeld starts the one check an abort or a release owes a held result,
// and drops any other held result with nothing in flight.
func (d *decision) settleHeld() {
	h := d.s.Held
	if h == nil || d.s.Running != "" {
		return
	}
	if !h.owed() {
		d.s.Held = nil
		return
	}
	d.s.Running = StateVerifying
	d.checkEnvironment(0)
}

func environmentFixStatus(r *Run) *PostStatus {
	if r.EnvironmentFix == 0 || r.EnvironmentCheck == nil {
		return nil
	}
	c := *r.EnvironmentCheck
	return &PostStatus{Key: r.EnvironmentFixKey, Event: contract.EventEnvironmentFix, Stage: r.Stage,
		Attempt: r.EnvironmentFix, Commits: []string{c.Head}, EnvironmentCheck: &c}
}

// CountEnvironmentFixes is the environment fixes since the last resume, from
// an item's status records in order (TECHNICAL-SPEC §8.5).
func CountEnvironmentFixes(events []contract.StatusEvent) int {
	return countSinceResume(events, contract.EventEnvironmentFix)
}
