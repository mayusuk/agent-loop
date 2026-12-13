package github

import (
	"testing"
	"time"
)

// The cache is bounded: past madeMax entries a put drops those older than
// madeKeep and keeps the recent ones (work plan #323 D1).
func TestNFR2AC1_MadeCacheDropsOldEntriesWhenLarge(t *testing.T) {
	var c madeCache[int]
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < madeMax; i++ {
		c.put("old"+string(rune('a'+i%26))+string(rune(i)), i, t0)
	}
	c.put("recent", 1, t0.Add(30*time.Minute))
	c.put("new", 2, t0.Add(2*madeKeep))
	if len(c.m) > 3 {
		t.Errorf("%d entries kept, old ones should be dropped", len(c.m))
	}
	if _, ok := c.get("new", time.Time{}); !ok {
		t.Error("the newest entry was dropped")
	}
	if _, ok := c.get("recent", time.Time{}); ok {
		t.Error("an entry over an hour older than the newest was kept")
	}
}

func TestNFR2AC1_MadeCacheKeepsEntriesWhenSmall(t *testing.T) {
	var c madeCache[int]
	t0 := time.Now()
	c.put("a", 1, t0)
	c.put("b", 2, t0.Add(3*madeKeep))
	if _, ok := c.get("a", time.Time{}); !ok {
		t.Error("a small cache dropped an entry")
	}
}
