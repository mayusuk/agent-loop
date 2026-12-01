package runners

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SweepInterval is how often a docker worker sweeps (work plan #207 D2).
const SweepInterval = 5 * time.Minute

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

// Sweep removes the containers and networks left by an earlier life of this
// worker: those labelled with this worker's name whose run isn't running
// here now. A worker that crashed mid-run leaves its containers behind,
// holding the run's tree and the proxy (TECHNICAL-SPEC §7.2, NFR-7 AC1, work
// plan #164 D11, #207). It returns how many it removed. Resources of other
// workers, and unlabelled ones, are never touched.
func (d *Docker) Sweep(ctx context.Context) (int, error) {
	if d.Worker == "" {
		return 0, nil
	}
	var errs []error
	removed := 0
	for _, kind := range [][]string{{"ps", "-a"}, {"network", "ls"}} {
		ids, err := d.leftovers(ctx, kind)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(ids) == 0 {
			continue
		}
		rm := []string{"rm", "--force"}
		if kind[0] == "network" {
			rm = []string{"network", "rm"}
		}
		if _, err := d.docker(ctx, nil, append(rm, ids...)...); err != nil {
			errs = append(errs, err)
			continue
		}
		removed += len(ids)
	}
	return removed, errors.Join(errs...)
}

// leftovers lists the IDs of one kind of resource labelled with this
// worker whose run isn't active.
func (d *Docker) leftovers(ctx context.Context, list []string) ([]string, error) {
	args := append(append([]string{}, list...), "--filter", "label="+WorkerLabel+"="+d.Worker,
		"--format", `{{.ID}}	{{.Label "`+RunLabel+`"}}`)
	out, err := d.docker(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		id, run, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if id != "" && !d.isActive(run) {
			ids = append(ids, id)
		}
	}
	return ids, nil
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
