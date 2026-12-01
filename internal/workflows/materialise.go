package workflows

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/contract/tasklist"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"github.com/mayusuk/agent-loop/internal/ports/untrusted"
	"go.temporal.io/sdk/temporal"
)

// PlanWorkflowID is a plan's MaterialiseWorkflow ID, plan/<project>/<plan
// key> (TECHNICAL-SPEC §6.1).
func PlanWorkflowID(project, plan string) string { return "plan/" + project + "/" + plan }

// MaterialiseRequest is one materialise run: the plan workflow, whose ID
// makes the write keys, and the core's Materialise action.
type MaterialiseRequest struct {
	WorkflowID string
	Action     core.Materialise
	// Done are the task items earlier runs of this plan finished (the
	// plan state's Labelled), set ready included. A rerun leaves them as
	// they are, so a ready the owner removed to hold one back stays off
	// (work plan #216 D1).
	Done []string `json:",omitempty"`
}

// MaterialiseReport is a materialise run's outcome for the core's
// MaterialiseResult, and the plan commit it read (work plan #159 D2).
type MaterialiseReport struct {
	Outcome     contract.Outcome
	Items       []string `json:",omitempty"`
	Tracking    string   `json:",omitempty"`
	Invalid     bool     `json:",omitempty"`
	NotApproved string   `json:",omitempty"`
	Reason      string   `json:",omitempty"`
	Commit      string   `json:",omitempty"`
	// Labelled are the task items this run finished, whatever its outcome:
	// a failed run that stopped part-way reports the ones it got to (work
	// plan #216 D1).
	Labelled []string `json:",omitempty"`
}

// Materialise is the deterministic materialise stage, run as the loop
// identity with no handler (FR-17 AC5). It reads the plan as of the latest
// base-branch commit that changed it and checks the owner merged that
// change (AC8), validates the whole task list before any write (AC6),
// then creates each task item in dependency order and the tracking item
// (AC2, INTEGRATION-SPEC §7). Every write's key comes from the plan and
// task keys, so a rerun or a restart after a fix finds what an earlier run
// created and creates only what is missing (AC3, work plan #159 D7).
func (a *Activities) Materialise(ctx context.Context, req MaterialiseRequest) (MaterialiseReport, error) {
	act := req.Action
	dir := a.plansDir() + act.PlanKey
	var pv ports.PlanVersion
	err := a.retry(ctx, func() (err error) {
		pv, err = a.Host.PlanAt(ctx, dir)
		return err
	})
	if errors.Is(err, ports.ErrNotFound) {
		return MaterialiseReport{Outcome: contract.OutcomeFailed, Reason: dir + "/ is not on the base branch"}, nil
	}
	if err != nil {
		return MaterialiseReport{}, err
	}
	rep := MaterialiseReport{Commit: string(pv.Commit)}
	if pv.MergedBy == nil || a.role(*pv.MergedBy) != core.RoleOwner {
		rep.Outcome, rep.NotApproved = contract.OutcomeFailed, planMerge(pv.Change, pv.Commit)
		rep.Reason = fmt.Sprintf("the latest change to %s/ (%s) was not merged by an owner account", dir, rep.NotApproved)
		return rep, nil
	}
	tl, reason, err := a.readTasks(ctx, act.PlanKey, dir, pv.Files)
	if err != nil {
		return MaterialiseReport{}, err
	}
	if reason != "" {
		rep.Outcome, rep.Invalid, rep.Reason = contract.OutcomeFailed, true, reason
		return rep, nil
	}

	var since time.Time
	if act.Proposal != "" {
		var ch ports.Change
		if err := a.retry(ctx, func() (err error) {
			ch, err = a.Host.Change(ctx, ports.ChangeRef(act.Proposal))
			return err
		}); err != nil {
			return MaterialiseReport{}, err
		}
		since = ch.MergedAt
	}
	bodies := map[string]ports.UntrustedText{}
	for _, f := range pv.Files {
		bodies[f.Path] = f.Content
	}
	refs := map[string]ports.ItemRef{}
	for _, t := range dependencyOrder(tl.Tasks) {
		a.beat(ctx)
		ref, err := a.createTask(ctx, req.WorkflowID, act.PlanKey, t, bodies[path.Clean(t.Body)], refs, since, req.Done)
		if err != nil {
			return MaterialiseReport{}, withLabelled(err, refs)
		}
		refs[t.Key] = ref
	}
	rep.Items = items(tl.Tasks, refs)
	rep.Labelled = labelled(refs)
	tracking, err := a.createTracking(ctx, req.WorkflowID, act, dir, tl.Tasks, refs, since)
	if err != nil {
		return MaterialiseReport{}, withLabelled(err, refs)
	}
	rep.Outcome, rep.Tracking = contract.OutcomeDone, string(tracking)
	return rep, nil
}

// LabelledErrorType is the type of the error a run that stops part-way
// returns: the error is returned again, as before, so the run is a crash
// (D42, work plan #159 D9), and its details are the task items finished
// (#216 D1).
const LabelledErrorType = "MaterialiseStopped"

// withLabelled is err with the task items finished as its details. It is
// still an error, so the run is a crash as before.
func withLabelled(err error, refs map[string]ports.ItemRef) error {
	if len(refs) == 0 {
		return err
	}
	return temporal.NewApplicationErrorWithCause(err.Error(), LabelledErrorType, err, labelled(refs))
}

// labelled are the refs of the task items finished, in key order.
func labelled(refs map[string]ports.ItemRef) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(refs)) {
		out = append(out, string(refs[k]))
	}
	return out
}

// items are the task items of tasks, in file order.
func items(tasks []contract.Task, refs map[string]ports.ItemRef) []string {
	var out []string
	for _, t := range tasks {
		out = append(out, string(refs[t.Key]))
	}
	return out
}

// PlanVersionReport is a plan's latest version on the base branch for the
// plan workflow's fix check: its commit and the merge that brought it in,
// as a PlanFixMerged (FR-17 AC8, work plan #159 D2, D4). Found is false
// when no base commit has the plan directory.
type PlanVersionReport struct {
	Found  bool
	Commit string              `json:",omitempty"`
	Change string              `json:",omitempty"`
	Fix    *core.PlanFixMerged `json:",omitempty"`
}

func (v PlanVersionReport) seen() PlanSeen {
	if !v.Found {
		return PlanSeen{Absent: true}
	}
	return PlanSeen{Commit: v.Commit}
}

// PlanVersion reads a plan's latest version on the base branch.
func (a *Activities) PlanVersion(ctx context.Context, plan string) (PlanVersionReport, error) {
	pv, err := a.Host.PlanAt(ctx, a.plansDir()+plan)
	if errors.Is(err, ports.ErrNotFound) {
		return PlanVersionReport{}, nil
	}
	if err != nil {
		return PlanVersionReport{}, err
	}
	return PlanVersionReport{Found: true, Commit: string(pv.Commit), Change: string(pv.Change), Fix: a.planFix(pv)}, nil
}

// planFix is the merge that brought a plan version in. A direct push has
// no merger, so it is not an owner's and names its commit (work plan #159
// D4).
func (a *Activities) planFix(pv ports.PlanVersion) *core.PlanFixMerged {
	f := &core.PlanFixMerged{At: core.At{Time: a.now()}, By: core.RoleOther, Change: planMerge(pv.Change, pv.Commit)}
	if pv.MergedBy != nil {
		f.By = a.role(*pv.MergedBy)
	}
	if !pv.MergedAt.IsZero() {
		f.At = core.At{Time: pv.MergedAt}
	}
	return f
}

// planMerge names the change that brought a plan commit in, or the commit
// itself after a direct push (work plan #159 D4).
func planMerge(ch ports.ChangeRef, c ports.Commit) string {
	if ch != "" {
		return string(ch)
	}
	return string(c)
}

func (a *Activities) beat(ctx context.Context) {
	if a.Heartbeat != nil {
		a.Heartbeat(ctx)
	}
}

// readTasks validates the plan's task list as PlanAt returned it. reason
// says why the list is invalid, "" when it is valid. A file PlanAt returned
// without content (over 1 MiB) counts as too large (work plan #159 D11).
func (a *Activities) readTasks(ctx context.Context, plan, dir string, files []ports.PlanFile) (contract.TaskList, string, error) {
	tree := fstest.MapFS{}
	var tasks []byte
	found := false
	for _, f := range files {
		data := []byte(untrusted.Read(f.Content))
		truncated := f.Size > int64(len(data))
		if f.Path == "tasks.yaml" {
			if truncated {
				return contract.TaskList{}, fmt.Sprintf("%s/tasks.yaml is larger than 1 MiB", dir), nil
			}
			tasks, found = data, true
		}
		if truncated {
			data = make([]byte, tasklist.MaxBody+1)
		}
		tree[f.Path] = &fstest.MapFile{Data: data}
	}
	if !found {
		return contract.TaskList{}, fmt.Sprintf("%s/tasks.yaml is missing", dir), nil
	}
	tl, probs, err := a.validateTasks(ctx, plan, tasks, tree)
	if err != nil || len(probs) == 0 {
		return tl, "", err
	}
	return contract.TaskList{}, problemText(dir, probs), nil
}

// dependencyOrder orders tasks so each task's in-plan dependencies come
// before it, otherwise keeping file order (INTEGRATION-SPEC §7). The list
// is valid, so it has no cycle.
func dependencyOrder(tasks []contract.Task) []contract.Task {
	byKey := map[string]contract.Task{}
	for _, t := range tasks {
		byKey[t.Key] = t
	}
	seen := map[string]bool{}
	var out []contract.Task
	var visit func(t contract.Task)
	visit = func(t contract.Task) {
		if seen[t.Key] {
			return
		}
		seen[t.Key] = true
		for _, d := range t.DependsOn {
			if dt, ok := byKey[d]; ok {
				visit(dt)
			}
		}
		out = append(out, t)
	}
	for _, t := range tasks {
		visit(t)
	}
	return out
}

// createTask creates one task item, or finds the one an earlier run
// created, with its title, body, type marker and task record; adds its
// native dependencies; then sets ready, so the item can't be picked before
// its dependencies exist (work plan #159 D6, D7). An item an earlier run
// finished is left as it is: no dependency is added and ready is not set
// again, so a fix or a rerun never changes it and never puts ready back
// on an item the loop has claimed or closed (D13).
func (a *Activities) createTask(ctx context.Context, wf, plan string, t contract.Task, body ports.UntrustedText,
	refs map[string]ports.ItemRef, since time.Time, done []string) (ports.ItemRef, error) {
	key := wf + ":task:" + t.Key
	rec, err := record(contract.Record{Type: contract.RecordTask, Key: key, Plan: plan, Task: t.Key})
	if err != nil {
		return "", err
	}
	n := ports.NewItem{
		Markers: []ports.Marker{ports.Marker("type:" + t.Type)},
		Title:   untrusted.New(t.Title),
		Body:    body,
		Record:  rec,
		Since:   since,
	}
	var ref ports.ItemRef
	if err := a.retry(ctx, func() (err error) {
		ref, err = a.Tracker.CreateItem(ctx, n, ports.IdemKey(key))
		return err
	}); err != nil {
		return "", err
	}
	var it ports.Item
	if err := a.retry(ctx, func() (err error) {
		it, err = a.Tracker.Item(ctx, ref)
		return err
	}); err != nil {
		return "", err
	}
	// An item an earlier completed run labelled ready is finished even if
	// the owner has since removed ready to hold it back (#216 D1).
	if finished(it) || slices.Contains(done, string(ref)) {
		return ref, nil
	}
	for _, d := range t.DependsOn {
		blocker, ok := refs[d]
		if !ok {
			blocker = externalRef(d)
		}
		dkey := ports.IdemKey(fmt.Sprintf("%s:dep:%s:%s", wf, t.Key, blocker))
		if err := a.retry(ctx, func() error { return a.Tracker.AddDependency(ctx, ref, blocker, dkey) }); err != nil {
			return "", err
		}
	}
	rkey := ports.IdemKey(wf + ":ready:" + t.Key)
	if err := a.retry(ctx, func() error { return a.Tracker.SetMarker(ctx, ref, ports.MarkerReady, true, rkey) }); err != nil {
		return "", err
	}
	return ref, nil
}

// finished reports whether a task item is past materialise: it is closed,
// or has a marker other than its type, which materialise sets last (ready)
// and the loop or the owner set later (in-progress, needs-owner, ...). An
// open item with only its type marker is one a run created and didn't
// finish (work plan #159 D6, D13).
func finished(it ports.Item) bool {
	if it.CloseReason != "" && it.CloseReason != ports.CloseOpen {
		return true
	}
	return slices.ContainsFunc(it.Markers, func(m ports.Marker) bool { return !strings.HasPrefix(string(m), "type:") })
}

// createTracking creates the plan's tracking item: the plan marker, no type
// and no ready marker, and a plan record listing every task item (FR-17
// AC2, work plan #159 D8).
func (a *Activities) createTracking(ctx context.Context, wf string, act core.Materialise, dir string, tasks []contract.Task,
	refs map[string]ports.ItemRef, since time.Time) (ports.ItemRef, error) {
	key := trackingKey(wf)
	r := contract.Record{Type: contract.RecordPlan, Key: key, Plan: act.PlanKey}
	var b strings.Builder
	fmt.Fprintf(&b, "Tracking item for plan `%s` (`%s/`)", act.PlanKey, dir)
	if act.Proposal != "" {
		fmt.Fprintf(&b, ", approved in change %s", act.Proposal)
	}
	b.WriteString(". agent-loop works the task items below; this item is never picked.\n\n| Task | Item |\n|---|---|\n")
	for _, t := range tasks {
		r.Tasks = append(r.Tasks, contract.PlanTaskLink{Task: t.Key, Item: string(refs[t.Key])})
		fmt.Fprintf(&b, "| %s | %s |\n", t.Key, refs[t.Key])
	}
	rec, err := record(r)
	if err != nil {
		return "", err
	}
	n := ports.NewItem{
		Markers: []ports.Marker{ports.MarkerPlan},
		Title:   untrusted.New("Plan " + act.PlanKey),
		Body:    untrusted.New(b.String()),
		Record:  rec,
		Since:   since,
	}
	var ref ports.ItemRef
	err = a.retry(ctx, func() (err error) {
		ref, err = a.Tracker.CreateItem(ctx, n, ports.IdemKey(key))
		return err
	})
	return ref, err
}

// PlanTasksRequest is the check of a materialised plan's task items.
type PlanTasksRequest struct {
	Items []string
}

// PlanTasks reports whether every task item the plan's tracking item lists
// is closed, however it was closed (FR-17 AC10, work plan #160 D3). An item
// the tracker can't read is an error, so the check is tried again by the
// activity's retries and the tracking item stays open. An item the tracker
// no longer has (deleted or moved) counts as closed: nothing is left to
// wait for (work plan #160 D7).
func (a *Activities) PlanTasks(ctx context.Context, req PlanTasksRequest) (bool, error) {
	for _, it := range req.Items {
		item, err := a.Tracker.Item(ctx, ports.ItemRef(it))
		if errors.Is(err, ports.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !closed(item) {
			return false, nil
		}
	}
	return true, nil
}

func closed(it ports.Item) bool {
	return it.CloseReason != ports.CloseOpen && it.CloseReason != ""
}

// CloseTrackingRequest closes a plan's tracking item.
type CloseTrackingRequest struct{ Action core.CloseTracking }

// CloseTracking closes the plan's tracking item as completed (FR-17 AC10).
// A retry carries the same key; closing a closed item changes nothing.
func (a *Activities) CloseTracking(ctx context.Context, req CloseTrackingRequest) error {
	return a.Tracker.Close(ctx, ports.ItemRef(req.Action.Tracking), ports.CloseCompleted, ports.IdemKey(req.Action.Key))
}

// PlanCommentRequest is the loop's record of a plan's end on the tracker.
type PlanCommentRequest struct {
	Plan   core.PlanState
	Action core.RecordPlan
	// WorkflowID is the plan workflow's ID, which keys the tracking item
	// materialise creates (work plan #160 D6).
	WorkflowID string `json:",omitempty"`
}

// CommentPlan records an abandoned plan visibly: a loop comment on its
// proposal and, when materialise created one before it escalated, on its
// tracking item, which stays open with the items already created (FR-17
// AC9, work plan #160 D2, D6). Each write has its own key. A reject writes
// nothing: the close that rejected the plan is already on the proposal.
// The plan state doesn't know a tracking item a lost run created, so the
// activity looks it up by the key the create used (work plan #160 D6). A
// tracking item the tracker no longer has is nothing left to record on
// (work plan #160 D10).
func (a *Activities) CommentPlan(ctx context.Context, req PlanCommentRequest) error {
	act := req.Action
	if act.Event != core.PlanRecordAbandoned {
		return nil
	}
	text := fmt.Sprintf("Plan %s abandoned by the owner; no more items will be created from it.", req.Plan.PlanKey)
	var errs []error
	if act.Proposal != "" {
		key := act.Key + ":proposal"
		rec, err := record(contract.Record{Type: contract.RecordStatus, Key: key, Event: contract.EventAbort, Plan: req.Plan.PlanKey})
		if err == nil {
			err = a.retry(ctx, func() error {
				return a.Host.CommentOnChange(ctx, ports.ChangeRef(act.Proposal), rec, a.text(text), ports.IdemKey(key))
			})
		}
		errs = append(errs, err)
	}
	tracking, err := a.trackingItem(ctx, req)
	if err != nil {
		errs = append(errs, err)
	}
	if tracking != "" {
		key := act.Key + ":tracking"
		rec, err := record(contract.Record{Type: contract.RecordStatus, Key: key, Event: contract.EventAbort, Plan: req.Plan.PlanKey})
		if err == nil {
			err = a.retry(ctx, func() error {
				_, err := a.Tracker.Comment(ctx, ports.ItemRef(tracking), rec, a.text(text+" Its task items stay as they are."), ports.IdemKey(key))
				return err
			})
		}
		if !errors.Is(err, ports.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// trackingItem is the plan's tracking item: the one the plan state lists,
// or else the one a materialise run created and was lost before it
// reported, found by the key createTracking used (work plan #160 D6). It is
// empty when there is none.
func (a *Activities) trackingItem(ctx context.Context, req PlanCommentRequest) (string, error) {
	if req.Action.Tracking != "" {
		return req.Action.Tracking, nil
	}
	if req.WorkflowID == "" {
		return "", nil
	}
	var since time.Time
	if req.Action.Proposal != "" {
		var ch ports.Change
		if err := a.retry(ctx, func() (err error) {
			ch, err = a.Host.Change(ctx, ports.ChangeRef(req.Action.Proposal))
			return err
		}); err != nil {
			return "", err
		}
		since = ch.MergedAt
	}
	var ref ports.ItemRef
	err := a.retry(ctx, func() (err error) {
		ref, err = a.Tracker.FindItem(ctx, ports.RecordPlan, ports.IdemKey(trackingKey(req.WorkflowID)), since)
		return err
	})
	if errors.Is(err, ports.ErrNotFound) {
		return "", nil
	}
	return string(ref), err
}

// trackingKey is the idempotency key of a plan's tracking item.
func trackingKey(wf string) string { return wf + ":tracking" }
