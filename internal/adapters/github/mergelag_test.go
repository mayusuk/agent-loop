package github_test

import (
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// GitHub's merge-state reads and links lag its writes (work plan #339):
// these tests reproduce what live tier 2 saw.

const bareNotMergeable = `{"message":"Pull Request is not mergeable"}`

// While GitHub computes mergeability it answers 405 with a bare message
// after a push or a status; Merge asks again (#339 D1).
func TestFR4AC7_MergeRetriesGitHubsBareNotMergeable(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	must(t, p.driver.SetGate(head, "ci", ports.GatePass))
	p.srv.Fail("PUT", `/merge$`, 405, nil, bareNotMergeable, 3)
	out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeMerged {
		t.Fatalf("Merge = %s, %v, want merged", out, err)
	}
}

// A 405 that gives a reason is final at once and GitHub's message is logged
// so the cause shows (#339 D1).
func TestFR4AC7_MergeRefusalWithReasonIsFinalAndLogged(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	p.srv.Fail("PUT", `/merge$`, 405, nil, `{"message":"Repository rule violations found\n\nApproving review required"}`, 1)
	out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeNotMergeable {
		t.Fatalf("Merge = %s, %v, want not_mergeable", out, err)
	}
	if !strings.Contains(p.log.String(), "Approving review required") {
		t.Errorf("GitHub's message isn't in the log: %q", p.log.String())
	}
	// The failure was injected once: a retry would have merged.
	if c, err := p.host.Change(ctx, ref); err != nil || c.State != ports.ChangeStateOpen {
		t.Errorf("change %v, %v: the merge was retried", c.State, err)
	}
}

// A bare 405 that never clears ends as not_mergeable after the wait.
func TestFR4AC7_MergeGivesUpOnPersistentBareNotMergeable(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	p.srv.Fail("PUT", `/merge$`, 405, nil, bareNotMergeable, 1000)
	out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeNotMergeable {
		t.Fatalf("Merge = %s, %v, want not_mergeable", out, err)
	}
}

// The driver's merge asks again too, so a refusal of the coder shows its
// real reason and not the bare message (#339 D1).
func TestFR4AC7_DriverMergeRetriesBareNotMergeable(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	must(t, p.driver.SetGate(head, "ci", ports.GatePass))
	p.srv.Fail("PUT", `/merge$`, 405, nil, bareNotMergeable, 2)
	must(t, p.driver.MergeChange(actorOf(p.owner), ref))
}

// A pull request still shows its old head for a moment after a push, so
// ContainsBase reads the branch (#339 D2).
func TestFR4AC7_ContainsBaseSeesAMergeIntoTheBranchBeforeThePullDoes(t *testing.T) {
	p := newStub(t, 100)
	owner := actorOf(p.owner)
	it := p.item(t, owner)
	ref, _ := p.open(t, it, "agent/"+string(it))
	_, err := p.driver.Push(owner, "main")
	must(t, err)
	p.srv.SetPullLag(true)
	_, err = p.driver.MergeBaseInto(owner, "agent/"+string(it))
	must(t, err)
	if ok, err := p.host.ContainsBase(ctx, ref); err != nil || !ok {
		t.Errorf("ContainsBase = %v, %v after the base was merged into the branch", ok, err)
	}
}

// /commits/{sha}/pulls is empty for seconds after a merge; PlanAt still
// finds the change and its merger (#339 D4).
func TestFR17AC8_PlanAtFindsAMergeBeforeTheCommitLinksToIt(t *testing.T) {
	p := newStub(t, 5)
	p.srv.Fail("GET", `/commits/[^/]+/pulls$`, 200, nil, `[]`, 100)
	ch, head := p.mergeFix(t, "fix", map[string]string{"plans/p/plan.md": "v1"}, ports.MergeMethodSquash)
	v, err := p.host.PlanAt(ctx, "plans/p")
	must(t, err)
	if v.Change != ch || v.MergedBy == nil || v.MergedBy.ID != itoa(p.loop.ID) {
		t.Fatalf("PlanAt = %+v, want change %s merged by the loop (head %s)", v, ch, head)
	}
}

// GitHub counts an approval toward required approving reviews only from an
// account with write access: an app installed with contents: read doesn't
// count (#343). The approval counts once the installation has contents:
// write.
func TestFR4AC7_ReviewerApprovalNeedsContentsWrite(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	must(t, p.driver.SetGate(head, "ci", ports.GatePass))
	must(t, p.driver.RequireApprovals(1))
	read := goodPerms()[ports.IdentityReviewer]
	read["contents"] = "read"
	p.srv.SetInstallPermissions(reviewerApp, read)
	_, err := p.host.PostReview(ctx, ref, ports.ReviewPost{Commit: head, Approve: true, Record: reviewRec("a1", nil)}, "a1")
	must(t, err)
	out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k1")
	if err != nil || out != ports.MergeNotMergeable {
		t.Fatalf("Merge with a contents: read reviewer = %s, %v, want not_mergeable", out, err)
	}
	p.srv.SetInstallPermissions(reviewerApp, goodPerms()[ports.IdentityReviewer])
	out, err = p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k2")
	if err != nil || out != ports.MergeMerged {
		t.Fatalf("Merge with a contents: write reviewer = %s, %v, want merged", out, err)
	}
}
