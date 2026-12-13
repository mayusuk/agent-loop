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

// Only the owner's own type label on is dropped, and only once, first.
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
