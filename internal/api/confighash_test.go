package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	apiv1 "github.com/mayusuk/agent-loop/internal/api/v1"
	"github.com/mayusuk/agent-loop/internal/projection"
	"github.com/mayusuk/agent-loop/internal/workflows"
)

// TestFR11AC1_BoardCarriesTheRunningConfig: the board carries the hash of
// the config the project workflow runs with and when it took it, in UTC,
// from the workflow's state query; a workflow that recorded neither gives
// empty fields (TECHNICAL-SPEC §10, work plan #532 D4).
func TestFR11AC1_BoardCarriesTheRunningConfig(t *testing.T) {
	db, err := projection.Open(context.Background(), filepath.Join(shortDir(t), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	berlin := time.FixedZone("CET", 3600)
	wf := &viewWorkflows{view: workflows.ProjectView{State: workflows.ProjectState{
		ConfigHash: "0123456789ab", ConfigApplied: time.Date(2026, 12, 20, 11, 30, 0, 0, berlin),
	}}}
	s := withProject(&Service{Workflows: wf, Projection: db, Now: time.Now}, "p", Project{})
	board := func() *apiv1.ProjectBoard {
		t.Helper()
		b, err := s.Board(context.Background(), &apiv1.BoardRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return b.GetProjects()[0]
	}
	if p := board(); p.GetConfigHash() != "0123456789ab" || p.GetConfigApplied() != "2026-12-20T10:30:00Z" {
		t.Fatalf("config %q applied %q", p.GetConfigHash(), p.GetConfigApplied())
	}
	wf.view.State = workflows.ProjectState{}
	if p := board(); p.GetConfigHash() != "" || p.GetConfigApplied() != "" {
		t.Fatalf("nothing recorded: config %q applied %q", p.GetConfigHash(), p.GetConfigApplied())
	}
}
