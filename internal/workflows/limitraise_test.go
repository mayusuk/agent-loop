package workflows

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mayusuk/agent-loop/internal/core"
)

// TestFR16AC4_DailyLimitRaisedIsAnItemSignal: the raise reaches an item as
// an item signal and decodes back to the same event (work plan #532 D1).
func TestFR16AC4_DailyLimitRaisedIsAnItemSignal(t *testing.T) {
	e := core.DailyLimitRaised{At: core.At{Time: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}}
	b, err := json.Marshal(MustSignal(e))
	if err != nil {
		t.Fatal(err)
	}
	var s ItemSignal
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Event().(core.DailyLimitRaised); !ok || !got.Time.Equal(e.Time) {
		t.Fatalf("decoded %#v, want %#v", s.Event(), e)
	}
}
