package projection

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestTECH64_SharedQueuesAreRecordedOnce (0.7.0 plan D2): there is no record
// until a server writes one, the first one stands, also when it says that no
// project owns the queues, and it survives a restart.
func TestTECH64_SharedQueuesAreRecordedOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, first := range []string{"p", ""} {
		path := filepath.Join(t.TempDir(), "p.db")
		db, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if p, ok, err := db.SharedQueues(ctx); p != "" || ok || err != nil {
			t.Errorf("a new database: %q, %v, %v; want no record", p, ok, err)
		}
		for _, p := range []string{first, "q"} {
			if err := db.RecordSharedQueues(ctx, p, now); err != nil {
				t.Fatal(err)
			}
		}
		db.Close()
		if db, err = Open(ctx, path); err != nil {
			t.Fatal(err)
		}
		if p, ok, err := db.SharedQueues(ctx); p != first || !ok || err != nil {
			t.Errorf("owner %q, %v, %v; want %q", p, ok, err, first)
		}
		db.Close()
		if _, _, err := db.SharedQueues(ctx); err == nil {
			t.Error("a closed database gave no error")
		}
	}
}
