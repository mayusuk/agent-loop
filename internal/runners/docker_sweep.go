package runners

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// SweepInterval is how often a docker worker sweeps (work plan #207 D2).
const SweepInterval = 5 * time.Minute

// SweepCallLimit is how long one docker call of a sweep may take. A daemon
// that never answers then fails that sweep, and the next one still runs
// (work plan #596 D1).
const SweepCallLimit = time.Minute

// sweepCall runs one docker call of a sweep within its time limit.
func (d *Docker) sweepCall(ctx context.Context, args ...string) (string, error) {
	limit := SweepCallLimit
	if d.sweepLimit != nil {
		limit = d.sweepLimit(args)
	}
	return d.dockerWithin(ctx, limit, args...)
}

// track marks a run active until the returned function is called, so a
// sweep never removes a container of a run this runner is running.
func (d *Docker) track(runID string) func() {
	d.mu.Lock()
	if d.active == nil {
		d.active = map[string]int{}
	}
	d.active[runID]++
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.active[runID]--; d.active[runID] <= 0 {
			delete(d.active, runID)
		}
	}
}

func (d *Docker) isActive(runID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active[runID] > 0
}

// Sweep removes the containers and networks left by a process that has
// gone: those labelled with this worker's name and an instance whose lock
// file no process holds, and those of this process's own instance whose run
// isn't running here now. Two workers may share a name (work plan #162 D7),
// so the name alone proves nothing; the instance lock does (work plan #207
// D5). A worker that crashed mid-run leaves its containers behind, holding
// the run's tree and the proxy (TECHNICAL-SPEC §7.2, NFR-7 AC1, work plan
// #164 D11, #207). It returns how many it removed. Resources of other live
// processes, unlabelled ones and ones it can't read are never touched. Each
// docker call has a time limit (SweepCallLimit).
func (d *Docker) Sweep(ctx context.Context) (int, error) {
	if d.Worker == "" {
		return 0, nil
	}
	self, err := d.held()
	if err != nil {
		return 0, err
	}
	var errs []error
	removed := 0
	dead := map[string]*deadLock{} // instance -> held lock
	verdict := map[string]bool{}   // instance -> is dead
	failed := map[string]bool{}    // instance -> a removal failed
	for _, kind := range [][]string{{"ps", "-a"}, {"network", "ls"}} {
		found, err := d.leftovers(ctx, kind, WorkerLabel+"="+d.Worker)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var ids, owners []string
		for _, r := range found {
			if r.instance == self {
				if d.isActive(r.run) {
					continue
				}
			} else {
				v, seen := verdict[r.instance]
				if !seen {
					l, ok := d.lockDead(r.instance)
					verdict[r.instance], v = ok, ok
					if ok {
						dead[r.instance] = l
					}
				}
				if !v {
					continue
				}
			}
			ids, owners = append(ids, r.id), append(owners, r.instance)
		}
		if len(ids) == 0 {
			continue
		}
		rm := []string{"rm", "--force"}
		if kind[0] == "network" {
			rm = []string{"network", "rm"}
		}
		if _, err := d.sweepCall(ctx, append(rm, ids...)...); err != nil {
			errs = append(errs, err)
			for _, o := range owners {
				failed[o] = true
			}
			continue
		}
		removed += len(ids)
	}
	for inst, l := range dead {
		if err := l.release(!failed[inst] && len(errs) == 0); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		// Lock files of gone processes that left no containers (R5).
		if err := d.sweepLockFiles(ctx, self, verdict); err != nil {
			errs = append(errs, err)
		}
	}
	return removed, errors.Join(errs...)
}

// sweepLockFiles deletes every lock file no process holds, other than this
// process's own and those of instances the sweep just looked at. It runs
// only after both listings succeeded and the removals did, so no listed
// resource still names a file it deletes. A file whose instance still has
// a container or network under any worker name is kept: another worker with
// a different name made them, and without the file nothing would ever
// remove them (work plan #227 D1).
func (d *Docker) sweepLockFiles(ctx context.Context, self string, seen map[string]bool) error {
	dir, err := d.stateDir()
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.lock"))
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range files {
		id := strings.TrimSuffix(filepath.Base(p), ".lock")
		if _, ok := seen[id]; ok || id == self {
			continue
		}
		if l, ok := lockFileDead(p); ok {
			has, err := d.instanceHasResources(ctx, id)
			if err != nil {
				errs = append(errs, err)
			}
			// On a listing error keep the file: when in doubt, keep.
			if rerr := l.release(err == nil && !has); rerr != nil {
				errs = append(errs, rerr)
			}
		}
	}
	return errors.Join(errs...)
}

type leftover struct{ id, run, instance string }

// instanceHasResources reports whether any container or network carries the
// instance label id, whatever its worker name. Any line at all counts, even
// a malformed one: when in doubt, keep the lock file (work plan #227 D1).
func (d *Docker) instanceHasResources(ctx context.Context, id string) (bool, error) {
	for _, kind := range [][]string{{"ps", "-a"}, {"network", "ls"}} {
		args := append(append([]string{}, kind...), "--filter", "label="+InstanceLabel+"="+id, "--format", "{{.ID}}")
		out, err := d.sweepCall(ctx, args...)
		if err != nil {
			return true, err
		}
		if strings.TrimSpace(out) != "" {
			return true, nil
		}
	}
	return false, nil
}

// leftovers lists one kind of resource carrying a label. A
// line that isn't "id, run, instance" with all three set is skipped: when
// in doubt, keep it.
func (d *Docker) leftovers(ctx context.Context, list []string, label string) ([]leftover, error) {
	args := append(append([]string{}, list...), "--filter", "label="+label,
		"--format", `{{.ID}}	{{.Label "`+RunLabel+`"}}	{{.Label "`+InstanceLabel+`"}}`)
	out, err := d.sweepCall(ctx, args...)
	if err != nil {
		return nil, err
	}
	var res []leftover
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) != 3 || f[0] == "" || f[1] == "" || f[2] == "" {
			continue
		}
		res = append(res, leftover{f[0], f[1], f[2]})
	}
	return res, nil
}

// SweepEvery sweeps now and then every interval until ctx ends, and calls
// report with each sweep's result when it removed something or failed.
func (d *Docker) SweepEvery(ctx context.Context, interval time.Duration, report func(string)) {
	sweep := func() {
		n, err := d.Sweep(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			report(fmt.Sprintf("sweeping the containers a crashed worker left: %v", err))
		case n > 0:
			report(fmt.Sprintf("removed %d container(s) or network(s) left by an earlier run of this worker", n))
		}
	}
	sweep()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep()
		}
	}
}
