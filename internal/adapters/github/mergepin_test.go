package github_test

import (
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// GitHub's answer to a merge whose pin is no longer the head can be 405
// "Base branch was modified" instead of 409 "Head branch was modified", and
// for a moment after a push the pull request still shows the old head, so
// the pre-check of #385 does not see the move (#434, live C7).
const baseModified = `{"message":"Base branch was modified. Review and try the merge again."}`

// C7 (#434): an old pin refused with 405 while the branch has moved is
// head_moved, and nothing is merged.
func TestC7_Issue434_OldPinRefusedWith405IsHeadMovedWhenThePullLags(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, old := p.open(t, it, "agent/"+string(it))
	must(t, p.driver.SetGate(old, "ci", ports.GatePass))
	p.srv.SetPullLag(true)
	head := p.coderPush(t, it, "agent/"+string(it))
	must(t, p.driver.SetGate(head, "ci", ports.GatePass))
	p.srv.Fail("PUT", `/merge$`, 405, nil, baseModified, 1)
	out, err := p.host.Merge(ctx, ref, old, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeHeadMoved {
		t.Fatalf("old pin under a lagging pull and 405 = %q, %v; want head_moved", out, err)
	}
	p.srv.SetPullLag(false)
	if c, err := p.host.Change(ctx, ref); err != nil || c.State != ports.ChangeStateOpen || c.Head != head {
		t.Fatalf("after a refused merge the change is %+v, %v", c, err)
	}
}

// #434 keeps #385: a pin that is still the head, refused with 405 "Base
// branch was modified", stays not_mergeable (the core checks again from
// the top, §9.7), and the refusal is not retried by the adapter.
func TestC7_Issue434_PinAtTheHeadRefusedWith405StaysNotMergeable(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	must(t, p.driver.SetGate(head, "ci", ports.GatePass))
	p.srv.Fail("PUT", `/merge$`, 405, nil, baseModified, 1)
	out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeNotMergeable {
		t.Fatalf("pin at the head under 405 = %q, %v; want not_mergeable", out, err)
	}
	puts := 0
	for _, rq := range p.srv.Requests() {
		if rq.Method == "PUT" && strings.HasSuffix(rq.Path, "/merge") {
			puts++
		}
	}
	if puts != 1 {
		t.Errorf("%d merge requests, want 1", puts)
	}
	if c, err := p.host.Change(ctx, ref); err != nil || c.State != ports.ChangeStateOpen {
		t.Errorf("change %v, %v: the merge was retried", c.State, err)
	}
}

// #434: the branch read after a 405 failing with a server error is returned
// as an error (the activity retries), not mapped to an outcome.
func TestC7_Issue434_BranchReadFailureAfter405IsAnError(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	p.srv.Fail("PUT", `/merge$`, 405, nil, baseModified, 1)
	p.srv.Fail("GET", `/branches/agent`, 502, nil, `{"message":"Bad Gateway"}`, 0)
	if out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k"); err == nil {
		t.Fatalf("Merge = %q with the branch unreadable; want an error", out)
	}
}

// #434: a 405 whose head branch is gone keeps not_mergeable.
func TestC7_Issue434_DeletedBranchAfter405StaysNotMergeable(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	ref, head := p.open(t, it, "agent/"+string(it))
	p.srv.Fail("PUT", `/merge$`, 405, nil, baseModified, 1)
	p.srv.Fail("GET", `/branches/agent`, 404, nil, `{"message":"Branch not found"}`, 0)
	out, err := p.host.Merge(ctx, ref, head, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeNotMergeable {
		t.Fatalf("Merge = %q, %v; want not_mergeable", out, err)
	}
}

// #434: a head in a fork is read from the pull request again after a 405:
// once it shows the new head an old pin is head_moved, and a pin at the head
// stays not_mergeable (work plan #434 D2).
func TestC7_Issue434_ForkHeadAfter405ReadsThePullAgain(t *testing.T) {
	p := newStub(t, 100)
	it := p.item(t, actorOf(p.owner))
	alice := actorOf(p.human)
	old, err := p.driver.Push(alice, "alice:fix")
	must(t, err)
	ch, err := p.driver.OpenChange(alice, it, "alice:fix")
	must(t, err)
	p.srv.Fail("PUT", `/merge$`, 405, nil, baseModified, 1)
	if out, err := p.host.Merge(ctx, ch, old, ports.MergeMethodSquash, "k"); err != nil || out != ports.MergeNotMergeable {
		t.Fatalf("fork pin at the head under 405 = %q, %v; want not_mergeable", out, err)
	}
	// The first pull read (the pre-check) shows the old head; the read
	// after the refusal shows the push.
	head, err := p.driver.Push(alice, "alice:fix")
	must(t, err)
	n := strings.TrimPrefix(string(ch), "#")
	p.srv.Fail("GET", `/pulls/`+n+`$`, 200, nil, `{"number":`+n+`,"state":"open","head":{"ref":"fix","sha":"`+string(old)+`","repo":{"full_name":"alice/repo"}},"base":{"ref":"main"}}`, 1)
	p.srv.Fail("PUT", `/merge$`, 405, nil, baseModified, 1)
	out, err := p.host.Merge(ctx, ch, old, ports.MergeMethodSquash, "k")
	if err != nil || out != ports.MergeHeadMoved {
		t.Fatalf("fork old pin under 405 = %q, %v; want head_moved (head %s)", out, err, head)
	}
}
