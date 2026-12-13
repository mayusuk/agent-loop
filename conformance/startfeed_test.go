package conformance

import (
	"context"
	"testing"

	"github.com/mayusuk/agent-loop/internal/ports"
)

// feedHost records that Changes was called.
type feedHost struct {
	ports.CodeHost
	reads []ports.Cursor
}

func (h *feedHost) Changes(_ context.Context, c ports.Cursor) ([]ports.ChangeEvent, ports.Cursor, error) {
	h.reads = append(h.reads, c)
	return nil, "c", nil
}

// Issue #340: each case's host has read its feed once before the case acts,
// as the worker has when it starts (C10 Trusted live).
func TestC10_EachCaseStartsWithTheHostsFirstFeedRead(t *testing.T) {
	h := &feedHost{}
	s := &suite{t: t, f: func(*testing.T) Env { return Env{Host: h, Gates: []string{"ci"}, FeedPage: 1} }}
	s.env()
	s.env()
	if len(h.reads) != 1 || h.reads[0] != "" {
		t.Fatalf("feed reads %q, want one read from the start", h.reads)
	}
}
