package conformance

import (
	"errors"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// c1Host is the code-host half of C1.
func c1Host(s *suite, it ports.ItemRef) {
	e := s.env()
	ctx := s.ctx()
	branch := e.BranchPrefix + string(it)
	var head ports.Commit
	s.coderRun(it, func() {
		var err error
		head, err = e.Driver.Push(e.Coder, branch)
		s.must(err)
	})
	_, cur := s.hostFeed("")
	count := func(pred func(ports.ChangeEvent) bool) int {
		evs, next := s.hostFeed(cur)
		cur = next
		n := 0
		for _, ev := range evs {
			if pred(ev) {
				n++
			}
		}
		return n
	}

	k := s.key("open")
	nc := ports.NewChange{Item: it, Branch: branch, Base: e.BaseBranch, Record: rec(ports.RecordChange, k)}
	ch1, err := e.Host.OpenChange(ctx, nc, ports.IdentityCoder, k)
	s.must(err)
	ch2, err := e.Host.OpenChange(ctx, nc, ports.IdentityCoder, k)
	s.must(err)
	if ch1 != ch2 {
		s.t.Errorf("OpenChange repeated: %s and %s", ch1, ch2)
	}
	ch := ch1
	count(func(ports.ChangeEvent) bool { return false })

	k = s.key("label")
	s.must(e.Host.SetLabel(ctx, ch, ports.MarkerAborted, true, k))
	s.must(e.Host.SetLabel(ctx, ch, ports.MarkerAborted, true, k))
	n := 0
	for _, m := range s.getChange(ch).Markers {
		if m == ports.MarkerAborted {
			n++
		}
	}
	if n != 1 {
		s.t.Errorf("SetLabel repeated: the change has the marker %d times", n)
	}

	k = s.key("review")
	post := ports.ReviewPost{Commit: head, Record: rec(ports.RecordReview, k), Findings: []ports.FindingPost{
		{ID: "F1", Score: 3, Status: "open", Path: ChangedFile, Line: 1, Record: rec(ports.RecordFinding, s.key("f1"))},
		// A line outside the diff and a path with no line are file-level
		// threads in the same review (I8, I16, issue #407).
		{ID: "F2", Score: 2, Status: "open", Path: ChangedFile, Line: 9000, Record: rec(ports.RecordFinding, s.key("f2"))},
		{ID: "F3", Score: 1, Status: "open", Path: ChangedFile, Record: rec(ports.RecordFinding, s.key("f3"))},
	}}
	r1, err := e.Host.PostReview(ctx, ch, post, k)
	s.must(err)
	r2, err := e.Host.PostReview(ctx, ch, post, k)
	s.must(err)
	rrs, err := e.Host.ReviewRecords(ctx, ch)
	s.must(err)
	if r1 != r2 || len(rrs) != 1 {
		s.t.Fatalf("PostReview repeated: refs %s, %s; %d review records", r1, r2, len(rrs))
	}
	thread := rrs[0].Threads["F1"]
	if thread == "" {
		s.t.Fatal("the finding with a path has no thread (I8)")
	}
	for _, f := range []ports.FindingID{"F2", "F3"} {
		if rrs[0].Threads[f] == "" {
			s.t.Errorf("file-level finding %s has no thread in the review (I8, I16)", f)
		}
	}

	for _, to := range []ports.ThreadRef{thread, ports.ThreadRef(ch)} { // a thread, and the change (D3)
		k = s.key("reply")
		s.must(e.Host.PostReply(ctx, ch, to, rec(ports.RecordReply, k), ports.UntrustedText{}, k))
		s.must(e.Host.PostReply(ctx, ch, to, rec(ports.RecordReply, k), ports.UntrustedText{}, k))
		if n := s.replies(ch, to, k); n != 1 {
			s.t.Errorf("PostReply to %s repeated: %d coder replies with the key, want 1", to, n)
		}
	}
	count(func(ports.ChangeEvent) bool { return false })

	k = s.key("resolve")
	s.must(e.Host.ResolveFinding(ctx, ch, "F1", k))
	s.must(e.Host.ResolveFinding(ctx, ch, "F1", k))
	if n := count(func(ev ports.ChangeEvent) bool { _, ok := ev.Detail.(ports.ThreadResolved); return ok }); n != 1 {
		s.t.Errorf("ResolveFinding repeated: %d resolve events, want 1", n)
	}

	s.passGates(head)
	k = s.key("merge")
	for i := 0; i < 2; i++ {
		out, err := e.Host.Merge(ctx, ch, head, ports.MergeMethodSquash, k)
		if err != nil || out != ports.MergeMerged {
			s.t.Fatalf("Merge call %d: %v, %v", i+1, out, err)
		}
	}
	if n := count(func(ev ports.ChangeEvent) bool { _, ok := ev.Detail.(ports.Merged); return ok }); n != 1 {
		s.t.Errorf("Merge repeated: %d merge events, want 1", n)
	}
}

// replies counts the coder's records with key k in the thread or change.
func (s *suite) replies(ch ports.ChangeRef, to ports.ThreadRef, k ports.IdemKey) int {
	s.t.Helper()
	recs, err := s.env().Driver.Replies(ch, to)
	s.must(err)
	n := 0
	for _, r := range recs {
		if r.Key == k && r.Author.ID == s.env().Coder.ID {
			n++
		}
	}
	return n
}

func (s *suite) find(mcs []ports.ManualComment, kind ports.ManualCommentKind, author ports.Actor) []ports.ManualComment {
	var out []ports.ManualComment
	for _, mc := range mcs {
		if mc.Kind == kind && mc.Author.ID == author.ID {
			out = append(out, mc)
		}
	}
	return out
}

// one returns the only manual comment of kind by author.
func (s *suite) one(ch ports.ChangeRef, kind ports.ManualCommentKind, author ports.Actor) ports.ManualComment {
	s.t.Helper()
	got := s.find(s.manual(ch), kind, author)
	if len(got) != 1 {
		s.t.Fatalf("got %d manual comments of kind %s by %s, want 1", len(got), kind, author.Login)
	}
	return got[0]
}

func (s *suite) cleared(what string, mc ports.ManualComment, want bool, by ports.ClearedBy) {
	s.t.Helper()
	if mc.Cleared != want || (want && mc.ClearedBy != by) || (!want && mc.ClearedBy != ports.ClearedByNone) {
		s.t.Errorf("%s: cleared=%v by %q, want cleared=%v by %q", what, mc.Cleared, mc.ClearedBy, want, by)
	}
}

// c6: a human resolve clears, an identity's resolve doesn't, unresolve
// blocks again, and dismissal works the same way.
func c6(s *suite) {
	e := s.env()
	it := s.item()
	ch, _ := s.loopChange(it)
	th, err := e.Driver.ReviewComment(e.Human, ch, ChangedFile, 1, "please rename this")
	s.must(err)
	mc := s.one(ch, ports.ManualCommentThread, e.Human)
	s.cleared("new comment", mc, false, "")
	if mc.Thread != th {
		s.t.Errorf("Thread = %s, want %s", mc.Thread, th)
	}
	for _, id := range []ports.Actor{e.Coder, e.Reviewer, e.Loop, e.Bot} {
		// A resolve the code host refuses clears nothing either: GitHub
		// refuses it to an app installed without contents: write, such as
		// the reviewer (#100).
		err := e.Driver.ResolveThread(id, ch, th)
		if errors.Is(err, ports.ErrPermission) {
			s.cleared("resolve refused for "+id.Login, s.one(ch, ports.ManualCommentThread, e.Human), false, "")
			continue
		}
		s.must(err)
		s.cleared("resolved by "+id.Login, s.one(ch, ports.ManualCommentThread, e.Human), false, "")
		s.must(e.Driver.UnresolveThread(id, ch, th))
	}
	s.must(e.Driver.ResolveThread(e.Human, ch, th))
	s.cleared("resolved by a human", s.one(ch, ports.ManualCommentThread, e.Human), true, ports.ClearedByHumanResolved)
	s.must(e.Driver.UnresolveThread(e.Owner, ch, th))
	s.cleared("unresolved", s.one(ch, ports.ManualCommentThread, e.Human), false, "")
	s.must(e.Driver.ResolveThread(e.Owner, ch, th))
	s.must(e.Driver.ReplyInThread(e.Owner, ch, th, "one more thing"))
	s.cleared("comment before the resolve", s.one(ch, ports.ManualCommentThread, e.Human), true, ports.ClearedByHumanResolved)
	s.cleared("comment after the resolve", s.one(ch, ports.ManualCommentThread, e.Owner), false, "")

	// A listed bot's comment is a manual comment too (I7).
	_, err = e.Driver.ReviewComment(e.Bot, ch, ChangedFile, 1, "possible injection")
	s.must(err)
	s.cleared("bot comment", s.one(ch, ports.ManualCommentThread, e.Bot), false, "")

	// GitHub dismisses only approvals and changes-requested reviews (GitHub
	// work plan #15 D11).
	byLoop, err := e.Driver.SubmitReview(e.Human, ch, ReviewChangesRequested, "first review body", nil)
	s.must(err)
	s.must(e.Driver.DismissReview(e.Loop, ch, byLoop))
	byOwner, err := e.Driver.SubmitReview(e.Human, ch, ReviewChangesRequested, "second review body", nil)
	s.must(err)
	s.must(e.Driver.DismissReview(e.Owner, ch, byOwner))
	// A human's non-empty commented review body is a manual comment too, and
	// stays blocking until something clears it (§9.6).
	_, err = e.Driver.SubmitReview(e.Human, ch, ReviewComment, "please explain", nil)
	s.must(err)
	bodies := s.find(s.manual(ch), ports.ManualCommentReviewBody, e.Human)
	if len(bodies) != 3 {
		s.t.Fatalf("got %d review-body manual comments, want 3", len(bodies))
	}
	s.cleared("review dismissed by the loop identity", bodies[0], false, "")
	s.cleared("review dismissed by the owner", bodies[1], true, ports.ClearedByHumanDismissed)
	s.cleared("commented review body", bodies[2], false, "")
}

// c7: Merge with an old pinned commit returns HeadMoved and doesn't merge,
// whatever else would refuse the merge: while the new head's gates have not
// passed, the moved head still wins over not mergeable (#434).
func c7(s *suite) {
	e := s.env()
	it := s.item()
	ch, old := s.loopChange(it)
	s.passGates(old)
	head := s.coderPush(it, ch)
	out, err := e.Host.Merge(s.ctx(), ch, old, ports.MergeMethodSquash, s.key("merge-gates"))
	s.must(err)
	if out != ports.MergeHeadMoved {
		s.t.Fatalf("Merge with an old pin before the new head's gates pass = %s, want head_moved", out)
	}
	s.passGates(head)
	out, err = e.Host.Merge(s.ctx(), ch, old, ports.MergeMethodSquash, s.key("merge"))
	s.must(err)
	if out != ports.MergeHeadMoved {
		s.t.Fatalf("Merge with an old pin = %s, want head_moved", out)
	}
	if c := s.getChange(ch); c.State != ports.ChangeStateOpen || c.Head != head {
		s.t.Fatalf("after a refused merge the change is %s at %s", c.State, c.Head)
	}
	out, err = e.Host.Merge(s.ctx(), ch, head, ports.MergeMethodSquash, s.key("merge"))
	s.must(err)
	if c := s.getChange(ch); out != ports.MergeMerged || c.State != ports.ChangeStateMerged || c.MergedBy == nil || c.MergedBy.ID != e.Loop.ID {
		s.t.Errorf("Merge at the head = %s; change %s merged by %v", out, c.State, c.MergedBy)
	}
}

// c8: ContainsBase is false after the base moves and true after the base is
// merged into the branch.
func c8(s *suite) {
	e := s.env()
	it := s.item()
	ch, _ := s.loopChange(it)
	contains := func() bool {
		ok, err := e.Host.ContainsBase(s.ctx(), ch)
		s.must(err)
		return ok
	}
	if !contains() {
		s.t.Error("a branch made from the base tip doesn't contain it")
	}
	_, err := e.Driver.Push(e.Owner, e.BaseBranch)
	s.must(err)
	if contains() {
		s.t.Error("ContainsBase is true after the base moved")
	}
	s.coderRun(it, func() {
		_, err := e.Driver.MergeBaseInto(e.Coder, s.getChange(ch).Branch)
		s.must(err)
	})
	if !contains() {
		s.t.Error("ContainsBase is false after the base was merged into the branch")
	}
}

// c9: Gates reports Pending, Missing, Pass and Fail for the head commit
// only, and only required gates.
func c9(s *suite) {
	e := s.env()
	it := s.item()
	ch, h1 := s.loopChange(it)
	gate := e.Gates[0]
	state := func(c ports.Commit) ports.GateState {
		s.t.Helper()
		res, err := e.Host.Gates(s.ctx(), ch, c)
		s.must(err)
		if len(res) != len(e.Gates) {
			s.t.Fatalf("Gates returned %d results, want one per required gate (%d): %+v", len(res), len(e.Gates), res)
		}
		for _, r := range res {
			if r.Commit != c {
				s.t.Errorf("gate %s reported for commit %s, asked for %s", r.Name, r.Commit, c)
			}
			if r.Name == gate {
				return r.State
			}
		}
		s.t.Fatalf("required gate %s not reported", gate)
		return ""
	}
	if got := state(h1); got != ports.GateMissing {
		s.t.Errorf("no run: %s, want missing", got)
	}
	s.must(e.Driver.SetGate(h1, "conformance-not-required", ports.GateFail))
	for _, want := range []ports.GateState{ports.GatePending, ports.GateFail, ports.GatePass} {
		s.must(e.Driver.SetGate(h1, gate, want))
		if got := state(h1); got != want {
			s.t.Errorf("gate set to %s, reported %s", want, got)
		}
	}
	h2 := s.coderPush(it, ch)
	if got := state(h2); got != ports.GateMissing {
		s.t.Errorf("new head with a pass only on the old one: %s, want missing", got)
	}
}

// c14: on a base branch that requires one approval, the reviewer's APPROVE
// review lets the loop merge (FR-4 AC7, IQ4).
func c14(s *suite) {
	e := s.env()
	s.requireApprovals(1)
	it := s.item()
	ch, head := s.loopChange(it)
	s.passGates(head)
	out, err := e.Host.Merge(s.ctx(), ch, head, ports.MergeMethodSquash, s.key("merge"))
	s.must(err)
	if out != ports.MergeNotMergeable {
		s.t.Fatalf("Merge with no approval = %s, want not_mergeable", out)
	}
	k := s.key("approve")
	_, err = e.Host.PostReview(s.ctx(), ch, ports.ReviewPost{Commit: head, Approve: true, Record: rec(ports.RecordReview, k)}, k)
	s.must(err)
	out, err = e.Host.Merge(s.ctx(), ch, head, ports.MergeMethodSquash, s.key("merge"))
	s.must(err)
	if out != ports.MergeMerged {
		s.t.Fatalf("Merge after the reviewer's approval = %s, want merged", out)
	}
}

// c16: a human's reply in a reviewer finding thread blocks, also after the
// worker resolves the thread as the loop identity. An empty CHANGES_REQUESTED review blocks,
// has kind EmptyChangesRequested, and only a human's dismissal clears it.
func c16(s *suite) {
	e := s.env()
	ctx := s.ctx()
	it := s.item()
	ch, head := s.loopChange(it)
	k := s.key("review")
	_, err := e.Host.PostReview(ctx, ch, ports.ReviewPost{Commit: head, Record: rec(ports.RecordReview, k), Findings: []ports.FindingPost{
		{ID: "F1", Score: 4, Status: "open", Path: ChangedFile, Line: 1, Record: rec(ports.RecordFinding, s.key("f1"))},
	}}, k)
	s.must(err)
	rrs, err := e.Host.ReviewRecords(ctx, ch)
	s.must(err)
	th := rrs[0].Threads["F1"]
	if len(s.manual(ch)) != 0 {
		s.t.Fatalf("the reviewer's finding is a manual comment: %+v", s.manual(ch))
	}
	s.must(e.Driver.ReplyInThread(e.Human, ch, th, "I disagree"))
	s.cleared("human reply in a finding thread", s.one(ch, ports.ManualCommentThread, e.Human), false, "")
	s.must(e.Host.ResolveFinding(ctx, ch, "F1", s.key("resolve")))
	s.cleared("after the loop identity resolved the thread", s.one(ch, ports.ManualCommentThread, e.Human), false, "")

	_, err = e.Driver.SubmitReview(e.Human, ch, ReviewComment, "", nil)
	s.must(err)
	_, err = e.Driver.SubmitReview(e.Human, ch, ReviewApprove, "", nil)
	s.must(err)
	if got := s.find(s.manual(ch), ports.ManualCommentReviewBody, e.Human); len(got) != 0 {
		s.t.Errorf("empty comment and approval reviews are manual comments: %+v", got)
	}
	r1, err := e.Driver.SubmitReview(e.Human, ch, ReviewChangesRequested, "", nil)
	s.must(err)
	empty := s.find(s.manual(ch), ports.ManualCommentEmptyChangesRequested, e.Human)
	if len(empty) != 1 {
		s.t.Fatalf("got %d empty changes-requested manual comments, want 1", len(empty))
	}
	s.cleared("empty changes requested", empty[0], false, "")
	s.must(e.Driver.DismissReview(e.Loop, ch, r1))
	s.cleared("dismissed by the loop identity", s.one(ch, ports.ManualCommentEmptyChangesRequested, e.Human), false, "")
	r2, err := e.Driver.SubmitReview(e.Owner, ch, ReviewChangesRequested, "", nil)
	s.must(err)
	s.must(e.Driver.DismissReview(e.Human, ch, r2))
	s.cleared("dismissed by a human", s.one(ch, ports.ManualCommentEmptyChangesRequested, e.Owner), true, ports.ClearedByHumanDismissed)
}

// c17: ResolveFinding resolves a finding's thread as the loop identity, not
// the reviewer (owner decision on #100, INTEGRATION-SPEC §6.3, §9.1), so
// the thread's resolve shows the loop as its actor, not the reviewer.
func c18(s *suite) {
	e := s.env()
	ctx := s.ctx()
	it := s.item()
	ch, head := s.loopChange(it)
	k := s.key("review")
	_, err := e.Host.PostReview(ctx, ch, ports.ReviewPost{Commit: head, Record: rec(ports.RecordReview, k), Findings: []ports.FindingPost{
		{ID: "F1", Score: 4, Status: "open", Path: ChangedFile, Line: 1, Record: rec(ports.RecordFinding, s.key("f1"))},
	}}, k)
	s.must(err)
	_, cur := s.hostFeed("")
	s.must(e.Host.ResolveFinding(ctx, ch, "F1", s.key("resolve")))
	evs, _ := s.hostFeed(cur)
	var by []string
	for _, ev := range evs {
		if r, ok := ev.Detail.(ports.ThreadResolved); ok {
			by = append(by, r.Actor.ID)
		}
	}
	if len(by) != 1 || by[0] != e.Loop.ID {
		s.t.Fatalf("ResolveFinding: thread resolved by %v, want once by the loop identity %s", by, e.Loop.ID)
	}
}

// c25: a failing gate reported as a commit status with a link comes back
// with its conclusion, that link, status:<name> as its build system and
// no run ref; Gates with the base tip commit reports the base tip's own
// result (INTEGRATION-SPEC §8.3, §9.7, TECHNICAL-SPEC §8.4).
func c25(s *suite) {
	e := s.env()
	it := s.item()
	ch, head := s.loopChange(it)
	gate := e.Gates[0]
	const link = "https://ci.example.test/builds/25"
	s.must(e.Driver.SetGateStatus(head, gate, ports.GateFail, link))
	find := func(c ports.Commit) ports.GateResult {
		s.t.Helper()
		res, err := e.Host.Gates(s.ctx(), ch, c)
		s.must(err)
		for _, r := range res {
			if r.Name == gate {
				return r
			}
		}
		s.t.Fatalf("required gate %s not reported", gate)
		return ports.GateResult{}
	}
	want := ports.GateResult{Name: gate, State: ports.GateFail, Commit: head,
		Conclusion: "failure", URL: link, BuildSystem: "status:" + gate}
	if got := find(head); got != want {
		s.t.Errorf("failing status: got %+v, want %+v", got, want)
	}

	tip, err := e.Driver.Push(e.Owner, e.BaseBranch) // a new base tip
	s.must(err)
	if got := find(tip); got.Commit != tip || got.State != ports.GateMissing {
		s.t.Errorf("base tip with no result: %+v, want missing on %s", got, tip)
	}
	s.must(e.Driver.SetGateStatus(tip, gate, ports.GatePass, link+"/base"))
	if got := find(tip); got.State != ports.GatePass || got.URL != link+"/base" {
		s.t.Errorf("base tip pass: %+v", got)
	}
	if got := find(head); got.State != ports.GateFail {
		s.t.Errorf("head after a base-tip pass: %+v, want still failing", got)
	}
}

// c26: ReviewRecords links each finding that has a thread to that thread
// on the code host, not to the change and not by its thread ID; a finding
// with no thread has no link (FR-8 AC1, INTEGRATION-SPEC §6.6, #498 D1,
// D4).
func c26(s *suite) {
	e := s.env()
	ctx := s.ctx()
	it := s.item()
	ch, head := s.loopChange(it)
	k := s.key("review")
	_, err := e.Host.PostReview(ctx, ch, ports.ReviewPost{Commit: head, Record: rec(ports.RecordReview, k), Findings: []ports.FindingPost{
		{ID: "F1", Score: 2, Status: "open", Path: ChangedFile, Line: 1, Record: rec(ports.RecordFinding, s.key("f1"))},
		{ID: "F2", Score: 1, Status: "open", Record: rec(ports.RecordFinding, s.key("f2"))},
	}}, k)
	s.must(err)
	rrs, err := e.Host.ReviewRecords(ctx, ch)
	s.must(err)
	if len(rrs) != 1 {
		s.t.Fatalf("%d review records, want 1", len(rrs))
	}
	rr, url := rrs[0], s.getChange(ch).URL
	link := rr.Links["F1"]
	if rr.Threads["F1"] == "" {
		s.t.Fatal("the finding with a path has no thread (I8)")
	}
	if link == "" || link == url || link == string(rr.Threads["F1"]) {
		s.t.Errorf("F1's link %q: want the URL of its thread, not empty, the change's URL (%s) or the thread ID", link, url)
	}
	if l, ok := rr.Links["F2"]; ok {
		s.t.Errorf("F2 has no thread but has the link %q", l)
	}
}

// c27: Conflicts reports No on a change that is only behind its base, No
// after the base is merged in, Yes once the head and the base changed the
// same file differently, and Unknown for a commit that isn't the head
// (TECHNICAL-SPEC §8.4 rule 5, #539).
func c27(s *suite) {
	e := s.env()
	it := s.item()
	ch, h1 := s.loopChange(it)
	read := func(c ports.Commit) ports.ConflictState {
		s.t.Helper()
		st, err := e.Host.Conflicts(s.ctx(), ch, c)
		s.must(err)
		return st
	}
	// A host that works conflicts out after a write answers Unknown, or
	// what held before it, for a moment.
	check := func(when string, c ports.Commit, want ports.ConflictState) {
		s.t.Helper()
		got := read(c)
		for i := 0; got != want && e.Settle > 0 && i < settleTries; i++ {
			time.Sleep(e.Settle)
			got = read(c)
		}
		if got != want {
			s.t.Errorf("%s: Conflicts = %s, want %s", when, got, want)
		}
	}
	check("a new change", h1, ports.ConflictNo)
	_, err := e.Driver.Push(e.Owner, e.BaseBranch)
	s.must(err)
	check("only behind the base", h1, ports.ConflictNo)

	branch := s.getChange(ch).Branch
	var merged, h2 ports.Commit
	s.coderRun(it, func() {
		var err error
		merged, err = e.Driver.MergeBaseInto(e.Coder, branch)
		s.must(err)
	})
	check("the base merged in", merged, ports.ConflictNo)

	file := "conflict-" + string(it) + ".txt"
	s.coderRun(it, func() {
		var err error
		h2, err = e.Driver.PushFiles(e.Coder, branch, map[string]string{file: "the branch's line\n"})
		s.must(err)
	})
	_, err = e.Driver.PushFiles(e.Owner, e.BaseBranch, map[string]string{file: "the base's line\n"})
	s.must(err)
	check("both changed "+file, h2, ports.ConflictYes)
	check("an older commit of the branch", h1, ports.ConflictUnknown)
}

// c28: a gate whose job never started is NotStarted, not Fail, with a link
// and a RerunRef; RerunGate runs it again once however often it is called,
// and the gate then reads Pending. One whose run was cancelled is NotStarted
// with no RerunRef (INTEGRATION-SPEC §8.3, §9.7, #581).
func c28(s *suite) {
	e := s.env()
	if e.Jobs == nil {
		s.t.Log("this code host can't script a job that never gets a runner: not checked here")
		return
	}
	ch, head := s.loopChange(s.item())
	gate := e.Gates[0]
	read := func() ports.GateResult {
		s.t.Helper()
		res, err := e.Host.Gates(s.ctx(), ch, head)
		s.must(err)
		for _, r := range res {
			if r.Name == gate {
				return r
			}
		}
		s.t.Fatalf("required gate %s not reported", gate)
		return ports.GateResult{}
	}
	s.must(e.Jobs.SetGateNotStarted(head, gate, false))
	first := read()
	if first.State != ports.GateNotStarted || first.RerunRef == "" || first.URL == "" || first.Commit != head {
		s.t.Fatalf("a job no runner took: %+v, want not_started with a link and a RerunRef", first)
	}
	for range 2 {
		s.must(e.Host.RerunGate(s.ctx(), ch, first.RerunRef, s.key("rerun")))
	}
	if got := e.Jobs.Reruns(); len(got) != 1 {
		s.t.Errorf("reruns %v, want one for two calls", got)
	}
	if got := read(); got.State != ports.GatePending {
		s.t.Errorf("after the rerun: %+v, want pending", got)
	}
	s.must(e.Jobs.SetGateNotStarted(head, gate, false))
	if got := read(); got.State != ports.GateNotStarted || got.RerunRef == "" || got.RerunRef == first.RerunRef {
		s.t.Errorf("a second job that never started: %+v, want a RerunRef other than %s", got, first.RerunRef)
	}
	s.must(e.Jobs.SetGateNotStarted(head, gate, true))
	if got := read(); got.State != ports.GateNotStarted || got.RerunRef != "" {
		s.t.Errorf("a cancelled run's job: %+v, want not_started with no RerunRef", got)
	}
	s.must(e.Jobs.SetGateNotStarted(head, gate, false))
	old, n := read(), len(e.Jobs.Reruns())
	c, err := e.Host.Change(s.ctx(), ch)
	s.must(err)
	_, err = e.Driver.Push(e.Owner, c.Branch)
	s.must(err)
	if err := e.Host.RerunGate(s.ctx(), ch, old.RerunRef, s.key("rerun")); !errors.Is(err, ports.ErrHeadMoved) || len(e.Jobs.Reruns()) != n {
		s.t.Errorf("a job of an older head: %v, reruns %v, want ErrHeadMoved and none sent", err, e.Jobs.Reruns())
	}
}

// c30: LastChange is the newest change on the item's loop branches in any
// state, with who merged it and when it closed, and nil for an item with
// none (INTEGRATION-SPEC §6.2, #705).
func c30(s *suite) {
	e := s.env()
	last := func(it ports.ItemRef) *ports.Change {
		s.t.Helper()
		c, err := e.Host.LastChange(s.ctx(), it)
		s.must(err)
		return c
	}
	it, other := s.item(), s.item()
	if c := last(it); c != nil {
		s.t.Fatalf("an item with no change: %+v, want nil", c)
	}
	first, _ := s.loopChange(it)
	if c := last(it); c == nil || c.Ref != first || c.State != ports.ChangeStateOpen || !c.ClosedAt.IsZero() {
		s.t.Fatalf("open change: %+v, want %s, open", c, first)
	}
	s.must(e.Driver.CloseChange(e.Owner, first))
	if c := last(it); c == nil || c.Ref != first || c.State != ports.ChangeStateClosed || c.ClosedAt.IsZero() || c.MergedBy != nil {
		s.t.Fatalf("closed change: %+v, want %s, closed with its time", c, first)
	}
	// The item's second change is on the next branch (§3.3).
	branch := e.BranchPrefix + string(it) + "-2"
	var head ports.Commit
	s.coderRun(it, func() {
		var err error
		head, err = e.Driver.Push(e.Coder, branch)
		s.must(err)
	})
	k := s.key("open-2")
	second, err := e.Host.OpenChange(s.ctx(), ports.NewChange{
		Item: it, Branch: branch, Base: e.BaseBranch, Record: rec(ports.RecordChange, k),
	}, ports.IdentityCoder, k)
	s.must(err)
	s.passGates(head)
	if out, err := e.Host.Merge(s.ctx(), second, head, ports.MergeMethodSquash, s.key("merge")); err != nil || out != ports.MergeMerged {
		s.t.Fatalf("Merge: %v, %v", out, err)
	}
	c := last(it)
	if c == nil || c.Ref != second || c.State != ports.ChangeStateMerged || c.MergedAt.IsZero() || c.ClosedAt.IsZero() ||
		c.MergedBy == nil || c.MergedBy.ID != e.Loop.ID || c.Item != it {
		s.t.Fatalf("merged change: %+v, want %s, merged by the loop", c, second)
	}
	if c := last(other); c != nil {
		s.t.Errorf("another item: %+v, want nil", c)
	}
}
