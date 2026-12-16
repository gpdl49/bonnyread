package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
)

func TestPruneChangeLogKeepsRecentAndNewest(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	stale := now.Add(-20 * time.Minute)
	for i := range 4 {
		at := now
		if i < 2 {
			at = stale
		}
		if err := db.Catalog.Event.Create().
			SetType("test").
			SetTopic("topic").
			SetData([]byte(`{}`)).
			SetCreatedAt(at).
			Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := store.PruneChangeLog(ctx, db.Catalog, db.State.DB, now, 10*time.Minute, 2)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("pruned %d stale rows, want 2", deleted)
	}
	if left, err := db.Catalog.Event.Query().Count(ctx); err != nil || left != 2 {
		t.Fatalf("events left = %d", left)
	}
}
