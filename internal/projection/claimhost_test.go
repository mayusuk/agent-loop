package projection

import (
	"context"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestFR14AC1_ClaimHostRaceOneWinner: two workers, each with its own
// connection to one projection file, claim one name at the same moment
// with different capabilities. Exactly one claim wins, and the hosts row
// holds the winner's capabilities (work plan #162 D7, review R8).
func TestFR14AC1_ClaimHostRaceOneWinner(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state", "projection.db")
	for round := 0; round < 20; round++ {
		name := "mac" + string(rune('a'+round))
		dbs := make([]*DB, 2)
		for i := range dbs {
			p, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { p.Close() })
			dbs[i] = p
		}
		caps := [][]string{{"agent", "x"}, {"agent"}}
		won := make([]bool, 2)
		errs := make([]error, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range dbs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				won[i], _, errs[i] = dbs[i].ClaimHost(ctx, Host{Name: name, Capabilities: caps[i], LastSeen: t0}, t0)
			}(i)
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d claim %d: %v", round, i, err)
			}
		}
		if won[0] == won[1] {
			t.Fatalf("round %d: claims won %v, want exactly one winner", round, won)
		}
		winner := 0
		if won[1] {
			winner = 1
		}
		hosts, err := dbs[0].Hosts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hosts {
			if h.Name == name && !reflect.DeepEqual(h.Capabilities, caps[winner]) {
				t.Fatalf("round %d: row caps %v, want the winner's %v", round, h.Capabilities, caps[winner])
			}
		}
	}
}

// TestFR14AC1_ClaimHostConditions: a claim takes a new name, renews a
// name held with the same capabilities (keeping the last check), takes
// over a name whose holder is unhealthy, and refuses a healthy holder
// with other capabilities, reporting it and writing nothing.
func TestFR14AC1_ClaimHostConditions(t *testing.T) {
	p := openTest(t)
	ctx := context.Background()
	claim := func(name string, caps []string, at time.Time) (bool, Host) {
		t.Helper()
		ok, holder, err := p.ClaimHost(ctx, Host{Name: name, Capabilities: caps, LastSeen: at}, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok, holder
	}
	if ok, _ := claim("mac", []string{"agent", "x"}, t0); !ok {
		t.Fatal("new name: claim refused")
	}
	if err := p.UpsertHost(ctx, Host{Name: "mac", Capabilities: []string{"agent", "x"}, LastSeen: t0, LastCheck: "ok"}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := claim("mac", []string{"agent", "x"}, t0.Add(15*time.Second)); !ok {
		t.Fatal("same capabilities: claim refused")
	}
	ok, holder := claim("mac", []string{"agent"}, t0.Add(30*time.Second))
	if ok || !reflect.DeepEqual(holder.Capabilities, []string{"agent", "x"}) {
		t.Fatalf("healthy holder with other caps: ok=%v holder=%+v, want refused naming agent,x", ok, holder)
	}
	hosts, _ := p.Hosts(ctx)
	if len(hosts) != 1 || !hosts[0].LastSeen.Equal(t0.Add(15*time.Second)) || hosts[0].LastCheck != "ok" {
		t.Fatalf("after renew and refusal: %+v, want last seen t0+15s and last check kept", hosts)
	}
	if ok, _ := claim("mac", []string{"agent"}, t0.Add(15*time.Second+HostHealthWindow+time.Second)); !ok {
		t.Fatal("unhealthy holder: claim refused")
	}
	if ok, _, err := p.ClaimHost(ctx, Host{}, t0); ok || err == nil {
		t.Fatal("no name: want an error")
	}
}
