package core

import "github.com/mayusuk/agent-loop/contract"

// nextStage chooses the next stage when an item leaves a wait or is first
// started (FR-10 AC2, TECHNICAL-SPEC §8.2), then starts it through the
// pre-stage checks. A run refused by the daily limit keeps its attempt and
// crash counts when the same stage is chosen again (work plan D12).
func (d *decision) nextStage(roundLimitResume bool) {
	pending := d.s.Run
	d.s.Run = nil
	if d.s.Held != nil {
		// Nothing is held after a round-limit escalation, so this never
		// skips rule 1.
		d.verify()
		d.rule = "TECHNICAL-SPEC §8.2 rule 1a: a held result: check the environment"
		return
	}
	pl, rule := d.chooseNext(roundLimitResume)
	if pl.stage == StageMerge {
		d.enterMerging()
		d.rule = rule
		return
	}
	attempt, crashes := 1, 0
	if pending != nil && pending.Stage == pl.stage {
		attempt, crashes = pending.Attempt, pending.Crashes
	} else if from := d.s.BaseUpdateFrom; pending != nil && from != nil && pl.stage == contract.StageReview {
		// A limit refused the base update's address run: the review it was
		// for is still the kept one (TECHNICAL-SPEC §8.4 rule 5).
		attempt, crashes = from.Kept.Attempt, from.Kept.Crashes
	}
	d.start(pl, attempt, crashes)
	if d.s.State != StateEscalated && d.s.State != StateVerifying {
		d.rule = rule
	}
}

// chooseNext returns the first of the six §8.2 rules that holds.
func (d *decision) chooseNext(roundLimitResume bool) (plan, string) {
	s := &d.s
	switch {
	case roundLimitResume:
		return plan{stage: contract.StageAddress, mode: contract.ModeFindings},
			"TECHNICAL-SPEC §8.2 rule 1: resume after a round-limit escalation with a blocking finding"
	case s.Change == nil:
		return plan{stage: contract.StageImplement}, "TECHNICAL-SPEC §8.2 rule 2: no change"
	case len(s.PendingRulings) > 0:
		// manual_reply, unless a findings run replied too (work plan D5).
		kind := s.NextKind
		if kind == "" {
			kind = contract.KindManualReply
		}
		return plan{stage: contract.StageReview, kind: kind},
			"TECHNICAL-SPEC §8.2 rule 3: manual-comment replies not ruled on"
	case s.LatestReview == nil || s.LatestReview.Commit != s.Change.Head || s.NextKind != "":
		return plan{stage: contract.StageReview, kind: d.reviewKind()},
			"TECHNICAL-SPEC §8.2 rule 4: head not reviewed"
	case len(s.Blocking(d.p)) > 0:
		return plan{stage: contract.StageAddress, mode: contract.ModeFindings},
			"TECHNICAL-SPEC §8.2 rule 5: latest review left a blocking finding"
	case len(s.Addressable(d.p)) > 0 && s.RoundsUsed < s.Allowance(d.p):
		// Findings at or above address_threshold are answered while the
		// allowance lasts (FR-6 AC2, D50); otherwise they merge (rule 6).
		return plan{stage: contract.StageAddress, mode: contract.ModeFindings},
			"TECHNICAL-SPEC §8.2 rule 5: latest review left a finding at or above address_threshold, round allowance left (D50)"
	}
	return plan{stage: StageMerge}, "TECHNICAL-SPEC §8.2 rule 6: merge"
}

// reviewKind is the kind of a review that no address run or base update
// set: owner_push after an owner push since the latest review, otherwise
// round, and always round for the first review (FR-6 AC6, work plan D4,
// D6, D24).
func (d *decision) reviewKind() contract.ReviewKind {
	switch {
	case d.s.NextKind != "":
		return d.s.NextKind
	case d.s.LatestReview != nil && d.s.OwnerPushed:
		return contract.KindOwnerPush
	}
	return contract.KindRound
}
