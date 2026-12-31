package releasegate

import (
	"errors"
	"fmt"
	"slices"
	"sort"
)

// Tier4Subs are tier 4's sub-tiers, one Actions job each: the two delivery
// runners, the real mint and several projects (work plan #274 D12, #430 D1,
// #671 D1).
var Tier4Subs = []string{DeliveryLocal, DeliveryDocker, SubMint, SubProjects}

// Tier3Subs are tier 3's runs that `--tiers 3<sub>` can run alone (work plan
// #489 D5). Tier 3 is one Actions job, so Merge never sees them.
var Tier3Subs = []string{SubGateFix}

// Merge combines the results of the per-tier Actions jobs (`release-gate run
// --tiers N`, and `4local`, `4docker`, `4mint` and `4projects` for tier 4) into one result for
// `status --post` (work plan #276 D8). It fails, with nothing to write, on
// no input, a missing tier or tier-4 runner, a tier or runner given twice,
// or results for different commits. A failed tier is merged and shows in
// FirstFailure; the caller must not post it. release is the release kind,
// whose tiers (TiersFor) must all be present (#392); other tiers given are
// merged too.
func Merge(parts []Result, release string) (Result, error) {
	if len(parts) == 0 {
		return Result{}, errors.New("no results to merge")
	}
	kind, err := ReleaseKind(release)
	if err != nil {
		return Result{}, err
	}
	out := Result{Commit: parts[0].Commit, Tools: map[string]string{}, Started: parts[0].Started, Release: kind}
	byTier := map[int]TierResult{}
	runners := map[string]bool{}
	for i, p := range parts {
		if p.Commit == "" || p.Commit != out.Commit {
			return Result{}, fmt.Errorf("result %d is for commit %q, but the first is for %q: every tier must run on one commit", i+1, p.Commit, out.Commit)
		}
		if p.Started.Before(out.Started) {
			out.Started = p.Started
		}
		out.Duration += p.Duration
		out.Dirty = out.Dirty || p.Dirty
		for k, v := range p.Tools {
			if _, ok := out.Tools[k]; !ok {
				out.Tools[k] = v
			}
		}
		for _, t := range p.Tiers {
			if t.N == 4 {
				var subs []string
				for _, s := range p.Subs {
					if slices.Contains(Tier4Subs, s) {
						subs = append(subs, s)
					}
				}
				if len(subs) == 0 {
					subs = Tier4Subs
				}
				for _, s := range subs {
					if runners[s] {
						return Result{}, fmt.Errorf("tier 4 run %q is in two results", s)
					}
					runners[s] = true
				}
				if prev, ok := byTier[4]; ok {
					prev.Tests = append(prev.Tests, t.Tests...)
					prev.add(runRecord{delivery: t.Delivery, projects: t.Projects})
					prev.Retried = append(prev.Retried, t.Retried...)
					prev.Logs = append(prev.Logs, t.Logs...)
					prev.Duration += t.Duration
					if t.Status != Pass {
						prev.Status = Fail
						if prev.Failure == "" {
							prev.Failure = t.Failure
						}
					}
					byTier[4] = prev
					continue
				}
			} else if _, dup := byTier[t.N]; dup {
				return Result{}, fmt.Errorf("tier %d is in two results", t.N)
			}
			byTier[t.N] = t
		}
	}
	var missing []string
	for _, n := range TiersFor(kind) {
		if _, ok := byTier[n]; !ok {
			missing = append(missing, fmt.Sprintf("tier %d", n))
		}
	}
	if _, ok := byTier[4]; ok {
		for _, s := range Tier4Subs {
			if !runners[s] {
				missing = append(missing, "tier 4 "+s+" run")
			}
		}
	}
	if len(missing) > 0 {
		return Result{}, fmt.Errorf("missing from the merge: %v", missing)
	}
	ns := make([]int, 0, len(byTier))
	for n := range byTier {
		ns = append(ns, n)
	}
	sort.Ints(ns)
	for _, n := range ns {
		t := byTier[n]
		out.Tiers = append(out.Tiers, t)
		if t.Status != Pass && out.FirstFailure == "" {
			out.FirstFailure = fmt.Sprintf("tier %d (%s): %s", t.N, t.Name, t.Failure)
		}
	}
	out.Complete = true
	out.Passed = out.FirstFailure == "" && !out.Dirty
	return out, nil
}
