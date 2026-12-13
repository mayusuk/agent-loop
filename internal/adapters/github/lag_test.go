package github_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/ports/untrusted"
)

// GitHub's lists are eventually consistent (work plan #323 D1): an
// idempotent write retried before the list shows the first one must not be
// written twice. The stub hides what was just created from its lists.
const lagWindow = time.Hour

func TestNFR2AC1_CreateItemRetryInsideListLagIsNotDuplicated(t *testing.T) {
	p := newStub(t, 100)
	p.srv.SetListLag(lagWindow)
	since := p.srv.Now()
	k := ports.IdemKey("plan/x:task:t1")
	data, _ := json.Marshal(map[string]any{"type": "task", "plan": "x", "task": "t1", "key": k})
	n := ports.NewItem{Title: untrusted.New("T"), Body: untrusted.New("B"),
		Record: ports.Record{Type: ports.RecordTask, Data: data}, Since: since}
	a, err := p.tracker.CreateItem(ctx, n, k)
	must(t, err)
	// FindItem right after CreateItem sees it though the list does not.
	f, err := p.tracker.FindItem(ctx, ports.RecordTask, k, since)
	must(t, err)
	if f != a {
		t.Errorf("FindItem %s, created %s", f, a)
	}
	b, err := p.tracker.CreateItem(ctx, n, k)
	must(t, err)
	if a != b {
		t.Errorf("CreateItem repeated: %s and %s", a, b)
	}
	// A Since after the creation still means a new item.
	p.srv.Advance(2 * lagWindow)
	n.Since = p.srv.Now()
	c, err := p.tracker.CreateItem(ctx, n, k)
	must(t, err)
	if c == a {
		t.Errorf("an item from before Since was returned")
	}
}

func TestNFR2AC1_CommentRetryInsideListLagIsNotDuplicated(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	p.srv.SetListLag(lagWindow)
	c1, err := p.tracker.Comment(ctx, it, statusRec("k"), untrusted.New("one"), "k")
	must(t, err)
	c2, err := p.tracker.Comment(ctx, it, statusRec("k"), untrusted.New("again"), "k")
	must(t, err)
	if c1 != c2 {
		t.Errorf("Comment repeated: %s and %s", c1, c2)
	}
}

func TestNFR2AC1_OpenChangeRetryInsideListLagIsNotDuplicated(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	branch := "agent/" + string(it) + "-2"
	_, err := p.driver.Push(actorOf(p.coder), branch)
	must(t, err)
	p.srv.SetListLag(lagWindow)
	nc := ports.NewChange{Item: it, Branch: branch, Base: "main", Record: changeRec("k1", nil)}
	a, err := p.host.OpenChange(ctx, nc, ports.IdentityCoder, "k1")
	must(t, err)
	b, err := p.host.OpenChange(ctx, nc, ports.IdentityCoder, "k1")
	must(t, err)
	if a != b {
		t.Errorf("OpenChange repeated: %s and %s", a, b)
	}
}

func TestNFR2AC1_OpenProposalRetryInsideListLagIsNotDuplicated(t *testing.T) {
	p := newStub(t, 100)
	branch := "agent/plan/x"
	_, err := p.driver.Push(actorOf(p.coder), branch)
	must(t, err)
	p.srv.SetListLag(lagWindow)
	nc := ports.NewChange{Branch: branch, Base: "main", Record: ports.Record{Type: ports.RecordProposal, Key: "k2", Data: []byte(`{"plan":"x"}`)}}
	a, err := p.host.OpenChange(ctx, nc, ports.IdentityCoder, "k2")
	must(t, err)
	b, err := p.host.OpenChange(ctx, nc, ports.IdentityCoder, "k2")
	must(t, err)
	if a != b {
		t.Errorf("OpenChange of a proposal repeated: %s and %s", a, b)
	}
	p.srv.Advance(2 * lagWindow)
	var prs []struct{ Number int }
	must(t, p.driver.Call(actorOf(p.owner), "GET", "/pulls?state=all", nil, &prs))
	if len(prs) != 1 {
		t.Errorf("%d pull requests, want 1", len(prs))
	}
}
