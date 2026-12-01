package workflows

import (
	"sync"
	"testing"

	"github.com/mayusuk/agent-loop/internal/secrets"
)

// TestFR13AC3_RedactorIsSharedAcrossConcurrentActivities: activities run
// concurrently, so the lazy redactor must be one shared value, not a race
// (#230: -race failed TestScenario11_1_Step9 when two RunStage ran at once).
func TestFR13AC3_RedactorIsSharedAcrossConcurrentActivities(t *testing.T) {
	a := &Activities{}
	got := make([]*secrets.Redactor, 16)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = a.redactor() }()
	}
	wg.Wait()
	for _, r := range got {
		if r != got[0] {
			t.Fatal("concurrent calls made different redactors")
		}
	}
}
