package workflows

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/contract"
	"github.com/mayusuk/agent-loop/internal/core"
	"github.com/mayusuk/agent-loop/internal/notify"
	"github.com/mayusuk/agent-loop/internal/ports"
)

// TestFR15AC8_EveryNotificationNamesItsProject (TECHNICAL-SPEC §12): items of two
// projects can have the same key, so an item's, a plan's, a mint's, a project's
// and an upgrade's notification all name the project, first in the desktop
// alert's subtitle.
func TestFR15AC8_EveryNotificationNamesItsProject(t *testing.T) {
	ctx := context.Background()
	var got []ports.Notification
	for _, project := range []string{"gadgets", "widgets"} {
		n := &notes{}
		h := newHarness(t)
		h.a.Project, h.a.Notifier = project, n
		act := core.Notify{Key: "k", Event: contract.EventEscalate, Reason: core.ReasonNeedsOwner}
		for _, req := range []NotifyRequest{{Item: "1", Action: act}, {Item: "003-auth", Plan: true, Action: act}, {Item: "mint-1", Mint: true, Action: act}} {
			if err := h.a.Notify(ctx, req); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.a.NotifyProject(ctx, ProjectNotice{Key: "k", Reason: "daily_reset", Message: "The daily limit was reset."}); err != nil {
			t.Fatal(err)
		}
		m := &fakeMover{pinned: []PinnedWorkflow{pinnedOn("item/"+project+"/1", "ItemWorkflow", "0.4.0")},
			checkErrs: map[string]error{"item/" + project + "/1": &ReplayError{Event: "e1"}}}
		if err := MovePinned(ctx, m, openMoveDB(t), n, "0.5.0", func() time.Time { return moveNow }, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if len(n.got) != 5 {
			t.Fatalf("%s: %d notifications, want 5: %+v", project, len(n.got), n.got)
		}
		for _, x := range n.got {
			if sub := notify.AlertOf(x).Subtitle; x.Project != project || !strings.HasPrefix(sub, project) {
				t.Errorf("notification %+v with the subtitle %q doesn't name %s", x, sub, project)
			}
		}
		got = append(got, n.got...)
	}
	if a, b := notify.AlertOf(got[0]), notify.AlertOf(got[5]); a.Message != b.Message || a.Subtitle != "gadgets 1: needs_owner" || b.Subtitle != "widgets 1: needs_owner" {
		t.Errorf("item 1 of each project: %+v and %+v, want them told apart by the subtitle", a, b)
	}
}
