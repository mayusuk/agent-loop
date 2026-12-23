package workflows

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/ports/untrusted"
)

// texts records the text the worker writes through the tracker.
type texts struct {
	ports.WorkTracker
	comments []string
	items    []ports.NewItem
}

func (x *texts) Comment(ctx context.Context, ref ports.ItemRef, rec ports.Record, body ports.UntrustedText, key ports.IdemKey) (ports.CommentRef, error) {
	x.comments = append(x.comments, untrusted.Read(body))
	return x.WorkTracker.Comment(ctx, ref, rec, body, key)
}

func (x *texts) CreateItem(ctx context.Context, n ports.NewItem, key ports.IdemKey) (ports.ItemRef, error) {
	x.items = append(x.items, n)
	return x.WorkTracker.CreateItem(ctx, n, key)
}

func statusRecords(t *testing.T, h *harness, item ports.ItemRef) []contract.Record {
	t.Helper()
	recs, err := h.f.Tracker().FindRecords(context.Background(), item, ports.RecordStatus)
	if err != nil {
		t.Fatal(err)
	}
	var out []contract.Record
	for _, r := range recs {
		var c contract.Record
		json.Unmarshal(r.Data, &c)
		out = append(out, c)
	}
	return out
}

// TestFR10AC1_EscalationMentionsTheOwnerOnce: an escalation comment
// mentions the owners, names the reason and IDs, carries the status record
// with the claim number, and a retry posts nothing more.
func TestFR10AC1_EscalationMentionsTheOwnerOnce(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	req := StatusRequest{Item: string(item), Claim: 2, Action: core.PostStatus{Key: "item/p/1#2:escalate:9", Event: contract.EventEscalate,
		Reason: core.ReasonRoundLimit, Stage: contract.StageReview, FindingIDs: []string{"F3"}, CommentIDs: []string{"MC-9"}}}
	for i := 0; i < 2; i++ {
		if _, err := h.a.PostStatus(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	recs := statusRecords(t, h, item)
	if len(recs) != 1 || recs[0].Event != contract.EventEscalate || recs[0].Reason != core.ReasonRoundLimit || recs[0].Claim != 2 ||
		recs[0].Key != req.Action.Key || strings.Join(recs[0].FindingIDs, ",") != "F3" {
		t.Fatalf("records = %+v", recs)
	}
	body := x.comments[0]
	for _, want := range []string{"@owner", "round allowance", "F3", "MC-9", "needs-owner"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment lacks %q: %s", want, body)
		}
	}
	// Other events don't mention the owners.
	h.a.PostStatus(context.Background(), StatusRequest{Item: string(item), Claim: 2, Action: core.PostStatus{Key: "k2", Event: contract.EventResume}})
	if strings.Contains(x.comments[len(x.comments)-1], "@owner") {
		t.Errorf("a resume mentions the owner: %s", x.comments[len(x.comments)-1])
	}
}

func TestSetMarkerIsIdempotent(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	req := MarkerRequest{Item: string(item), Action: core.SetMarker{Key: "item/p/1#1:marker:needs_owner:true:3", Marker: core.MarkerNeedsOwner, On: true}}
	for i := 0; i < 2; i++ {
		if err := h.a.SetMarker(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	it, _ := h.f.Tracker().Item(context.Background(), item)
	n := 0
	for _, m := range it.Markers {
		if m == ports.MarkerNeedsOwner {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("markers = %v", it.Markers)
	}
}

type notes struct{ got []ports.Notification }

func (n *notes) Notify(_ context.Context, x ports.Notification) error {
	n.got = append(n.got, x)
	return nil
}

func TestFR11AC3_NotifyTheOwner(t *testing.T) {
	h := newHarness(t)
	n := &notes{}
	h.a.Notifier = n
	err := h.a.Notify(context.Background(), NotifyRequest{Item: "4", URL: "fake://issues/4", Action: core.Notify{Key: "k", Event: contract.EventEscalate, Reason: core.ReasonTimeLimit}})
	if err != nil || len(n.got) != 1 || n.got[0].Project != "p" || n.got[0].Reason != core.ReasonTimeLimit || !strings.Contains(n.got[0].Message, "time limit") {
		t.Fatalf("notifications = %+v, %v", n.got, err)
	}
}

// TestFR7_CheckMergeAndMerge reads the merge facts, then merges pinned to
// the head as the loop; a retry finds it merged.
func TestFR7_CheckMergeAndMerge(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	ch := h.implemented(item)
	mc, err := h.a.CheckMerge(context.Background(), MergeCheckRequest{Action: core.CheckMerge{Change: string(ch.Ref), Head: string(ch.Head)}})
	if err != nil {
		t.Fatal(err)
	}
	if mc.Head != string(ch.Head) || !mc.ContainsBase || len(mc.Gates) != 1 || mc.Gates[0].State != core.GateMissing {
		t.Fatalf("checked = %+v", mc)
	}
	h.f.SetGate(ch.Head, "ci", ports.GatePass)
	act := core.Merge{Key: "item/p/1#1:merge:8", Change: string(ch.Ref), Pinned: string(ch.Head)}
	for i := 0; i < 2; i++ {
		res, err := h.a.Merge(context.Background(), act)
		if err != nil || res.Outcome != core.MergeMerged {
			t.Fatalf("merge %d = %+v, %v", i, res, err)
		}
	}
	got, _ := h.f.Host().Change(context.Background(), ch.Ref)
	if got.State != ports.ChangeStateMerged || got.MergedBy == nil || got.MergedBy.ID != fake.Loop.ID {
		t.Fatalf("change = %+v", got)
	}
	if tr, err := h.a.TrustCheck(context.Background(), string(ch.Ref)); err != nil || len(tr.Causes) != 0 {
		t.Fatalf("trust = %+v, %v", tr, err)
	}
}

// TestFR6AC11_CheckGatesReadsTheBaseTipOnAFailure: CheckGates passes each
// gate's details, and reads the base tip's gates only when a gate failed
// (TECHNICAL-SPEC §8.4 rule 2).
func TestFR6AC11_CheckGatesReadsTheBaseTipOnAFailure(t *testing.T) {
	h := newHarness(t)
	ch := h.implemented(h.item())
	act := GateCheckRequest{Action: core.CheckGates{Change: string(ch.Ref), Head: string(ch.Head)}}
	h.f.SetGateStatus(ch.Head, "ci", ports.GatePass, "https://ci.example/1")
	gc, err := h.a.CheckGates(context.Background(), act)
	if err != nil {
		t.Fatal(err)
	}
	want := core.Gate{Name: "ci", State: core.GatePass, Conclusion: "success", URL: "https://ci.example/1", BuildSystem: "status:ci"}
	if gc.Head != string(ch.Head) || len(gc.Gates) != 1 || gc.Gates[0] != want || gc.Base != nil {
		t.Fatalf("passing read = %+v", gc)
	}

	h.f.SetGate(ch.Head, "ci", ports.GateFail)
	tip, err := h.a.Git.RemoteHead(context.Background(), h.a.Repo, h.a.Repo.BaseBranch)
	if err != nil {
		t.Fatal(err)
	}
	h.f.SetGate(tip, "ci", ports.GateFail)
	gc, err = h.a.CheckGates(context.Background(), act)
	if err != nil {
		t.Fatal(err)
	}
	if len(gc.Gates) != 1 || gc.Gates[0].State != core.GateFail || len(gc.Base) != 1 || gc.Base[0].State != core.GateFail || gc.Base[0].Name != "ci" {
		t.Fatalf("failed read = %+v", gc)
	}
}

// countConflicts counts the reads of Conflicts, and fails them with err.
type countConflicts struct {
	ports.CodeHost
	n   int
	err error
}

func (c *countConflicts) Conflicts(ctx context.Context, ref ports.ChangeRef, cm ports.Commit) (ports.ConflictState, error) {
	c.n++
	if c.err != nil {
		return "", c.err
	}
	return c.CodeHost.Conflicts(ctx, ref, cm)
}

// TestFR6AC10_CheckGatesReadsTheConflictOnlyWithNoResult: CheckGates asks
// whether the head conflicts with its base only when no gate failed and one
// has no result (TECHNICAL-SPEC §8.4 rule 5).
func TestFR6AC10_CheckGatesReadsTheConflictOnlyWithNoResult(t *testing.T) {
	h := newHarness(t)
	ch := h.implemented(h.item())
	host := &countConflicts{CodeHost: h.a.Host}
	h.a.Host = host
	read := func(head ports.Commit, conflicts bool, reads int) {
		t.Helper()
		host.n = 0
		gc, err := h.a.CheckGates(context.Background(), GateCheckRequest{Action: core.CheckGates{Change: string(ch.Ref), Head: string(head)}})
		if err != nil || gc.Conflicts != conflicts || host.n != reads {
			t.Fatalf("CheckGates = %+v, %v with %d conflict reads, want conflicts %t and %d", gc, err, host.n, conflicts, reads)
		}
	}
	read(ch.Head, false, 1) // missing, no conflict
	if _, err := h.f.PushFiles(fake.Owner, h.a.Repo.BaseBranch, map[string]string{"conformance.txt": "the base's line\n"}); err != nil {
		t.Fatal(err)
	}
	read(ch.Head, true, 1)
	h.f.SetGate(ch.Head, "ci", ports.GatePending)
	read(ch.Head, true, 1)
	read("not-the-head", false, 1) // unknown
	h.f.SetGate(ch.Head, "ci", ports.GatePass)
	read(ch.Head, false, 0)
	h.f.SetGate(ch.Head, "ci", ports.GateFail)
	read(ch.Head, false, 0)

	h.f.SetGate(ch.Head, "ci", ports.GatePending)
	host.err = ports.ErrTransient
	if _, err := h.a.CheckGates(context.Background(), GateCheckRequest{Action: core.CheckGates{Change: string(ch.Ref), Head: string(ch.Head)}}); !errors.Is(err, ports.ErrTransient) {
		t.Fatalf("a failed read: %v, want it returned for Temporal's retry", err)
	}
}

// TestFR6AC11_GateStatusTexts: the gate_fix record's comment says the coder
// is fixing the gates, and a gate escalation says why and how many fixes
// were tried (INTEGRATION-SPEC §6.5).
func TestFR6AC11_GateStatusTexts(t *testing.T) {
	a := &Activities{}
	for _, c := range []struct {
		act  core.PostStatus
		want []string
	}{
		{core.PostStatus{Event: contract.EventGateFix, Attempt: 2, Gates: []string{"test"}},
			[]string{"the coder is fixing it before the review (gate fix 2)", "Gates: test"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonGateFailed, Attempt: 2, Gates: []string{"test"}},
			[]string{"no gate fix left", "Gates: test", "Gate fixes tried: 2.", "remove `needs-owner`"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonBaseGateFailed, Gates: []string{"lint"}},
			[]string{"fails on the base branch too", "Gates: lint"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonGateNotStarted, Attempt: 2, Gates: []string{"test"}, Links: []string{"https://ci.example/7"}, RerunStops: []core.RerunStop{core.RerunUsedUp}},
			[]string{"never got a runner", "Gates: test", "https://ci.example/7", "Reruns done: 2.", "reruns for this head are used up", "coder didn't run"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonGateNotStarted, Gates: []string{"test"}, RerunStops: []core.RerunStop{core.RerunRefused}},
			[]string{"refused the rerun", "`actions: write` on the loop app"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonGateNotStarted, Attempt: 1, Gates: []string{"test", "lint"},
			RerunStops: []core.RerunStop{core.RerunCancelled, core.RerunDeadline}},
			[]string{"Reruns done: 1.", "run was cancelled", "time limit for the wait was reached"}},
		{core.PostStatus{Event: contract.EventEscalate, Reason: core.ReasonBaseUpdateLimit},
			[]string{"conflicts with its base branch", "merge the base branch into the change before you resume"}},
	} {
		got := a.statusText("42", c.act)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s/%s text lacks %q:\n%s", c.act.Event, c.act.Reason, w, got)
			}
		}
	}
}

// TestFR8_FollowUpIsFiledOnceWithReferencesOnly: one follow-up with the
// profile's markers and a row per finding, no reviewer text, a comment on
// the original item, and a retry files nothing more.
func TestFR8_FollowUpIsFiledOnceWithReferencesOnly(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	h.a.FollowUpType = ports.MarkerTypeBug
	item := h.item()
	ch := h.implemented(item)
	h.f.SetGate(ch.Head, "ci", ports.GatePass)
	h.a.Merge(context.Background(), core.Merge{Key: "m", Change: string(ch.Ref), Pinned: string(ch.Head)})
	act := core.FileFollowUp{Key: "followup:" + string(ch.Ref), Item: string(item), Change: string(ch.Ref),
		Rows: []core.FollowUpRow{{ID: "F5", Score: 3, Status: contract.StatusPartiallyAddressed, Comment: "T9"}}}
	var refs []string
	for i := 0; i < 2; i++ {
		ref, err := h.a.FileFollowUp(context.Background(), FollowUpRequest{Action: act})
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	if refs[0] != refs[1] {
		t.Fatalf("two follow-ups: %v", refs)
	}
	fu, err := h.f.Tracker().Item(context.Background(), ports.ItemRef(refs[0]))
	if err != nil {
		t.Fatal(err)
	}
	has := map[ports.Marker]bool{}
	for _, m := range fu.Markers {
		has[m] = true
	}
	if !has[ports.MarkerTypeBug] || !has[ports.MarkerFollowUp] || has[ports.MarkerReady] {
		t.Fatalf("markers = %v", fu.Markers)
	}
	body := untrusted.Read(x.items[0].Body)
	if !strings.Contains(body, "| F5 | 3 | partially_addressed |") || !strings.Contains(body, string(item)) || !strings.Contains(body, "fake://pulls/"+string(ch.Ref)) {
		t.Fatalf("body = %s", body)
	}
	var cs []string
	for _, c := range x.comments {
		if strings.Contains(c, refs[0]) {
			cs = append(cs, c)
		}
	}
	recs, _ := h.f.Tracker().FindRecords(context.Background(), item, ports.RecordFollowUp)
	if len(cs) == 0 || len(recs) != 1 {
		t.Fatalf("comments %v, followup records on the item %d", cs, len(recs))
	}
}

// TestFR8AC1_FollowUpRowsLinkToTheFinding: a finding with a thread links
// to its comment on the code host, a finding with no thread links to the
// change, and the thread's code-host ID is never written (issue #498, work
// plan D2, D3).
func TestFR8AC1_FollowUpRowsLinkToTheFinding(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	ch := h.implemented(item)
	ctx := context.Background()
	post := ports.ReviewPost{Commit: ch.Head, Record: ports.Record{Type: ports.RecordReview, Data: json.RawMessage(`{}`)},
		Findings: []ports.FindingPost{
			{ID: "F1", Score: 2, Status: "open", Path: "main.go", Line: 1, Record: ports.Record{Type: ports.RecordFinding, Data: json.RawMessage(`{"id":"F1"}`)}},
			{ID: "F2", Score: 1, Status: "open", Record: ports.Record{Type: ports.RecordFinding, Data: json.RawMessage(`{"id":"F2"}`)}},
		}}
	if _, err := h.a.Host.PostReview(ctx, ch.Ref, post, "review:1"); err != nil {
		t.Fatal(err)
	}
	rrs, err := h.a.Host.ReviewRecords(ctx, ch.Ref)
	if err != nil || len(rrs) != 1 || rrs[0].Threads["F1"] == "" {
		t.Fatalf("review records %+v, %v", rrs, err)
	}
	thread := string(rrs[0].Threads["F1"])
	h.f.SetGate(ch.Head, "ci", ports.GatePass)
	h.a.Merge(ctx, core.Merge{Key: "m", Change: string(ch.Ref), Pinned: string(ch.Head)})
	act := core.FileFollowUp{Key: "followup:" + string(ch.Ref), Item: string(item), Change: string(ch.Ref),
		Rows: []core.FollowUpRow{
			{ID: "F1", Score: 2, Status: contract.StatusOpen, Comment: thread},
			{ID: "F2", Score: 1, Status: contract.StatusOpen},
		}}
	if _, err := h.a.FileFollowUp(ctx, FollowUpRequest{Action: act}); err != nil {
		t.Fatal(err)
	}
	body := untrusted.Read(x.items[0].Body)
	changeURL := "fake://pulls/" + string(ch.Ref)
	if want := "| F1 | 2 | open | " + changeURL + "#thread-" + thread + " |"; !strings.Contains(body, want) {
		t.Errorf("F1's row doesn't link to its thread's comment, want %q:\n%s", want, body)
	}
	if want := "| F2 | 1 | open | " + changeURL + " |"; !strings.Contains(body, want) {
		t.Errorf("F2 has no thread, so its row links to the change, want %q:\n%s", want, body)
	}
	if strings.Contains(body, "(thread") {
		t.Errorf("the body names a thread ID:\n%s", body)
	}
}

// reviewRecordsHost changes what ReviewRecords returns: err fails the call,
// and noLinks drops every finding's link while keeping its thread.
type reviewRecordsHost struct {
	ports.CodeHost
	err     error
	noLinks bool
}

func (x *reviewRecordsHost) ReviewRecords(ctx context.Context, ref ports.ChangeRef) ([]ports.ReviewRecord, error) {
	if x.err != nil {
		return nil, x.err
	}
	rrs, err := x.CodeHost.ReviewRecords(ctx, ref)
	if x.noLinks {
		for i := range rrs {
			rrs[i].Links = nil
		}
	}
	return rrs, err
}

// followUpOnThreadedFinding posts a review with F1 on a line, so it has a
// thread, merges the change, and returns the follow-up action for F1 with
// its thread ref.
func followUpOnThreadedFinding(t *testing.T, h *harness, item ports.ItemRef) (ports.Change, core.FileFollowUp) {
	t.Helper()
	ctx := context.Background()
	ch := h.implemented(item)
	post := ports.ReviewPost{Commit: ch.Head, Record: ports.Record{Type: ports.RecordReview, Data: json.RawMessage(`{}`)},
		Findings: []ports.FindingPost{{ID: "F1", Score: 2, Status: "open", Path: "main.go", Line: 1,
			Record: ports.Record{Type: ports.RecordFinding, Data: json.RawMessage(`{"id":"F1"}`)}}}}
	if _, err := h.a.Host.PostReview(ctx, ch.Ref, post, "review:1"); err != nil {
		t.Fatal(err)
	}
	rrs, err := h.a.Host.ReviewRecords(ctx, ch.Ref)
	if err != nil || len(rrs) != 1 || rrs[0].Threads["F1"] == "" {
		t.Fatalf("review records %+v, %v", rrs, err)
	}
	h.f.SetGate(ch.Head, "ci", ports.GatePass)
	h.a.Merge(ctx, core.Merge{Key: "m", Change: string(ch.Ref), Pinned: string(ch.Head)})
	return ch, core.FileFollowUp{Key: "followup:" + string(ch.Ref), Item: string(item), Change: string(ch.Ref),
		Rows: []core.FollowUpRow{{ID: "F1", Score: 2, Status: contract.StatusOpen, Comment: string(rrs[0].Threads["F1"])}}}
}

// TestFR8AC1_FollowUpRowWithNoLinkFromTheHostLinksToTheChange: a finding
// that has a thread but no link from the code host (GitHub returned no
// comment URL) links to the bare change URL, and its thread ref is never
// written (#498 D3, review R1).
func TestFR8AC1_FollowUpRowWithNoLinkFromTheHostLinksToTheChange(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	ch, act := followUpOnThreadedFinding(t, h, item)
	h.a.Host = &reviewRecordsHost{CodeHost: h.a.Host, noLinks: true}
	if _, err := h.a.FileFollowUp(context.Background(), FollowUpRequest{Action: act}); err != nil {
		t.Fatal(err)
	}
	body := untrusted.Read(x.items[0].Body)
	if want := "| F1 | 2 | open | fake://pulls/" + string(ch.Ref) + " |"; !strings.Contains(body, want) {
		t.Errorf("want the row %q:\n%s", want, body)
	}
	if thread := act.Rows[0].Comment; strings.Contains(body, thread) || strings.Contains(body, "(thread") {
		t.Errorf("the body names the thread %s:\n%s", thread, body)
	}
}

// TestFR8AC3_FollowUpNotFiledWhenReviewRecordsFails: when reading the
// finding links fails, FileFollowUp returns the error and files nothing,
// and the retry files exactly one follow-up (review R2).
func TestFR8AC3_FollowUpNotFiledWhenReviewRecordsFails(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	_, act := followUpOnThreadedFinding(t, h, item)
	failing := &reviewRecordsHost{CodeHost: h.a.Host, err: ports.ErrTransient}
	h.a.Host = failing
	ctx := context.Background()
	if _, err := h.a.FileFollowUp(ctx, FollowUpRequest{Action: act}); !errors.Is(err, ports.ErrTransient) {
		t.Fatalf("FileFollowUp with ReviewRecords failing: %v, want %v", err, ports.ErrTransient)
	}
	if len(x.items) != 0 {
		t.Fatalf("filed %d follow-ups while ReviewRecords failed", len(x.items))
	}
	if recs, _ := h.f.Tracker().FindRecords(ctx, item, ports.RecordFollowUp); len(recs) != 0 {
		t.Fatalf("%d follow-up records on the item while ReviewRecords failed", len(recs))
	}
	failing.err = nil
	var refs []string
	for i := 0; i < 2; i++ {
		ref, err := h.a.FileFollowUp(ctx, FollowUpRequest{Action: act})
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	if refs[0] != refs[1] {
		t.Fatalf("two follow-ups: %v", refs)
	}
	if recs, _ := h.f.Tracker().FindRecords(ctx, item, ports.RecordFollowUp); len(recs) != 1 {
		t.Fatalf("%d follow-up records on the item, want 1", len(recs))
	}
}

func TestFR13AC6_ApproveCommitsWritesTheRecord(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	act := core.ApproveCommits{Key: "item/p/1#1:approve:4", Commits: []string{strings.Repeat("a", 40)}}
	if err := h.a.ApproveCommits(context.Background(), ApproveRequest{Item: string(item), Claim: 1, Action: act}); err != nil {
		t.Fatal(err)
	}
	recs, err := h.f.Tracker().FindRecords(context.Background(), item, ports.RecordApprovedCommits)
	if err != nil || len(recs) != 1 {
		t.Fatalf("records = %v, %v", recs, err)
	}
	var c contract.Record
	json.Unmarshal(recs[0].Data, &c)
	if c.Claim != 1 || len(c.Commits) != 1 {
		t.Fatalf("record = %+v", c)
	}
}

func TestRunStageRefusesStagesWithoutAHandler(t *testing.T) {
	h := newHarness(t)
	for _, rs := range []core.RunStage{
		{RunID: "r1", Stage: contract.StageMint},
		{RunID: "r2", Stage: contract.StageReview, Change: "1"},
		{RunID: "r3", Stage: contract.StageAddress},
	} {
		if _, err := h.a.RunStage(context.Background(), h.req("1", rs)); err == nil {
			t.Errorf("%s: no error", rs.Stage)
		}
	}
	if len(h.runs) != 0 {
		t.Fatal("a handler ran")
	}
}

// TestFR10AC1_UntrustedEscalationNamesEachTrustCause (TECHNICAL-SPEC §8.3,
// work plan #401 D1, D3): for each trust cause, the escalation comment says
// what failed and what the owner does, and the status record carries the
// cause.
func TestFR10AC1_UntrustedEscalationNamesEachTrustCause(t *testing.T) {
	for _, tc := range []struct {
		cause, reason string
		want          []string
	}{
		{core.CauseFork, core.ReasonForkChange, []string{"comes from a fork", "never trusts or approves", "resuming doesn't approve them", "Take the change over by hand, abort the item or close it"}},
		{core.CauseBranchOutsidePrefix, core.ReasonBranchOutsidePrefix, []string{"isn't under the loop's branch prefix", "Push the branch to the item's loop branch (`<branch_prefix><item-key>`) instead", "resume to approve"}},
		{core.CauseRulesetMissing, core.ReasonUntrustedCommit, []string{"missing or not active", "`agent-loop init`", "`agent-loop project validate`", "resume to approve"}},
		{core.CauseRulesetChanged, core.ReasonUntrustedCommit, []string{"ruleset changed", "bypass list can't be verified", "`agent-loop project validate --owner-login`", "resume to approve"}},
		{core.CauseAdminNotOwner, core.ReasonUntrustedCommit, []string{"admin isn't an owner account", "Remove their admin permission", "resume to approve"}},
		{core.CausePushedBeforeRuleset, core.ReasonUntrustedCommit, []string{"pushed before the loop-branch ruleset was in force", "resume to approve"}},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			h := newHarness(t)
			x := &texts{WorkTracker: h.a.Tracker}
			h.a.Tracker = x
			item := h.item()
			req := StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{Key: "item/p/1#1:escalate:3", Event: contract.EventEscalate,
				Reason: tc.reason, Stage: core.StageMerge, Commits: []string{"c1"}, TrustCauses: []string{tc.cause}}}
			if _, err := h.a.PostStatus(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			recs := statusRecords(t, h, item)
			if len(recs) != 1 || strings.Join(recs[0].TrustCauses, ",") != tc.cause || recs[0].Reason != tc.reason {
				t.Fatalf("records = %+v", recs)
			}
			body := x.comments[0]
			for _, want := range append([]string{"Trust checks that failed:", "- `" + tc.cause + "`: ", "Commits: c1"}, tc.want...) {
				if !strings.Contains(body, want) {
					t.Errorf("comment lacks %q:\n%s", want, body)
				}
			}
		})
	}
	// An escalation with no trust causes has no such list or field.
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	h.a.PostStatus(context.Background(), StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{Key: "k", Event: contract.EventEscalate, Reason: core.ReasonRoundLimit}})
	if recs := statusRecords(t, h, item); len(recs) != 1 || recs[0].TrustCauses != nil || strings.Contains(x.comments[0], "Trust checks") {
		t.Fatalf("records = %+v, comment = %s", recs, x.comments[0])
	}
}

// TestFR10AC1_UntrustedEscalationListsCausesInReportOrder (work plan #401
// D1, D2, D3): a report with several causes gives one line per cause, in
// the report's order, and the record keeps that order.
func TestFR10AC1_UntrustedEscalationListsCausesInReportOrder(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	causes := []string{core.CauseRulesetChanged, core.CausePushedBeforeRuleset}
	req := StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{Key: "item/p/1#1:escalate:3", Event: contract.EventEscalate,
		Reason: core.ReasonUntrustedCommit, Stage: core.StageMerge, Commits: []string{"c1"}, TrustCauses: causes}}
	if _, err := h.a.PostStatus(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	recs := statusRecords(t, h, item)
	if len(recs) != 1 || strings.Join(recs[0].TrustCauses, ",") != strings.Join(causes, ",") {
		t.Fatalf("records = %+v", recs)
	}
	want := "Trust checks that failed:\n- `ruleset_changed`: " + trustCauseText[core.CauseRulesetChanged] + ".\n- `pushed_before_ruleset`: " + trustCauseText[core.CausePushedBeforeRuleset] + ".\n\nCommits: c1"
	if !strings.Contains(x.comments[0], want) {
		t.Fatalf("comment lacks %q:\n%s", want, x.comments[0])
	}
}

// TestFR10AC1_UntrustedEscalationCauseWithoutText (work plan #401 D3): a
// cause with no text in trustCauseText gets only its code, with no ": "
// and no stray ".".
func TestFR10AC1_UntrustedEscalationCauseWithoutText(t *testing.T) {
	h := newHarness(t)
	x := &texts{WorkTracker: h.a.Tracker}
	h.a.Tracker = x
	item := h.item()
	req := StatusRequest{Item: string(item), Claim: 1, Action: core.PostStatus{Key: "item/p/1#1:escalate:3", Event: contract.EventEscalate,
		Reason: core.ReasonUntrustedCommit, Stage: core.StageMerge, Commits: []string{"c1"}, TrustCauses: []string{"new_cause"}}}
	if _, err := h.a.PostStatus(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if want := "Trust checks that failed:\n- `new_cause`\n\nCommits: c1"; !strings.Contains(x.comments[0], want) {
		t.Fatalf("comment lacks %q:\n%s", want, x.comments[0])
	}
}

// failRerun answers every RerunGate with err.
type failRerun struct {
	ports.CodeHost
	err error
}

func (f failRerun) RerunGate(context.Context, ports.ChangeRef, string, ports.IdemKey) error {
	return f.err
}

// TestFR6AC11_RerunGateActivity: a refusal is an answer the core escalates;
// a passing trouble is an error Temporal retries (TECHNICAL-SPEC §8.4 rule
// 4a).
func TestFR6AC11_RerunGateActivity(t *testing.T) {
	h := newHarness(t)
	act := core.RerunGate{Key: "k", Change: "57", Head: "h1", Gate: "ci", Ref: "7", URL: "https://ci.example/7"}
	for _, c := range []struct {
		err     error
		refused bool
		retry   bool
	}{
		{nil, false, false},
		{ports.ErrPermission, true, false}, {ports.ErrNotFound, true, false}, {ports.ErrConflict, true, false},
		{ports.ErrTransient, false, true}, {ports.RateLimited(time.Now(), errors.New("limited")), false, true},
	} {
		h.a.Host = failRerun{err: c.err}
		got, err := h.a.RerunGate(context.Background(), act)
		if c.retry {
			if !errors.Is(err, c.err) {
				t.Errorf("%v: %+v, %v, want the error back", c.err, got, err)
			}
			continue
		}
		if err != nil || got.Refused != c.refused || got.Head != "h1" || got.Gate != "ci" || got.Ref != "7" || got.URL != act.URL || got.Time.IsZero() {
			t.Errorf("%v: %+v, %v", c.err, got, err)
		}
	}
}

// movedHost fails RerunGate as for a job of an older head.
type movedHost struct {
	failRerun
	head string
	err  error
}

func (m movedHost) Change(context.Context, ports.ChangeRef) (ports.Change, error) {
	return ports.Change{Head: ports.Commit(m.head)}, m.err
}

// TestFR6AC11_RerunGateActivityReportsAMovedHead: the core gets the head to
// follow; when it can't be read, the activity is tried again.
func TestFR6AC11_RerunGateActivityReportsAMovedHead(t *testing.T) {
	h := newHarness(t)
	h.a.Host = movedHost{failRerun: failRerun{err: ports.ErrHeadMoved}, head: "h2"}
	got, err := h.a.RerunGate(context.Background(), core.RerunGate{Change: "57", Head: "h1", Gate: "ci", Ref: "7"})
	if err != nil || got.Moved != "h2" || got.Refused || got.Head != "h1" {
		t.Errorf("%+v, %v, want moved to h2", got, err)
	}
	h.a.Host = movedHost{failRerun: failRerun{err: ports.ErrHeadMoved}, err: ports.ErrTransient}
	if _, err := h.a.RerunGate(context.Background(), core.RerunGate{Change: "57", Head: "h1"}); !errors.Is(err, ports.ErrTransient) {
		t.Errorf("%v, want a retry", err)
	}
}

// headsHost and headsGit show the pull request's head and the tip of its
// branch as they can differ for a moment after a push.
type headsHost struct {
	ports.CodeHost
	first ports.Commit // the first read's head, when set
	pr    ports.Commit
	fork  bool
	err   error
	reads int
}

func (h *headsHost) Change(ctx context.Context, ref ports.ChangeRef) (ports.Change, error) {
	ch, err := h.CodeHost.Change(ctx, ref)
	if err != nil {
		return ch, err
	}
	h.reads++
	if h.reads == 1 && h.first != "" {
		ch.Head = h.first
		return ch, nil
	}
	ch.Head, ch.Fork = h.pr, h.fork
	return ch, h.err
}

type headsGit struct {
	GitOps
	base string
	tip  ports.Commit
	err  error
}

func (g headsGit) RemoteHead(ctx context.Context, repo ports.RepoRef, branch string) (ports.Commit, error) {
	if branch == g.base {
		return g.GitOps.RemoteHead(ctx, repo, branch)
	}
	return g.tip, g.err
}

// TestFR6AC11_AMovedHeadIsNeverAnOlderOne: after a failed or never-started
// gate the change's head is read again, and when the pull request shows
// another one, the branch tip decides: the pull request can still show the
// head before a push (TECHNICAL-SPEC §8.4 "A moved head", review #599 R7).
func TestFR6AC11_AMovedHeadIsNeverAnOlderOne(t *testing.T) {
	for _, c := range []struct {
		name  string
		pr    ports.Commit // "" is the head that was checked
		tip   ports.Commit // "" is the head that was checked
		fork  bool
		prErr error
		git   error
		want  string
		err   error
	}{
		{name: "not moved"},
		{name: "the pull request is late", pr: "older"},
		{name: "moved", pr: "newer", tip: "newer", want: "newer"},
		{name: "late and moved", pr: "older", tip: "newer", want: "newer"},
		{name: "branch gone", pr: "newer", git: ports.ErrNotFound, want: "newer"},
		{name: "fork", pr: "newer", fork: true, want: "newer"},
		{name: "pull request read fails", prErr: ports.ErrTransient, err: ports.ErrTransient},
		{name: "tip read fails", pr: "newer", git: ports.ErrTransient, err: ports.ErrTransient},
	} {
		for _, state := range []ports.GateState{ports.GateFail, ports.GateNotStarted} {
			t.Run(c.name+"/"+string(state), func(t *testing.T) {
				h := newHarness(t)
				ch := h.implemented(h.item())
				if err := h.f.SetGate(ch.Head, "ci", state); err != nil {
					t.Fatal(err)
				}
				pr, tip := cmp.Or(c.pr, ch.Head), cmp.Or(c.tip, ch.Head)
				h.a.Host = &headsHost{CodeHost: h.a.Host, pr: pr, fork: c.fork, err: c.prErr}
				h.a.Git = headsGit{GitOps: h.a.Git, base: h.a.Repo.BaseBranch, tip: tip, err: c.git}
				gc, err := h.a.CheckGates(context.Background(), GateCheckRequest{Action: core.CheckGates{Change: string(ch.Ref), Head: string(ch.Head)}})
				if !errors.Is(err, c.err) || gc.Moved != c.want {
					t.Fatalf("CheckGates = %+v, %v, want moved %q, error %v", gc, err, c.want, c.err)
				}
				if c.err == nil && c.want == "" && (len(gc.Gates) != 1 || gc.Gates[0].State != core.GateState(state)) {
					t.Fatalf("gates %+v, want ci %s", gc.Gates, state)
				}
			})
		}
	}
}

// TestFR7_CheckMergeKeepsTheHeadWhenThePullRequestIsLate: the merge check
// follows the same rule, and doesn't read its facts again for an older head.
func TestFR7_CheckMergeKeepsTheHeadWhenThePullRequestIsLate(t *testing.T) {
	h := newHarness(t)
	ch := h.implemented(h.item())
	if err := h.f.SetGate(ch.Head, "ci", ports.GateFail); err != nil {
		t.Fatal(err)
	}
	host := &headsHost{CodeHost: h.a.Host, first: ch.Head, pr: "older"}
	h.a.Host = host
	h.a.Git = headsGit{GitOps: h.a.Git, base: h.a.Repo.BaseBranch, tip: ch.Head}
	mc, err := h.a.CheckMerge(context.Background(), MergeCheckRequest{Action: core.CheckMerge{Change: string(ch.Ref), Head: string(ch.Head)}})
	if err != nil || mc.Head != string(ch.Head) || len(mc.Gates) != 1 || mc.Gates[0].State != core.GateFail || host.reads != 2 {
		t.Fatalf("checked = %+v, %v after %d reads of the change", mc, err, host.reads)
	}
}

// TestFR13AC5_CheckMergePairsTheHeadWithItsOwnTrustReport: a push between
// the reads of the head and of the trust report makes both be read again,
// up to a bound.
func TestFR13AC5_CheckMergePairsTheHeadWithItsOwnTrustReport(t *testing.T) {
	setup := func(t *testing.T) (*harness, *trustHost, func() (core.MergeChecked, error), ports.Change) {
		h := newHarness(t)
		ch := h.implemented(h.item())
		host := &trustHost{CodeHost: h.a.Host}
		h.a.Host = host
		return h, host, func() (core.MergeChecked, error) {
			return h.a.CheckMerge(context.Background(), MergeCheckRequest{Action: core.CheckMerge{Change: string(ch.Ref), Head: string(ch.Head)}})
		}, ch
	}
	t.Run("a push between the reads", func(t *testing.T) {
		h, _, check, ch := setup(t)
		var tip ports.Commit
		h.a.Host = &pushedBeforeTrust{CodeHost: h.a.Host.(*trustHost).CodeHost, push: func() {
			tip = h.pushFiles(fake.Owner, ch.Branch, map[string]string{"x": "y"})
		}}
		if mc, err := check(); err != nil || tip == "" || mc.Head != string(tip) {
			t.Fatalf("checked = %+v, %v; want the facts of %s", mc, err, tip)
		}
	})
	t.Run("a report on another head", func(t *testing.T) {
		_, host, check, ch := setup(t)
		host.reps = []ports.TrustReport{{Head: "other"}, changedRuleset(ch.Head)}
		mc, err := check()
		if err != nil || host.asked != 2 || mc.Head != string(ch.Head) || !slices.Equal(mc.Trust.Commits, []string{string(ch.Head)}) {
			t.Fatalf("checked = %+v, %v after %d checks", mc, err, host.asked)
		}
	})
	t.Run("they never agree", func(t *testing.T) {
		_, host, check, _ := setup(t)
		host.reps = []ports.TrustReport{{Head: "other"}}
		if mc, err := check(); !errors.Is(err, ports.ErrTransient) || host.asked != 3 {
			t.Fatalf("checked = %+v, %v after %d checks; want an error, which Temporal retries", mc, err, host.asked)
		}
	})
}
