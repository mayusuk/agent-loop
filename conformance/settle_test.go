package conformance

import (
	"errors"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/ports"
)

var (
	ownerA   = ports.Actor{ID: "1", Login: "owner"}
	otherA   = ports.Actor{ID: "2", Login: "other"}
	creation = ports.MarkerChanged{Marker: ports.MarkerTypeFeature, On: true, Actor: ownerA}
	change   = ports.MarkerChanged{Marker: ports.MarkerReady, On: true, Actor: ownerA}
)

// Env.Settle zero means no case waits and none drops an event (R2 on #327).
func TestC4_SettleZeroReadsOnceAndDropsNothing(t *testing.T) {
	reads := 0
	got := settleMarkers(func() []ports.MarkerChanged { reads++; return []ports.MarkerChanged{creation, change} }, 3, ownerA, 0)
	if reads != 1 || len(got) != 2 {
		t.Errorf("reads %d, events %d; want one read and both events kept", reads, len(got))
	}
}

// A creation label that arrives late is dropped and the wait goes on until
// the case's own changes show.
func TestC4_SettleDropsLateCreationLabelAndWaits(t *testing.T) {
	reads := 0
	got := settleMarkers(func() []ports.MarkerChanged {
		reads++
		switch reads {
		case 1:
			return []ports.MarkerChanged{creation}
		case 2:
			return []ports.MarkerChanged{creation, change}
		}
		return []ports.MarkerChanged{creation, change, change, change}
	}, 3, ownerA, time.Millisecond)
	if reads != 3 || len(got) != 3 || got[0] != change {
		t.Errorf("reads %d, got %+v; want 3 reads and the three changes", reads, got)
	}
}

// Only the owner's own type label on is dropped.
func TestC4_SettleKeepsOtherLeadingEvents(t *testing.T) {
	other := creation
	other.Actor = otherA
	got := settleMarkers(func() []ports.MarkerChanged { return []ports.MarkerChanged{other, change, change} }, 3, ownerA, time.Millisecond)
	if len(got) != 3 {
		t.Errorf("an event by another actor was dropped: %+v", got)
	}
}

// The wait is bounded: events that never come end it after settleTries more
// reads, and the caller then fails on the count.
func TestC4_SettleWaitIsBounded(t *testing.T) {
	reads := 0
	got := settleMarkers(func() []ports.MarkerChanged { reads++; return []ports.MarkerChanged{change} }, 3, ownerA, time.Microsecond)
	if reads != settleTries+1 || len(got) != 1 {
		t.Errorf("reads %d, events %d; want %d reads", reads, len(got), settleTries+1)
	}
}

func TestC10_RetriesTransientThenSucceeds(t *testing.T) {
	calls, feeds := 0, 0
	err := retryTransient(time.Microsecond, func() error {
		calls++
		if calls <= 3 {
			return ports.ErrTransient
		}
		return nil
	}, func() { feeds++ })
	if err != nil || calls != 4 || feeds != 3 {
		t.Errorf("err %v, calls %d, feeds %d", err, calls, feeds)
	}
}

func TestC10_PersistentTransientFailsAfterBound(t *testing.T) {
	calls := 0
	err := retryTransient(time.Microsecond, func() error { calls++; return ports.ErrTransient }, func() {})
	if !errors.Is(err, ports.ErrTransient) || calls != settleTries+1 {
		t.Errorf("err %v, calls %d; want ErrTransient after %d calls", err, calls, settleTries+1)
	}
}

func TestC10_OtherErrorsAreNotRetried(t *testing.T) {
	calls := 0
	boom := errors.New("boom")
	err := retryTransient(time.Microsecond, func() error { calls++; return boom }, func() {})
	if err != boom || calls != 1 {
		t.Errorf("err %v, calls %d; want one call", err, calls)
	}
	calls = 0
	err = retryTransient(0, func() error { calls++; return ports.ErrTransient }, func() {})
	if !errors.Is(err, ports.ErrTransient) || calls != 1 {
		t.Errorf("settle zero: err %v, calls %d; want one call", err, calls)
	}
}

// The late creation label can arrive between the case's changes (issue
// #348); it is dropped wherever it sits, and only when the host settles.
func TestC4_SettleDropsCreationLabelArrivingOutOfOrder(t *testing.T) {
	off := change
	off.On = false
	feed := []ports.MarkerChanged{change, creation, off}
	got := settleMarkers(func() []ports.MarkerChanged { return feed }, 2, ownerA, time.Millisecond)
	if len(got) != 2 || got[0] != change || got[1] != off {
		t.Errorf("got %+v, want the two changes without the creation label", got)
	}
	got = settleMarkers(func() []ports.MarkerChanged { return feed }, 3, ownerA, 0)
	if len(got) != 3 {
		t.Errorf("with settle zero got %+v, want all three kept", got)
	}
}

// C17 waits for a commit the host hasn't named yet (issue #348), without
// loosening the assertion, and asks once when the host doesn't settle.
func TestC17_SettleTrustWaitsUntilEveryCommitIsNamed(t *testing.T) {
	first, second := ports.Commit("a"), ports.Commit("b")
	full := ports.TrustReport{Commits: []ports.Commit{first, second}}
	partial := ports.TrustReport{Commits: []ports.Commit{first}}
	asks := 0
	got := settleTrust(time.Millisecond, partial, func() ports.TrustReport { asks++; return full }, []ports.Commit{first, second})
	if asks != 1 || !names(got, []ports.Commit{first, second}) {
		t.Errorf("asks %d, got %+v; want one more ask and both commits", asks, got)
	}
	asks = 0
	got = settleTrust(0, partial, func() ports.TrustReport { asks++; return full }, []ports.Commit{first, second})
	if asks != 0 || names(got, []ports.Commit{first, second}) {
		t.Errorf("settle zero: asks %d, got %+v; want the first report unchanged", asks, got)
	}
	asks = 0
	got = settleTrust(time.Microsecond, partial, func() ports.TrustReport { asks++; return partial }, []ports.Commit{first, second})
	if asks != settleTries || names(got, []ports.Commit{first, second}) {
		t.Errorf("asks %d, got %+v; want a bounded wait that still fails the assertion", asks, got)
	}
}

// C4 waits for the creation label's event before it changes a label, so
// GitHub doesn't deliver the first change twice (issue #348); a host that
// doesn't settle isn't asked.
func TestC4_AwaitCreationLabelWaitsAndIsBounded(t *testing.T) {
	calls := 0
	awaitCreationLabel(func() bool { calls++; return calls == 3 }, time.Microsecond)
	if calls != 3 {
		t.Errorf("seen called %d times, want 3", calls)
	}
	calls = 0
	awaitCreationLabel(func() bool { calls++; return false }, time.Microsecond)
	if calls != settleTries+1 {
		t.Errorf("seen called %d times, want a bound of %d", calls, settleTries+1)
	}
	calls = 0
	awaitCreationLabel(func() bool { calls++; return false }, 0)
	if calls != 0 {
		t.Errorf("settle zero: seen called %d times, want none", calls)
	}
}

// C15 reads the feed again while a head move hasn't shown (issue #572),
// within a bound, and never on a host that doesn't settle.
func TestC15_Issue572_SettleCountIsBounded(t *testing.T) {
	for _, c := range []struct {
		name         string
		settle       time.Duration
		shows, reads int // the read that first counts one (0: none does), and the reads made
	}{
		{"AtOnce", time.Microsecond, 1, 1},
		{"Late", time.Microsecond, 3, 3},
		{"Never", time.Microsecond, 0, settleTries + 1},
		{"SettleZero", 0, 2, 1},
	} {
		reads := 0
		n := settleCount(c.settle, func() int {
			reads++
			if reads == c.shows {
				return 1
			}
			return 0
		})
		want := 0
		if c.shows == c.reads {
			want = 1
		}
		if reads != c.reads || n != want {
			t.Errorf("%s: %d reads, count %d; want %d reads, count %d", c.name, reads, n, c.reads, want)
		}
	}
}
