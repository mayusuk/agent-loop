package releasegate

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// Issue #392: tier 3 is required only for a major release (vX.0.0, X >= 1).

func TestIssue392_TierSelectionPerTag(t *testing.T) {
	for _, tc := range []struct {
		in, kind string
		tiers    []int
	}{
		{"v1.0.0", ReleaseMajor, []int{0, 1, 2, 3, 4}},
		{"v2.0.0", ReleaseMajor, []int{0, 1, 2, 3, 4}},
		{"v1.2.0", ReleaseMinor, []int{0, 1, 2, 4}},
		{"v0.5.0", ReleaseMinor, []int{0, 1, 2, 4}},
		{"v0.0.0", ReleaseMinor, []int{0, 1, 2, 4}},
		{"v1.0.3", ReleaseMinor, []int{0, 1, 2, 4}}, // a patch tag is not gated, but is not major either
		{"major", ReleaseMajor, []int{0, 1, 2, 3, 4}},
		{"minor", ReleaseMinor, []int{0, 1, 2, 4}},
	} {
		kind, err := ReleaseKind(tc.in)
		if err != nil || kind != tc.kind {
			t.Errorf("ReleaseKind(%q) = %q, %v; want %q", tc.in, kind, err, tc.kind)
		}
		if got := TiersFor(kind); !slices.Equal(got, tc.tiers) {
			t.Errorf("TiersFor(%q) = %v, want %v", kind, got, tc.tiers)
		}
	}
	for _, bad := range []string{"", "patch", "1.0.0", "v1.0", "vX.0.0"} {
		if _, err := ReleaseKind(bad); err == nil {
			t.Errorf("ReleaseKind(%q) accepted", bad)
		}
	}
	// A result from before #392 has no kind: it ran every tier.
	if !slices.Equal(TiersFor(""), AllTiers) {
		t.Error("an empty kind must need every tier")
	}
}

func TestIssue392_AMinorRunSkipsTier3AndIsComplete(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Release = ReleaseMinor
	res := r.Execute(context.Background(), nil, "abc", nil)
	var ns []int
	for _, tr := range res.Tiers {
		ns = append(ns, tr.N)
	}
	if !slices.Equal(ns, []int{0, 1, 2, 4}) || !res.Complete || !res.Passed || res.Release != ReleaseMinor {
		t.Fatalf("tiers %v, result %+v", ns, res)
	}
	for _, name := range f.ran {
		if strings.HasPrefix(name, "11.") {
			t.Fatalf("a minor run ran tier 3: %v", f.ran)
		}
	}
	d, err := PostableDescription(res, "abc", []byte("r"))
	if err != nil || !strings.HasPrefix(d, "tiers 0,1,2,4 passed; report sha256:") {
		t.Fatalf("description %q, %v", d, err)
	}
	// --tiers still runs tier 3 by hand, as a partial run.
	f = passing(t)
	r = f.runner()
	r.Release = ReleaseMinor
	if res := r.Execute(context.Background(), []int{3}, "abc", nil); len(res.Tiers) != 1 || res.Tiers[0].N != 3 || res.Complete {
		t.Fatalf("a --tiers 3 run: %+v", res)
	}
}

func TestIssue392_AMajorRunNeedsTier3(t *testing.T) {
	f := passing(t)
	r := f.runner()
	r.Release = ReleaseMajor
	res := r.Execute(context.Background(), nil, "abc", nil)
	if len(res.Tiers) != 5 || !res.Passed {
		t.Fatalf("%+v", res)
	}
	d, err := PostableDescription(res, "abc", []byte("r"))
	if err != nil || !strings.HasPrefix(d, "tiers 0,1,2,3,4 passed;") {
		t.Fatalf("description %q, %v", d, err)
	}
	// A major result without tier 3 is not postable.
	res.Tiers = slices.DeleteFunc(res.Tiers, func(tr TierResult) bool { return tr.N == 3 })
	if _, err := PostableDescription(res, "abc", nil); err == nil || !strings.Contains(err.Error(), "tier 3 did not run") {
		t.Fatalf("posted a major result without tier 3: %v", err)
	}
}

func TestIssue392_TheReleaseCheckRejectsAStatusMissingARequiredTier(t *testing.T) {
	minorDesc := "tiers 0,1,2,4 passed; report sha256:ab"
	for _, tc := range []struct {
		tag, desc string
		ok        bool
	}{
		{"v1.0.0", minorDesc, false},
		{"v1.0.0", "tiers 0,1,2,3,4 passed; report sha256:ab", true},
		{"v1.0.0", "tiers 0-4 passed; report sha256:ab", true},
		{"v1.2.0", minorDesc, true},
		{"v0.5.0", minorDesc, true},
		{"v0.5.0", "tiers 0,1,2 passed; report sha256:ab", false},
		{"v0.5.0", "", false},
		{"v0.5.0", "all good", false},
	} {
		r := fakeStatuses(t, []map[string]any{stDesc("owner", "success", tc.desc)})
		err := CheckTag(context.Background(), r, "owner", tc.tag, "abc", atAbc, changelog)
		if (err == nil) != tc.ok {
			t.Errorf("%s with %q: %v", tc.tag, tc.desc, err)
		}
		if err != nil && tc.tag == "v1.0.0" && !strings.Contains(err.Error(), "lacks tier 3") {
			t.Errorf("%s: the error does not name tier 3: %v", tc.tag, err)
		}
		if err != nil && tc.tag == "v1.0.0" && !strings.Contains(err.Error(), "--release major") {
			t.Errorf("%s: the error does not say how to earn it: %v", tc.tag, err)
		}
	}
	// A waiver still overrides.
	r := fakeStatuses(t, []map[string]any{stDesc("owner", "success", minorDesc)})
	if err := CheckTag(context.Background(), r, "owner", "v1.0.0", "abc", atAbc, "## 1.0.0\n\nrelease-gate-waived: tested by hand\n"); err != nil {
		t.Fatal(err)
	}
}

func TestIssue392_TiersInDescription(t *testing.T) {
	for desc, want := range map[string][]int{
		"tiers 0,1,2,4 passed; report sha256:ab":   {0, 1, 2, 4},
		"tiers 0-4 passed; report sha256:ab":       {0, 1, 2, 3, 4},
		"tiers 0-2,4 passed; report sha256:ab":     {0, 1, 2, 4},
		"tiers 0,1,2,3,4 passed; report sha256:ab": {0, 1, 2, 3, 4},
	} {
		if got, ok := TiersInDescription(desc); !ok || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v, want %v", desc, got, ok, want)
		}
	}
	for _, bad := range []string{"", "tiers passed;", "tiers 4-0 passed;", "tiers 0,1 failed;", "xtiers 0-4 passed;"} {
		if got, ok := TiersInDescription(bad); ok {
			t.Errorf("%q parsed as %v", bad, got)
		}
	}
}

func TestIssue392_MergeChecksTheTiersOfTheReleaseKind(t *testing.T) {
	minor := []Result{part("abc", nil, 0), part("abc", nil, 1), part("abc", nil, 2),
		part("abc", []string{"local"}, 4), part("abc", []string{"docker"}, 4), part("abc", []string{"mint"}, 4), part("abc", []string{"projects"}, 4)}
	res, err := Merge(minor, ReleaseMinor)
	if err != nil || !res.Passed || res.Release != ReleaseMinor {
		t.Fatalf("%v %+v", err, res)
	}
	if d, err := PostableDescription(res, "abc", []byte("r")); err != nil || !strings.HasPrefix(d, "tiers 0,1,2,4 passed;") {
		t.Fatalf("%q %v", d, err)
	}
	if _, err := Merge(minor, ReleaseMajor); err == nil || !strings.Contains(err.Error(), "tier 3") {
		t.Fatalf("a major merge without tier 3: %v", err)
	}
	if _, err := Merge(minor, "v1.0.0"); err == nil {
		t.Fatal("the tag v1.0.0 is major: tier 3 is missing")
	}
	if _, err := Merge(minor, "bogus"); err == nil {
		t.Fatal("a bad kind must fail")
	}
}
