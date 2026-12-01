package workflows

import (
	"sync"
	"testing"

	"github.com/mayusuk/agent-loop/internal/secrets"
)

// TestNFR2_RedactorIsMadeOnceUnderConcurrentActivities: activities run
// concurrently, so the lazy redactor must be one shared value, not a race
// (#230: -race failed TestScenario11_1_Step9 when two RunStage ran at once).
func TestNFR2_RedactorIsMadeOnceUnderConcurrentActivities(t *testing.T) {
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
