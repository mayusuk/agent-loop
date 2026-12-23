package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// requiredGates returns the profile's gates, or the required checks of the
// base branch's rules and classic protection (§9.7, work plan D12).
func (h *Host) requiredGates(ctx context.Context, base string) ([]string, error) {
	if len(h.gates) > 0 {
		return h.gates, nil
	}
	return h.branchRequiredChecks(ctx, base)
}

// branchRequiredChecks returns the names of the base branch's required
// checks, each once.
func (h *Host) branchRequiredChecks(ctx context.Context, base string) ([]string, error) {
	checks, err := h.baseRequiredChecks(ctx, base)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range checks {
		if !slices.Contains(out, c.name) {
			out = append(out, c.name)
		}
	}
	return out, nil
}

// requiredCheck is a check that a ruleset requires, or classic protection
// (ruleset 0).
type requiredCheck struct {
	name    string
	ruleset int64
}

// baseRequiredChecks returns the required checks of the base branch's
// rules and classic protection. A name can come from more than one.
func (h *Host) baseRequiredChecks(ctx context.Context, base string) ([]requiredCheck, error) {
	var out []requiredCheck
	add := func(name string, ruleset int64) {
		if name != "" {
			out = append(out, requiredCheck{name, ruleset})
		}
	}
	type rule struct {
		Type       string `json:"type"`
		RulesetID  int64  `json:"ruleset_id"`
		Parameters struct {
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	rules, err := List[rule](ctx, h.c, asLoop, h.c.RepoPath("/rules/branches/%s", url.PathEscape(base)), nil)
	if err != nil {
		return nil, err
	}
	for _, r := range rules {
		if r.Type == "required_status_checks" {
			for _, c := range r.Parameters.Checks {
				add(c.Context, r.RulesetID)
			}
		}
	}
	var classic struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	}
	err = h.c.Get(ctx, asLoop, h.c.RepoPath("/branches/%s/protection/required_status_checks", url.PathEscape(base)), nil, &classic)
	switch {
	case errors.Is(err, ports.ErrNotFound): // not protected
	case err != nil:
		return nil, err
	default:
		for _, c := range classic.Contexts {
			add(c, 0)
		}
		for _, c := range classic.Checks {
			add(c.Context, 0)
		}
	}
	return out, nil
}

// Gates reports each required gate's result on commit c, and only on c
// (§9.7, fake D10, work plan D12).
func (h *Host) Gates(ctx context.Context, ref ports.ChangeRef, c ports.Commit) ([]ports.GateResult, error) {
	p, err := h.pull(ctx, ref)
	if err != nil {
		return nil, err
	}
	names, err := h.requiredGates(ctx, p.Base.Ref)
	if err != nil {
		return nil, err
	}
	runs, statuses, err := h.commitChecks(ctx, string(c))
	if err != nil {
		return nil, err
	}
	byRun := map[string]ports.GateResult{}
	latest := map[string]int64{}
	nodes := map[string]string{} // check run ID to node ID
	for _, r := range runs {
		if id, ok := latest[r.Name]; ok && id > r.ID {
			continue
		}
		latest[r.Name] = r.ID
		nodes[strconv.FormatInt(r.ID, 10)] = r.NodeID
		byRun[r.Name] = r.result(c)
	}
	byStatus := map[string]ports.GateResult{}
	for _, s := range statuses {
		byStatus[s.Context] = s.result(c)
	}
	out := make([]ports.GateResult, 0, len(names))
	for _, name := range names {
		g, ok := byRun[name]
		if !ok {
			if g, ok = byStatus[name]; !ok {
				g = ports.GateResult{Name: name, State: ports.GateMissing, Commit: c}
			}
		}
		out = append(out, g)
	}
	for i := range out {
		if out[i].State == ports.GateFail && out[i].BuildSystem == actionsApp {
			if err := h.jobStart(ctx, &out[i], nodes[out[i].RunRef]); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// actionsApp is the slug of the app that makes GitHub Actions' check runs.
const actionsApp = "github-actions"

const jobStartQuery = `query JobStart($id: ID!) {
  node(id: $id) { ... on CheckRun { steps(first: 1) { totalCount } checkSuite { status conclusion } } }
}`

// jobStart corrects a failed GitHub Actions gate whose job never started: a
// job that got a runner always has steps, "Set up job" at least. The check
// suite, which is the workflow run, says why (§9.7):
//   - still going: pending, since GitHub reruns no job of an unfinished run;
//   - cancelled, by a person or a concurrency group: not started, and not to
//     be run again;
//   - anything else, such as a job no runner took: not started.
//
// It needs only checks: read. When GitHub won't say, the gate stays failed.
func (h *Host) jobStart(ctx context.Context, g *ports.GateResult, node string) error {
	if node == "" {
		return nil
	}
	var out struct {
		Node *struct {
			Steps *struct {
				TotalCount int `json:"totalCount"`
			} `json:"steps"`
			CheckSuite struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"checkSuite"`
		} `json:"node"`
	}
	err := h.c.GraphQL(ctx, asLoop, jobStartQuery, map[string]any{"id": node}, &out)
	switch {
	case errors.Is(err, ports.ErrPermission), errors.Is(err, ports.ErrNotFound):
		h.logger().Warn("can't read whether a failed gate's job started; taking it as failed", "gate", g.Name, "job", g.RunRef, "error", err)
		return nil
	case err != nil:
		return err
	case out.Node == nil || out.Node.Steps == nil || out.Node.Steps.TotalCount > 0:
		return nil
	}
	suite := out.Node.CheckSuite
	switch {
	case !equalFold(suite.Status, "completed"):
		g.State = ports.GatePending
	case equalFold(suite.Conclusion, "cancelled"):
		g.State = ports.GateNotStarted
	default:
		g.State, g.RerunRef = ports.GateNotStarted, g.RunRef
	}
	return nil
}

// RerunGate runs the GitHub Actions job gate (a job ID) again (§9.7). It
// first compares the job's run attempt with its workflow run's: a newer
// attempt, or a run under way, means the job was already run again, by an
// earlier try of this call or by a person. Right before the request it
// checks that the job's commit is still the change's head: the rerun of an
// older one could cancel the new head's run in the same concurrency group.
func (h *Host) RerunGate(ctx context.Context, ref ports.ChangeRef, gate string, _ ports.IdemKey) error {
	if _, err := strconv.ParseUint(gate, 10, 64); err != nil {
		return fmt.Errorf("github: %q is not a job ID: %w", gate, ports.ErrConflict)
	}
	if h.rerun == nil {
		return fmt.Errorf("github: no token to rerun jobs with: %w", ports.ErrPermission)
	}
	var job struct {
		RunID   int64  `json:"run_id"`
		Attempt int    `json:"run_attempt"`
		HeadSHA string `json:"head_sha"`
	}
	if err := h.rerun.Get(ctx, asLoop, h.rerun.RepoPath("/actions/jobs/%s", gate), nil, &job); err != nil {
		return err
	}
	again := func() (bool, error) {
		var run struct {
			Status  string `json:"status"`
			Attempt int    `json:"run_attempt"`
		}
		err := h.rerun.Get(ctx, asLoop, h.rerun.RepoPath("/actions/runs/%d", job.RunID), nil, &run)
		return run.Attempt > job.Attempt || !equalFold(run.Status, "completed"), err
	}
	if done, err := again(); err != nil || done {
		return err
	}
	pr, err := h.pull(ctx, ref)
	if err != nil {
		return err
	}
	// The head branch, since the pull request lags a push.
	switch moved, err := h.headMoved(ctx, pr, ports.Commit(job.HeadSHA)); {
	case err != nil:
		return err
	case moved:
		return fmt.Errorf("github: job %s is of %s, no longer the head of change %s: %w", gate, job.HeadSHA, ref, ports.ErrHeadMoved)
	}
	err = h.rerun.Send(ctx, asLoop, http.MethodPost, h.rerun.RepoPath("/actions/jobs/%s/rerun", gate), nil, nil)
	if isStatus(err, http.StatusForbidden) && errors.Is(err, ports.ErrPermission) {
		// GitHub also answers 403 when the run is already under way.
		if done, rerr := again(); rerr != nil || done {
			return rerr
		}
	}
	return err
}

// checkRunState maps a check run, case-insensitively, since GraphQL uses
// upper case (work plan D12).
func checkRunState(status, conclusion string) ports.GateState {
	if !equalFold(status, "completed") {
		return ports.GatePending
	}
	switch {
	case equalFold(conclusion, "success"), equalFold(conclusion, "neutral"), equalFold(conclusion, "skipped"):
		return ports.GatePass
	}
	return ports.GateFail
}

func statusState(state string) ports.GateState {
	switch {
	case equalFold(state, "success"):
		return ports.GatePass
	case equalFold(state, "pending"), equalFold(state, "expected"):
		return ports.GatePending
	}
	return ports.GateFail
}

type checkRun struct {
	ID         int64  `json:"id"`
	NodeID     string `json:"node_id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"details_url"`
	HTMLURL    string `json:"html_url"`
	App        struct {
		Slug string `json:"slug"`
	} `json:"app"`
}

// result maps a check run to a gate result (§9.7, #484 D1): the
// conclusion once completed, else the status; the details URL, else the
// HTML URL; the app's slug as the build system; the run's ID, which for
// GitHub Actions is the job ID.
func (r checkRun) result(c ports.Commit) ports.GateResult {
	concl := r.Conclusion
	if !equalFold(r.Status, "completed") {
		concl = r.Status
	}
	u := r.DetailsURL
	if u == "" {
		u = r.HTMLURL
	}
	return ports.GateResult{
		Name: r.Name, State: checkRunState(r.Status, r.Conclusion), Commit: c,
		Conclusion: strings.ToLower(concl), URL: u, BuildSystem: r.App.Slug, RunRef: strconv.FormatInt(r.ID, 10),
	}
}

type commitStatus struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	TargetURL string `json:"target_url"`
}

// result maps a commit status to a gate result (§9.7): its state, its
// target URL, `status:<context>` as the build system and no run ref.
func (s commitStatus) result(c ports.Commit) ports.GateResult {
	return ports.GateResult{
		Name: s.Context, State: statusState(s.State), Commit: c,
		Conclusion: strings.ToLower(s.State), URL: s.TargetURL, BuildSystem: "status:" + s.Context,
	}
}

// commitChecks returns every check run and the latest status of each
// context on sha, reading every page of both listings (#68).
func (h *Host) commitChecks(ctx context.Context, sha string) ([]checkRun, []commitStatus, error) {
	var runs []checkRun
	path := h.c.RepoPath("/commits/%s/check-runs", url.PathEscape(sha))
	err := h.c.Pages(ctx, asLoop, path, nil, func(page json.RawMessage) (bool, error) {
		var p struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		if err := decode(page, &p, path); err != nil {
			return false, err
		}
		runs = append(runs, p.CheckRuns...)
		return len(p.CheckRuns) > 0, nil
	})
	if err != nil {
		return nil, nil, err
	}
	var statuses []commitStatus
	path = h.c.RepoPath("/commits/%s/status", url.PathEscape(sha))
	err = h.c.Pages(ctx, asLoop, path, nil, func(page json.RawMessage) (bool, error) {
		var p struct {
			Statuses []commitStatus `json:"statuses"`
		}
		if err := decode(page, &p, path); err != nil {
			return false, err
		}
		statuses = append(statuses, p.Statuses...)
		return len(p.Statuses) > 0, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return runs, statuses, nil
}
