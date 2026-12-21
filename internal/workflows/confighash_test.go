package workflows

import (
	"testing"
	"time"
)

// TestFR11AC1_ProjectReportsItsRunningConfig: the project's state query
// names the config it runs with, by hash, and when it took it: at the
// start, then at a config signal that changes it. A signal with the same
// config, or one refused, keeps both, and continue-as-new carries them
// (TECHNICAL-SPEC §10, work plan #532 D4).
func TestFR11AC1_ProjectReportsItsRunningConfig(t *testing.T) {
	w := newWF(t)
	start := w.env.Now()
	a := w.cfg
	b := a
	b.Pick.WIP = 3
	bad := b
	bad.Timezone = "Nowhere/Never"
	w.signalAt(10*time.Minute, SignalConfig, ConfigSignal{Config: b})
	w.signalAt(30*time.Minute, SignalConfig, ConfigSignal{Config: b})
	w.signalAt(40*time.Minute, SignalConfig, ConfigSignal{Config: bad})
	type seen struct {
		hash    string
		applied time.Time
	}
	var views []seen
	for _, at := range []time.Duration{time.Minute, 20 * time.Minute, 50 * time.Minute} {
		w.env.RegisterDelayedCallback(func() {
			v := w.projectView(t)
			views = append(views, seen{v.State.ConfigHash, v.State.ConfigApplied})
		}, at)
	}
	in := w.runProjectInput(nil)
	want := []seen{
		{ConfigHash(a), start},
		{ConfigHash(b), start.Add(10 * time.Minute)},
		{ConfigHash(b), start.Add(10 * time.Minute)},
	}
	if len(views) != len(want) {
		t.Fatalf("views %+v", views)
	}
	for i := range want {
		if views[i].hash != want[i].hash || !views[i].applied.Equal(want[i].applied) {
			t.Errorf("view %d: %+v, want %+v", i, views[i], want[i])
		}
	}
	if in.State.ConfigHash != ConfigHash(b) || !in.State.ConfigApplied.Equal(start.Add(10*time.Minute)) {
		t.Errorf("carried %q at %v, want b's hash at the signal", in.State.ConfigHash, in.State.ConfigApplied)
	}
}

// TestFR11AC1_ConfigHashIsTwelveHexDigits: the hash is the first 12 hex
// digits of the SHA-256 of the config's JSON: stable for one config, and
// different for another (TECHNICAL-SPEC §10).
func TestFR11AC1_ConfigHashIsTwelveHexDigits(t *testing.T) {
	a := ProjectConfig{Name: "p", Timezone: "UTC", DailyRuns: 20}
	b := a
	b.DailyRuns = 21
	h := ConfigHash(a)
	if len(h) != 12 || h != ConfigHash(a) || h == ConfigHash(b) {
		t.Fatalf("hashes %q %q %q", h, ConfigHash(a), ConfigHash(b))
	}
	for _, r := range h {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
			t.Fatalf("hash %q isn't lower-case hex", h)
		}
	}
}

// TestFR11AC1_ARunFromCarriedStateKeepsTheAppliedTime: a run started from
// a carried state with its own config's hash (continue-as-new, or a restart
// with the same settings) keeps the carried applied time; one started from
// a state with another config's hash, or none (an older build's state),
// records its own start (work plan #532 D4, review R2).
func TestFR11AC1_ARunFromCarriedStateKeepsTheAppliedTime(t *testing.T) {
	for _, tc := range []struct {
		name string
		hash func(a ProjectConfig) string
		keep bool
	}{
		{"same config", ConfigHash, true},
		{"other config", func(a ProjectConfig) string { a.Pick.WIP++; return ConfigHash(a) }, false},
		{"older state", func(ProjectConfig) string { return "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWF(t)
			start := w.env.Now()
			earlier := start.Add(-2 * time.Hour)
			st := &ProjectState{ConfigHash: tc.hash(w.cfg), ConfigApplied: earlier}
			var mid ProjectState
			w.queryProject(time.Minute, &mid)
			in := w.runProjectInput(st)
			want := start
			if tc.keep {
				want = earlier
			}
			if mid.ConfigHash != ConfigHash(w.cfg) || !mid.ConfigApplied.Equal(want) {
				t.Fatalf("running: config %q applied %v, want %q at %v", mid.ConfigHash, mid.ConfigApplied, ConfigHash(w.cfg), want)
			}
			if in.State.ConfigHash != ConfigHash(w.cfg) || !in.State.ConfigApplied.Equal(want) {
				t.Fatalf("carried: config %q applied %v, want %q at %v", in.State.ConfigHash, in.State.ConfigApplied, ConfigHash(w.cfg), want)
			}
		})
	}
}
