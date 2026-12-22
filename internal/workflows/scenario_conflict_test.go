package workflows

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/adapters/fake"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// A change that conflicts with its base while it waits for its gates
// (TECHNICAL-SPEC §8.4 rule 5, D51, #539). As on GitHub, the gate of a
// conflicting head stays missing.

// mergeTreeGit is scenGit whose MergeTree is git's own: it copies the
// fake's commits into a repository and runs git merge-tree there.
type mergeTreeGit struct {
	scenGit
	t *testing.T
}

func (g mergeTreeGit) MergeTree(_ context.Context, _ ports.Dir, ours, theirs ports.Commit) (string, []string, error) {
	repo := g.t.TempDir()
	gitRun(g.t, repo, "init", "--quiet")
	copied := map[ports.Commit]string{}
	var copy func(c ports.Commit) string
	copy = func(c ports.Commit) string {
		if sha, ok := copied[c]; ok {
			return sha
		}
		ps, err := g.f.Parents(c)
		if err != nil {
			g.t.Error(err)
		}
		args := []string{"commit-tree", "-m", string(c)}
		for _, p := range ps {
			args = append(args, "-p", copy(p))
		}
		files, err := g.f.Files(c)
		if err != nil {
			g.t.Error(err)
		}
		gitRun(g.t, repo, "read-tree", "--empty")
		for name, content := range files {
			p := filepath.Join(repo, name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(content), 0o644)); err != nil {
				g.t.Error(err)
			}
			gitRun(g.t, repo, "add", "--", name)
		}
		copied[c] = gitRun(g.t, repo, append(args, gitRun(g.t, repo, "write-tree"))...)
		return copied[c]
	}
	cmd := exec.Command("git", "merge-tree", "--write-tree", "--name-only", "--no-messages", copy(ours), copy(theirs))
	cmd.Dir = repo
	out, err := cmd.Output()
	lines := strings.Fields(string(out))
	var exit *exec.ExitError
	switch {
	case err == nil:
		return lines[0], nil, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1 && len(lines) > 1:
		return lines[0], lines[1:], nil
	}
	return "", nil, err
}

// conflicting is a scenario with one item whose change conflicts with main
// from the moment it opens, before its gate has a result.
func conflicting(t *testing.T) (*scen, ports.ItemRef) {
	s := newScenario(t)
	s.a.Git = mergeTreeGit{scenGit: scenGit{f: s.f}, t: t}
	b := s.newItem("B")
	s.holdChecks(b)
	impl := s.impl()
	s.on(b, contract.StageImplement, func(h *harness, in contract.Input, out string) string {
		res := impl(h, in, out)
		_, err := s.f.PushFiles(fake.Owner, "main", map[string]string{"conformance.txt": "the base's line\n"})
		s.must(err)
		return res
	})
	return s, b
}

// rules are the rules of the item's decisions from state from, in order.
func (s *scen) rules(item ports.ItemRef, from core.State) []string {
	s.rec.mu.Lock()
	defer s.rec.mu.Unlock()
	var out []string
	for _, d := range s.rec.decisions {
		if d.Item.Item == string(item) && d.Record.From == from {
			out = append(out, d.Record.Rule)
		}
	}
	return out
}

func (s *scen) escalations(item ports.ItemRef) []string {
	s.rec.mu.Lock()
	defer s.rec.mu.Unlock()
	var out []string
	for _, d := range s.rec.decisions {
		if d.Item.Item == string(item) && d.Record.To == core.StateEscalated && d.Record.From != core.StateEscalated {
			out = append(out, d.Record.Rule)
		}
	}
	return out
}

const conflictRule = "TECHNICAL-SPEC §8.4 rule 5: no gate result and the change conflicts with its base: base update (D51)"

func TestScenario_ConflictingChangeLeavesChecking(t *testing.T) {
	s, b := conflicting(t)
	var resolved string
	var ref ports.ChangeRef
	s.on(b, contract.StageAddress, func(h *harness, in contract.Input, out string) string {
		if in.Address.Mode != contract.ModeBaseUpdate || len(in.Address.AnswerFindings) != 0 {
			t.Errorf("address input %+v, want base_update with nothing to answer", in.Address)
		}
		if row := s.lastRow(b); row.State != core.StateAddressing {
			t.Errorf("the item is %s during the address run, want addressing", row.State)
		}
		head, err := s.f.MergeBaseInto(fake.Coder, branchOf(b))
		s.must(err)
		resolved, ref = string(head), ports.ChangeRef(in.Change.Ref)
		s.release(b) // the conflict is gone, so CI runs on the new head
		return resultJSON(in, "done", map[string]any{"head": head, "replies": []any{}, "manual_replies": []any{}})
	})
	s.on(b, contract.StageReview, s.clean())
	s.runProject()
	s.noCredentials()

	if !slices.Contains(s.itemStates(b), core.StateMerged) {
		t.Fatalf("states %v", s.itemStates(b))
	}
	if got := s.escalations(b); len(got) != 0 {
		t.Fatalf("escalated: %v", got)
	}
	if got := s.stagesOf(b); !slices.Equal(got, []contract.Stage{contract.StageImplement, contract.StageAddress, contract.StageReview}) {
		t.Fatalf("stages %v", got)
	}
	if got := s.reviewKinds(ref); !slices.Equal(got, []string{"round/1"}) {
		t.Fatalf("reviews %v, want the kept round only", got)
	}
	if got := s.reviews(ref)[0].Commit; got != resolved {
		t.Fatalf("review of %s, want the merge commit %s", got, resolved)
	}
	n := 0
	for _, r := range s.rules(b, core.StateChecking) {
		if r == conflictRule {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d base updates from checking, want 1: %q", n, s.rules(b, core.StateChecking))
	}
	s.rec.mu.Lock()
	last := s.rec.decisions[len(s.rec.decisions)-1]
	s.rec.mu.Unlock()
	if got := last.Record.Basis.BaseUpdates; got != 1 {
		t.Fatalf("base updates counted %d, want 1", got)
	}
}

// The change conflicts again after its last base update: the item escalates with base_update_limit, long before the time limit.
func TestScenario_ConflictingChangeUsesUpTheBaseUpdates(t *testing.T) {
	s, b := conflicting(t)
	s.cfg.Item.Policy.MaxBaseUpdates = 1
	s.on(b, contract.StageAddress, func(h *harness, in contract.Input, out string) string {
		head, err := s.f.MergeBaseInto(fake.Coder, branchOf(b))
		s.must(err)
		return resultJSON(in, "done", map[string]any{"head": head, "replies": []any{}, "manual_replies": []any{}})
	})
	s.at(5*time.Minute, func() {
		if got := s.escalations(b); len(got) != 0 {
			t.Errorf("escalated before the second conflict: %v", got)
		}
		// main and the branch change the file again, each its own way.
		_, err := s.f.PushFiles(fake.Owner, "main", map[string]string{"conformance.txt": "the base's second line\n"})
		s.must(err)
		end, err := s.f.StartCoderRun(b)
		s.must(err)
		_, err = s.f.PushFiles(fake.Coder, branchOf(b), map[string]string{"conformance.txt": "the branch's second line\n"})
		s.must(err)
		end()
	})
	s.at(20*time.Minute, func() {
		if !hasMarker(s.itemState(b), ports.MarkerNeedsOwner) {
			t.Error("no needs-owner label after the limit was used up")
		}
		s.must(s.f.CloseItem(fake.Owner, b, ports.CloseNotDone)) // ends the run
	})
	s.runProject()

	want := "TECHNICAL-SPEC §8.4 rule 5: the change conflicts with its base and the base updates are used up (FR-6 AC7)"
	if got := s.escalations(b); !slices.Equal(got, []string{want}) {
		t.Fatalf("escalations %q, want one, base_update_limit", got)
	}
	if got := s.stagesOf(b); !slices.Equal(got, []contract.Stage{contract.StageImplement, contract.StageAddress}) {
		t.Fatalf("stages %v, want no second address run and no review", got)
	}
}
