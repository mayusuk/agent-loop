package workflows

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/ports"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
)

// untrustedHost reports every change untrusted with fixed causes.
type untrustedHost struct {
	ports.CodeHost
	rep ports.TrustReport
}

func (u untrustedHost) Trust(context.Context, ports.ChangeRef) (ports.TrustReport, error) {
	return u.rep, nil
}

// Issue #398: an untrusted escalation's reason (untrusted_commit) doesn't
// say which trust cause held, so the trust activities log the causes and
// commits; a trusted change logs nothing.
func TestFR13AC5_TrustActivitiesLogTheUntrustedCauses(t *testing.T) {
	h := newHarness(t)
	item := h.item()
	ch := h.implemented(item)
	real := h.a.Host
	run := func(rep ports.TrustReport, act func(*testsuite.TestActivityEnvironment, *Activities) error) string {
		t.Helper()
		var logs bytes.Buffer
		var s testsuite.WorkflowTestSuite
		s.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		env := s.NewTestActivityEnvironment()
		rep.Head = ch.Head
		h.a.Host = untrustedHost{CodeHost: real, rep: rep}
		defer func() { h.a.Host = real }()
		if err := act(env, h.a); err != nil {
			t.Fatal(err)
		}
		return logs.String()
	}
	merge := func(env *testsuite.TestActivityEnvironment, a *Activities) error {
		env.RegisterActivity(a.CheckMerge)
		_, err := env.ExecuteActivity(a.CheckMerge, MergeCheckRequest{Action: core.CheckMerge{Change: string(ch.Ref), Head: string(ch.Head)}})
		return err
	}
	pre := func(env *testsuite.TestActivityEnvironment, a *Activities) error {
		env.RegisterActivity(a.TrustCheck)
		_, err := env.ExecuteActivity(a.TrustCheck, string(ch.Ref))
		return err
	}
	bad := ports.TrustReport{Causes: []ports.TrustCause{ports.TrustRulesetChanged, ports.TrustAdminNotOwner}, Commits: []ports.Commit{"c1", "c2"}}
	for name, act := range map[string]func(*testsuite.TestActivityEnvironment, *Activities) error{"CheckMerge": merge, "TrustCheck": pre} {
		got := run(bad, act)
		for _, want := range []string{"trust check found untrusted commits", "causes=ruleset_changed,admin_not_owner", "commits=c1,c2", "change=" + string(ch.Ref)} {
			if !strings.Contains(got, want) {
				t.Errorf("%s log lacks %q:\n%s", name, want, got)
			}
		}
		if got := run(ports.TrustReport{}, act); strings.Contains(got, "untrusted") {
			t.Errorf("%s logged a trusted change:\n%s", name, got)
		}
	}
}
